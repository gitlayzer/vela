package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"
)

// Fixed, versioned parameters: never accept unbounded costs from a row.
const hashPrefix = "$argon2id$v=19$m=65536,t=2,p=2$"
const sessionPrefix = "vs1_"

var hashSlots = make(chan struct{}, 4)

func passwordHash(password string) string {
	var salt [16]byte
	rand.Read(salt[:])
	key := argon2.IDKey([]byte(password), salt[:], 2, 64*1024, 2, 32)
	return hashPrefix + base64.RawStdEncoding.EncodeToString(salt[:]) + "$" + base64.RawStdEncoding.EncodeToString(key)
}
func parseHash(encoded string) ([]byte, []byte, bool) {
	rest, ok := strings.CutPrefix(encoded, hashPrefix)
	if !ok || len(rest) != 66 {
		return nil, nil, false
	}
	a, b, ok := strings.Cut(rest, "$")
	salt, e1 := base64.RawStdEncoding.Strict().DecodeString(a)
	key, e2 := base64.RawStdEncoding.Strict().DecodeString(b)
	return salt, key, ok && e1 == nil && e2 == nil && len(salt) == 16 && len(key) == 32
}
func passwordMatches(encoded, password string) bool {
	salt, key, ok := parseHash(encoded)
	// Do the same expensive operation on unknown, disabled or malformed accounts.
	if !ok {
		salt = make([]byte, 16)
		key = make([]byte, 32)
	}
	got := argon2.IDKey([]byte(password), salt, 2, 64*1024, 2, 32)
	return subtle.ConstantTimeCompare(key, got) == 1 && ok
}
func acquireHash(w http.ResponseWriter) bool {
	select {
	case hashSlots <- struct{}{}:
		return true
	default:
		w.Header().Set("Retry-After", "2")
		fail(w, 429, "登录或改密请求过多，请稍后重试")
		return false
	}
}
func releaseHash() { <-hashSlots }

// The same control lock as other administrative writes elects one replica.
// Never log the temporary password on a failed/ambiguous commit or a restart.
func (s *Store) bootstrapAdmin(ctx context.Context, logger *slog.Logger) error {
	var exists bool
	const check = `SELECT EXISTS(SELECT 1 FROM vela.users WHERE name='admin')`
	if err := s.pool.QueryRow(ctx, check).Scan(&exists); err != nil || exists {
		return err
	}
	initial := rand.Text()
	encoded := passwordHash(initial)
	already := errors.New("admin already created")
	err := s.update(func(tx *writeTx) error {
		if e := tx.QueryRow(tx.ctx, check).Scan(&exists); e != nil {
			return e
		}
		if exists {
			return already
		}
		tx.batch.Queue(`INSERT INTO vela.users(name,role,spaces,password_hash) VALUES ('admin','admin',ARRAY['*'],$1)`, encoded)
		return logEvent(tx, "", "初始化总管理员", "system", "admin")
	}, writeGuard{ctx: ctx})
	if errors.Is(err, already) {
		return nil
	}
	if err == nil {
		logger.Warn("Vela initial password: change on first login", "account", "admin", "initialPassword", initial)
	}
	return err
}

type sessionKey struct{}
type identity struct {
	Principal
	hash       string
	mustChange bool
	inactive   bool
	expires    time.Time
}

func currentSession(r *http.Request) identity {
	v, _ := r.Context().Value(sessionKey{}).(identity)
	return v
}

// The session row contains no bearer secret. The account version invalidates
// every old session on a role, scope, password or status change, on all nodes.
func (s *Store) session(ctx context.Context, db rowReader, hash string) (identity, error) {
	v := identity{hash: hash}
	err := db.QueryRow(ctx, `SELECT u.name,u.role,CASE WHEN u.role='admin' THEN u.spaces ELSE
 ARRAY(SELECT n.id FROM vela.namespaces n WHERE n.id=ANY(u.spaces) AND n.archived_at IS NULL ORDER BY n.id) END,
 u.must_change,t.expires_at,t.last_active<now()-interval '1 minute' FROM vela.sessions t JOIN vela.users u USING(name) CROSS JOIN vela.control c
 WHERE t.hash=$1 AND t.expires_at>clock_timestamp() AND t.version=u.version AND NOT u.disabled
 AND c.singleton AND c.store_id=$2 AND c.schema_version=$3 AND c.key_id=$4`, hash, s.storeID, schemaVersion, s.mark).Scan(&v.Name, &v.Role, &v.Spaces, &v.mustChange, &v.expires, &v.inactive)
	return v, err
}
func sameSession(a, b identity) bool {
	return a.hash != "" && a.hash == b.hash && a.Name == b.Name && a.Role == b.Role && a.mustChange == b.mustChange && slices.Equal(a.Spaces, b.Spaces)
}
func (s *Store) watchSession(ctx context.Context, v identity) context.Context {
	ctx, cancel := context.WithDeadline(ctx, v.expires)
	go func() {
		defer cancel()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				probe, stop := context.WithTimeout(ctx, 2*time.Second)
				fresh, err := s.session(probe, s.pool, v.hash)
				stop()
				if err != nil || !sameSession(v, fresh) {
					return
				}
			}
		}
	}()
	return ctx
}

var badCredentials = errors.New("账号或密码不正确，或账号暂不可用")

type loginResponse struct {
	Token      string    `json:"token"`
	MustChange bool      `json:"mustChange"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

func (a *api) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if len(r.Header.Values("Authorization")) != 0 || r.URL.RawQuery != "" {
		fail(w, 400, "请使用账号和密码登录")
		return
	}
	if !decode(w, r, &in) {
		return
	}
	if !accountName.MatchString(in.Name) || len(in.Password) > 512 || in.Password == "" {
		fail(w, 401, badCredentials.Error())
		return
	}
	if !acquireHash(w) {
		return
	}
	defer releaseHash()
	browser := consoleSession(r)
	kind := "HTTP API"
	if browser.prefix != "" {
		kind = "控制台"
	}
	result, err := a.store.issueSession(withLoginOrigin(r, kind), in.Name, in.Password, true, browser)
	if errors.Is(err, badCredentials) {
		fail(w, 401, badCredentials.Error())
		return
	}
	if err != nil {
		report(w, err)
		return
	}
	if browser.prefix != "" {
		browser.login(w, r, in.Name, result)
		return
	}
	respond(w, 200, result)
}

func (s *Store) signInFor(ctx context.Context, name, password string, interactive bool) (loginResponse, error) {
	return s.issueSession(ctx, name, password, interactive, browserSession{})
}

// SDK logins cannot complete the interactive password rotation. Reject them
// before creating a session or evicting a valid interactive login.
func (s *Store) issueSession(ctx context.Context, name, password string, interactive bool, browser browserSession) (loginResponse, error) {
	var out loginResponse
	var encoded string
	var version int64
	err := s.pool.QueryRow(ctx, `SELECT password_hash,version FROM vela.users WHERE name=$1 AND NOT disabled AND (locked_until IS NULL OR locked_until<=clock_timestamp())`, name).Scan(&encoded, &version)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, offline
	}
	if !passwordMatches(encoded, password) {
		if err = s.failedLogin(ctx, name, version); err != nil {
			return out, offline
		}
		return out, badCredentials
	}
	// Lock only the account, never the configuration writer, during login.
	// Recheck version AFTER hashing so a concurrent password reset always wins.
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var role string
		e := tx.QueryRow(ctx, `SELECT u.must_change,u.role FROM vela.users u CROSS JOIN vela.control c WHERE u.name=$1 AND u.version=$2 AND NOT u.disabled AND (u.locked_until IS NULL OR u.locked_until<=clock_timestamp()) AND c.store_id=$3 AND c.key_id=$4 AND c.schema_version=$5 FOR UPDATE OF u`, name, version, s.storeID, s.mark, schemaVersion).Scan(&out.MustChange, &role)
		if errors.Is(e, pgx.ErrNoRows) {
			return badCredentials
		}
		if e != nil {
			return e
		}
		if !interactive && (out.MustChange || role == "auditor") {
			return badCredentials
		}
		if _, e = tx.Exec(ctx, `UPDATE vela.users SET failures=0,locked_until=NULL WHERE name=$1 AND failures>0`, name); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, `DELETE FROM vela.sessions WHERE name=$1 AND (expires_at<=clock_timestamp() OR hash IN (SELECT hash FROM vela.sessions WHERE name=$1 ORDER BY created_at DESC,hash OFFSET 11))`, name); e != nil {
			return e
		}
		ttl := 8 * 60 * 60
		if out.MustChange {
			ttl = 10 * 60
		}
		var secret [32]byte
		rand.Read(secret[:])
		out.Token = base64.RawURLEncoding.EncodeToString(secret[:])
		var hash string
		if browser.prefix == "" {
			out.Token = sessionPrefix + out.Token
			hash = digest(out.Token)
		} else {
			// Browser credentials are not Bearers, even with a vs1_ prefix added.
			hash = browser.sessionHash(out.Token)
			if browser.hash != "" {
				if _, err := tx.Exec(ctx, `DELETE FROM vela.sessions WHERE hash=$1`, browser.hash); err != nil {
					return err
				}
			}
		}
		info := loginSource(ctx)
		if err := tx.QueryRow(ctx, `INSERT INTO vela.sessions(hash,name,version,expires_at,source_ip,device) VALUES($1,$2,$3,clock_timestamp()+$4*interval '1 second',$5,$6) RETURNING expires_at`, hash, name, version, ttl, info.ip, info.device).Scan(&out.ExpiresAt); err != nil {
			return err
		}
		return recordLogin(ctx, tx, name, "success")
	})
	if errors.Is(err, badCredentials) {
		if e := s.failedLogin(ctx, name, 0); e != nil {
			return loginResponse{}, offline
		}
	}
	if err != nil {
		return loginResponse{}, err
	}
	return out, nil
}
func (a *api) logout(w http.ResponseWriter, r *http.Request) {
	err := a.store.update(func(tx *writeTx) error {
		tx.batch.Queue(`DELETE FROM vela.sessions WHERE hash=$1`, currentSession(r).hash)
		return nil
	}, a.guard(r))
	if err != nil {
		report(w, err)
		return
	}
	consoleSession(r).clear(w)
	w.WriteHeader(204)
}
func (a *api) password(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current string `json:"currentPassword"`
		New     string `json:"newPassword"`
	}
	if !decode(w, r, &in) {
		return
	}
	if n := utf8.RuneCountInString(in.New); n < 12 || n > 128 || strings.TrimSpace(in.New) != in.New || strings.IndexFunc(in.New, unicode.IsControl) >= 0 || in.Current == in.New || len(in.Current) > 512 {
		fail(w, 400, "新密码应为 12–128 个字符，不能包含控制字符、首尾空格或与原密码相同")
		return
	}
	if !acquireHash(w) {
		return
	}
	defer releaseHash()
	name := principal(r).Name
	var encoded string
	var version int64
	e := a.store.pool.QueryRow(r.Context(), `SELECT password_hash,version FROM vela.users WHERE name=$1 AND (locked_until IS NULL OR locked_until<=clock_timestamp())`, name).Scan(&encoded, &version)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		report(w, e)
		return
	}
	if !passwordMatches(encoded, in.Current) {
		if encoded != "" {
			if e = a.store.failedLogin(withLoginOrigin(r, "密码确认"), name, version); e != nil {
				report(w, e)
				return
			}
		}
		fail(w, 400, "当前密码不正确或账号暂时锁定")
		return
	}
	replacement := passwordHash(in.New)
	e = a.store.update(func(tx *writeTx) error {
		tx.batch.Queue(`UPDATE vela.users SET password_hash=$1,must_change=false,failures=0,locked_until=NULL,version=version+1 WHERE name=$2 AND version=$3`, replacement, name, version).Exec(checkOne)
		tx.batch.Queue(`DELETE FROM vela.sessions WHERE name=$1`, name)
		return logEvent(tx, "", "修改密码", name, name)
	}, a.guard(r))
	if e != nil {
		report(w, e)
		return
	}
	consoleSession(r).clear(w)
	w.WriteHeader(204)
}
