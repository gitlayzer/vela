package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"maps"

	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/gitlayzer/vela/client"
)

const (
	tokenPrefix = "vela_"
	tokenBytes  = 32
)

type Principal struct {
	Name   string   `json:"name"`
	Role   string   `json:"role"`
	Spaces []string `json:"spaces"`
}

type principalKey struct{}
type streamKey struct{}

func hasStreamContext(r *http.Request) bool { return r.Context().Value(streamKey{}) != nil }

func principal(r *http.Request) Principal {
	p, _ := r.Context().Value(principalKey{}).(Principal)
	return p
}

func (p Principal) CanPublish() bool { return p.Role == "admin" || p.Role == "publisher" }
func (p Principal) CanEdit() bool    { return p.CanPublish() || p.Role == "editor" }
func (p Principal) web() bool        { return p.CanEdit() || p.Role == "viewer" || p.Role == "auditor" }

func (p Principal) Allows(ns string) bool {
	if p.Role == "auditor" || !client.ValidName(ns) {
		return false
	}
	// Only the environment reader gets the wildcard. Stored scopes are literal IDs.
	if p.Role == "admin" || (p.Role == "app" && p.Name == "reader" && len(p.Spaces) == 1 && p.Spaces[0] == "*") {
		return true
	}
	return (p.web() || p.Role == "app") && slices.Contains(p.Spaces, ns)
}

// The middleware runs before ServeMux populates PathValue. Every identifier is
// URL-safe ASCII, so reject escaped paths instead of splitting a decoded %2F
// differently from ServeMux. Methods and suffixes are exact allowlists.
func (p Principal) permits(method string, u *url.URL) bool {
	path, ok := strings.CutPrefix(u.Path, "/v1/")
	if !ok || u.RawPath != "" || (!p.web() && p.Role != "app") {
		return false
	}
	admin := p.Role == "admin"
	get := method == "GET"
	if path == "watch" {
		keys, valid := watchKeys(u.RawQuery)
		if !get || !valid {
			return false
		}
		for _, k := range keys {
			if !p.Allows(k.Namespace) {
				return false
			}
		}
		return true
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["namespace"]) > 1 {
		return false
	}
	switch path {
	case "security/logins", "security/devices":
		return p.web() && get && (q.Get("scope") != "all" || admin || path == "security/logins" && p.Role == "auditor")
	case "security/revoke":
		return p.web() && method == "POST"
	case "security/channel":
		return admin && method == "POST"
	case "security/audit":
		return get && (admin || p.Role == "auditor")
	case "password", "logout":
		return p.web() && method == "POST"
	case "users":
		return admin && (get || method == "POST")
	case "approvers":
		return get && p.CanEdit() && p.Allows(q.Get("namespace"))
	case "spaces":
		return get && p.web() || method == "POST" && admin
	case "spaces/history", "metrics", "status", "backup":
		return get && admin
	case "tokens":
		return admin && (get || method == "POST")
	case "configs", "audit", "export", "releases":
		return get && p.web() && p.Allows(q.Get("namespace"))
	case "import":
		return method == "POST" && p.CanPublish() && p.Allows(q.Get("namespace"))
	}
	parts := strings.SplitN(path, "/", 7)
	if len(parts) < 2 || !client.ValidName(parts[1]) {
		return false
	}
	switch parts[0] {
	case "users":
		if !accountName.MatchString(parts[1]) || !p.web() || p.Role == "auditor" {
			return false
		}
		if len(parts) >= 3 && parts[2] == "channels" {
			return (admin || p.Name == parts[1]) && (len(parts) == 3 && (get || method == "POST") || len(parts) == 4 && method == "DELETE" && client.ValidName(parts[3]))
		}
		return admin && (len(parts) == 2 && method == "PATCH" || len(parts) == 3 && parts[2] == "reset" && method == "POST")
	case "tokens":
		return admin && len(parts) == 2 && method == "DELETE"
	case "spaces":
		return admin && (len(parts) == 2 && (method == "PATCH" || method == "DELETE") ||
			len(parts) == 3 && method == "POST" && parts[2] == "restore")
	case "releases":
		// The release handler must check the namespace of the stored proposal.
		if len(parts) != 3 || method != "POST" {
			return false
		}
		switch parts[2] {
		case "approve", "reject":
			return p.CanPublish()
		case "withdraw":
			return p.CanEdit()
		}
	case "configs":
		if len(parts) < 4 || !p.Allows(parts[1]) || !client.ValidName(parts[2]) || !client.ValidName(parts[3]) {
			return false
		}
		if q.Has("namespace") && q.Get("namespace") != parts[1] {
			return false
		}
		switch len(parts) {
		case 4:
			return get || p.CanPublish() && (method == "PUT" || method == "DELETE")
		case 5:
			switch parts[4] {
			case "watch":
				return get
			case "history":
				return get && p.web()
			case "sensitivity":
				return admin && method == "POST"
			case "reveal":
				return p.CanPublish() && method == "POST"
			case "proposals":
				return method == "POST" && p.CanEdit()
			case "rollback", "promote":
				return method == "POST" && p.CanPublish()
			case "gray":
				return get && p.web() || p.CanPublish() && (method == "PUT" || method == "DELETE")
			}
		case 6:
			_, err := strconv.ParseUint(parts[5], 10, 64)
			return get && p.web() && parts[4] == "revisions" && err == nil
		}
	}
	return false
}

func (a *api) authenticate(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	var p Principal
	var key tokenKey
	var expires *time.Time
	auth := r.Header.Get("Authorization")
	hash := consoleSession(r).hash
	if hash == "" && len(r.Header.Values("Authorization")) == 1 && strings.HasPrefix(auth, "Bearer "+sessionPrefix) && len(auth) == len("Bearer "+sessionPrefix)+base64.RawURLEncoding.EncodedLen(32) {
		hash = digest(auth[7:])
	}
	switch {
	case hash != "":
		v, err := a.store.session(r.Context(), a.store.pool, hash)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			report(w, offline)
			return nil, false
		}
		if err == nil {
			if v.mustChange && r.URL.Path != "/v1/password" && r.URL.Path != "/v1/logout" {
				fail(w, 403, "首次登录请先修改密码")
				return nil, false
			}
			a.store.touchSession(r.Context(), v)
			p = v.Principal
			r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, v))
		}
	case len(r.Header.Values("Authorization")) != 1:
		// Missing or ambiguous credentials.
	case equalToken(auth, a.opts.reader):
		p = Principal{"reader", "app", []string{"*"}}
	case strings.HasPrefix(auth, "Bearer "+tokenPrefix) && len(auth) == len("Bearer "+tokenPrefix)+base64.RawURLEncoding.EncodedLen(tokenBytes):
		key = tokenKey{a.store, digest(auth[len("Bearer "):])}
		if info, ok := key.lookup(); ok {
			p, expires = info.Principal, info.ExpiresAt
		}
	}
	if p.Role == "" {
		fail(w, http.StatusUnauthorized, "身份验证失败，请重新登录或检查应用凭据")
		return nil, false
	}
	if !p.permits(r.Method, r.URL) {
		fail(w, http.StatusForbidden, "无权访问此接口或命名空间")
		return nil, false
	}
	ctx := r.Context()
	// Do not mistake a raw config whose data ID happens to be "watch" for SSE.
	stream := r.URL.Path == "/v1/watch" || (strings.Count(r.URL.Path, "/") == 6 && strings.HasSuffix(r.URL.Path, "/watch"))
	if v := currentSession(r); stream && v.hash != "" && !hasStreamContext(r) {
		ctx = context.WithValue(a.store.watchSession(ctx, v), streamKey{}, true)
	}
	if key.store != nil && r.Method == "GET" && stream && !hasStreamContext(r) {
		ctx = context.WithValue(ctx, streamKey{}, true)
		ctx = key.subscribe(ctx, p, expires)
		if ctx.Err() != nil {
			fail(w, http.StatusUnauthorized, "身份验证失败，请重新登录或检查应用凭据")
			return nil, false
		}
	}
	return r.WithContext(context.WithValue(ctx, principalKey{}, p)), true
}

// The lookup key is SHA-256(secret). The public ID is independently generated
// so listing and revoking tokens never require disclosing even that digest.
type tokenKey struct {
	store *Store
	hash  string
}

type tokenInfo struct {
	Principal
	ID        string     `json:"id"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

func (p Principal) validGrant() bool {
	switch p.Role {
	case "app", "viewer", "editor", "publisher":
	default:
		return false
	}
	switch strings.ToLower(p.Name) {
	case "", "admin", "root", "demo", "reader":
		return false
	}
	if utf8.RuneCountInString(p.Name) > 64 || len(p.Spaces) == 0 {
		return false
	}
	for _, r := range p.Name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_.-@", r) {
			return false
		}
	}
	for _, ns := range p.Spaces {
		if !client.ValidName(ns) {
			return false
		}
	}
	return true
}

func loadGrants(ctx context.Context, tx pgx.Tx) (map[string]tokenInfo, error) {
	rows, e := tx.Query(ctx, `SELECT id,name,hash,info FROM vela.tokens`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	grants := map[string]tokenInfo{}
	for rows.Next() {
		var id, name, hash string
		var info tokenInfo
		if e = rows.Scan(&id, &name, &hash, &info); e != nil {
			return nil, e
		}
		if id != info.ID || name != strings.ToLower(info.Name) || !info.validGrant() || !client.ValidName(id) {
			return nil, wrongDB
		}
		grants[hash] = info
	}
	return grants, rows.Err()
}
func (k tokenKey) lookup() (tokenInfo, bool) {
	s := k.store
	s.visibility.RLock()
	defer s.visibility.RUnlock()
	t, ok := s.tokens[k.hash]
	if !ok || t.Role != "app" || t.ExpiresAt != nil && !time.Now().Before(*t.ExpiresAt) {
		return tokenInfo{}, false
	}
	t.Spaces = slices.DeleteFunc(slices.Clone(t.Spaces), func(id string) bool { n, ok := s.namespaces[id]; return !ok || n.Archived })
	return t, len(t.Spaces) > 0
}

// Serialize permission-sensitive writes with password changes, revocations and
// scope updates. Reuse the transaction connection even with a one-slot pool.
func (a *api) guard(r *http.Request) writeGuard {
	return a.store.sessionGuard(r.Context(), currentSession(r))
}

func (s *Store) sessionGuard(parent context.Context, v identity) writeGuard {
	return writeGuard{ctx: parent, check: func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := s.session(ctx, tx, v.hash)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err != nil || !sameSession(v, fresh) {
			return forbidden
		}
		return nil
	}}
}
func (s *Store) disconnectInvalid() {
	tokenControllers.Lock()
	defer tokenControllers.Unlock()
	for k, c := range tokenControllers.active {
		if k.store == s {
			if v, ok := k.lookup(); !ok || !c.matches(v.Principal) {
				k.disconnectLocked()
			}
		}
	}
}
func (a *api) tokenRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/tokens", a.tokens)
	mux.HandleFunc("POST /v1/tokens", a.tokens)
	mux.HandleFunc("DELETE /v1/tokens/{id}", a.tokens)
}

func (a *api) tokens(w http.ResponseWriter, r *http.Request) {
	if principal(r).Role != "admin" {
		fail(w, http.StatusForbidden, "仅管理员可管理令牌")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case "GET":
		rows := []tokenInfo{}
		a.store.visibility.RLock()
		for _, v := range a.store.tokens {
			if v.Role == "app" {
				rows = append(rows, v)
			}
		}
		a.store.visibility.RUnlock()
		slices.SortFunc(rows, func(a, b tokenInfo) int { return b.CreatedAt.Compare(a.CreatedAt) })
		respond(w, http.StatusOK, rows)
	case "POST":
		var input struct {
			Principal
			ExpiresAt *time.Time `json:"expiresAt"`
		}
		if !decode(w, r, &input) {
			return
		}
		info, secret, err := a.store.mintToken(input.Principal, input.ExpiresAt, a.guard(r))
		if err != nil {
			report(w, err)
			return
		}
		respond(w, http.StatusCreated, struct {
			tokenInfo
			Token string `json:"token"`
		}{info, secret})
	case "DELETE":
		if err := a.store.revokeToken(r.PathValue("id"), a.guard(r)); err != nil {
			report(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		fail(w, http.StatusMethodNotAllowed, "不支持的令牌操作")
	}
}

func (s *Store) mintToken(p Principal, expires *time.Time, guards ...writeGuard) (tokenInfo, string, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Role != "app" || !p.validGrant() {
		return tokenInfo{}, "", invalid("请填写有效的令牌名称、角色，并选择至少一个命名空间")
	}
	slices.Sort(p.Spaces)
	p.Spaces = slices.Compact(p.Spaces)
	var random [tokenBytes]byte
	rand.Read(random[:])
	secret := tokenPrefix + base64.RawURLEncoding.EncodeToString(random[:])
	hash := digest(secret)
	info := tokenInfo{Principal: p, ID: rand.Text(), ExpiresAt: expires}
	err := s.update(func(tx *writeTx) error {
		info.CreatedAt = time.Now().UTC()
		if expires != nil && !expires.After(info.CreatedAt) {
			return invalid("到期时间必须晚于当前时间")
		}
		for _, ns := range info.Spaces {
			if _, e := activeSpace(tx, ns); e != nil {
				return invalid("命名空间不存在或已停用，请刷新后重试")
			}
		}
		name := strings.ToLower(p.Name)
		var taken bool
		if e := tx.QueryRow(tx.ctx, `SELECT EXISTS(SELECT 1 FROM vela.token_names WHERE name=$1 UNION ALL SELECT 1 FROM vela.users WHERE name=$1)`, name).Scan(&taken); e != nil {
			return e
		}
		if taken {
			return invalid("此名称已使用，撤销或到期后也不可重复使用")
		}
		tx.batch.Queue(`INSERT INTO vela.token_names(name) VALUES($1)`, name)
		tx.batch.Queue(`INSERT INTO vela.tokens(id,name,hash,info) VALUES($1,$2,$3,$4)`, info.ID, name, hash, info)
		tx.grants = maps.Clone(s.tokens)
		tx.grants[hash] = info
		return logEvent(tx, "", "签发令牌", "admin", info.Name+" / "+info.Role+" / "+strings.Join(info.Spaces, ", "))
	}, guards...)
	if err != nil {
		return tokenInfo{}, "", err
	}
	return info, secret, nil
}

func (s *Store) revokeToken(id string, guards ...writeGuard) error {
	return s.update(func(tx *writeTx) error {
		for hash, info := range s.tokens {
			if info.ID == id {
				tx.batch.Queue(`DELETE FROM vela.tokens WHERE id=$1`, id).Exec(checkOne)
				tx.grants = maps.Clone(s.tokens)
				delete(tx.grants, hash)
				return logEvent(tx, "", "撤销令牌", "admin", info.Name+" / "+info.Role)
			}
		}
		return missing
	}, guards...)
}

// One recheck per streaming token per second covers replicated deletions and
// deactivated spaces. Local revocation cancels all streams at commit, and each
// request's own deadline enforces expiry even while a DB read is blocked.
type tokenController struct {
	user    Principal
	streams map[context.Context]context.CancelFunc
	done    chan struct{}
}

func (c *tokenController) matches(p Principal) bool {
	return c.user.Name == p.Name && c.user.Role == p.Role && slices.Equal(c.user.Spaces, p.Spaces)
}

var tokenControllers = struct {
	sync.Mutex
	active map[tokenKey]*tokenController
}{active: make(map[tokenKey]*tokenController)}

func (k tokenKey) subscribe(parent context.Context, p Principal, expires *time.Time) context.Context {
	var ctx context.Context
	var cancel context.CancelFunc
	if expires == nil {
		ctx, cancel = context.WithCancel(parent)
	} else {
		ctx, cancel = context.WithDeadline(parent, *expires)
	}
	tokenControllers.Lock()
	c := tokenControllers.active[k]
	if c == nil || !c.matches(p) {
		k.disconnectLocked()
		c = &tokenController{p, make(map[context.Context]context.CancelFunc), make(chan struct{})}
		tokenControllers.active[k] = c
		go k.monitor(c)
	}
	c.streams[ctx] = cancel
	tokenControllers.Unlock()
	context.AfterFunc(ctx, func() {
		tokenControllers.Lock()
		defer tokenControllers.Unlock()
		delete(c.streams, ctx)
		if len(c.streams) == 0 && tokenControllers.active[k] == c {
			k.disconnectLocked()
		}
	})
	// A revoke between the original lookup and registration must not leave
	// a new stream running, even until the next monitor tick.
	if info, ok := k.lookup(); !ok || !c.matches(info.Principal) {
		cancel()
	}
	return ctx
}

func (k tokenKey) disconnectLocked() {
	if c := tokenControllers.active[k]; c != nil {
		delete(tokenControllers.active, k)
		close(c.done)
		for _, cancel := range c.streams {
			cancel()
		}
	}
}

func (k tokenKey) monitor(c *tokenController) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-tick.C:
		}
		if info, ok := k.lookup(); !ok || !c.matches(info.Principal) {
			tokenControllers.Lock()
			if tokenControllers.active[k] == c {
				k.disconnectLocked()
			}
			tokenControllers.Unlock()
			return
		}
	}
}
