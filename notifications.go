package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// A restored database receives a new store ID. Receipts are retained, but
// pending notifications from the old store must never be replayed.
var notificationBackupTables = []string{
	"vela.channels (id,owner,name,kind,created_at,fingerprint,payload)",
	"vela.outbox (proposal_id,channel_id,source_store,status,attempts,created_at,ready_at)",
}

type channelInfo struct {
	SecurityAlerts bool      `json:"securityAlerts,omitempty"`
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Kind           string    `json:"kind"`
	CreatedAt      time.Time `json:"createdAt"`
	Status         string    `json:"status,omitempty"`
	Attempts       int       `json:"attempts"`
}

// Keep the credential type separate from anything serialized in API responses.
type webhookCredentials struct {
	URL    string `json:"url"`
	Secret string `json:"secret"`
}

var hookToken = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,128}$`)

func (v webhookCredentials) valid(kind string) bool {
	var prefix string
	switch kind {
	case "feishu":
		prefix = "https://open.feishu.cn/open-apis/bot/v2/hook/"
	case "lark":
		prefix = "https://open.larksuite.com/open-apis/bot/v2/hook/"
	default:
		return false
	}
	// Exact literal origin and path, no userinfo, port, escapes or query.
	token, ok := strings.CutPrefix(v.URL, prefix)
	return ok && hookToken.MatchString(token) && len(v.Secret) <= 256 &&
		strings.IndexFunc(v.Secret, func(r rune) bool { return r < '!' || r > '~' }) < 0
}

func (s *Store) hookFingerprint(owner, address string) []byte {
	mac := hmac.New(sha256.New, s.dataKey)
	mac.Write([]byte("vela/channel/fingerprint/v1\x00" + owner + "\x00" + address))
	return mac.Sum(nil)
}

var channelBucket = []byte("vela/channel/v1\x00")

func (c channelInfo) binding(owner string) []byte {
	return []byte(owner + "\x00" + c.ID + "\x00" + c.Kind + "\x00" + c.Name)
}

func (s *Store) openHook(owner string, c channelInfo, fingerprint, payload []byte) (webhookCredentials, bool) {
	var v webhookCredentials
	raw, err := s.decode(channelBucket, c.binding(owner), payload)
	if err != nil || json.Unmarshal(raw, &v) != nil || !v.valid(c.Kind) || !hmac.Equal(s.hookFingerprint(owner, v.URL), fingerprint) {
		return webhookCredentials{}, false
	}
	return v, true
}

func (s *Store) verifyChannels(ctx context.Context, tx pgx.Tx) error {
	var c channelInfo
	var owner string
	var fingerprint, payload []byte
	if !checkBackupRows(ctx, tx, `SELECT id,owner,name,kind,fingerprint,payload FROM vela.channels`,
		[]any{&c.ID, &owner, &c.Name, &c.Kind, &fingerprint, &payload}, func() bool {
			_, ok := s.openHook(owner, c, fingerprint, payload)
			return ok
		}) {
		return errors.New("invalid notification channel")
	}
	return nil
}

func (a *api) notificationRoutes(mux *http.ServeMux) {
	const path = "/v1/users/{name}/channels"
	mux.HandleFunc("GET "+path, a.channels)
	mux.HandleFunc("POST "+path, a.channels)
	mux.HandleFunc("DELETE "+path+"/{id}", a.channels)
}

func (a *api) channels(w http.ResponseWriter, r *http.Request) {
	owner, actor := r.PathValue("name"), principal(r)
	if !actor.web() || actor.Role != "admin" && actor.Name != owner {
		report(w, forbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case "GET":
		items, err := a.store.channelList(r.Context(), owner)
		if err != nil {
			report(w, err)
			return
		}
		respond(w, http.StatusOK, items)
	case "POST":
		var in struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
			webhookCredentials
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if !decode(w, r, &in) {
			return
		}
		info, err := a.store.addChannel(owner, actor.Name, in.Name, in.Kind, in.webhookCredentials, a.guard(r))
		if err != nil {
			report(w, err)
			return
		}
		respond(w, http.StatusCreated, info)
	case "DELETE":
		id := r.PathValue("id")
		err := a.store.update(func(tx *writeTx) error {
			res, err := tx.Exec(tx.ctx, `DELETE FROM vela.channels WHERE id=$1 AND owner=$2`, id, owner)
			if err != nil {
				return err
			}
			if res.RowsAffected() != 1 {
				return missing
			}
			tx.batch.Queue(`UPDATE vela.login_alerts SET status='cancelled' WHERE channel_id=$1 AND status IN ('pending','sending')`, id)
			return logEvent(tx, "", "解绑通知渠道", actor.Name, owner+" / "+id)
		}, a.guard(r))
		if err != nil {
			report(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Store) channelList(ctx context.Context, owner string) ([]channelInfo, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vela.users WHERE name=$1)`, owner).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, missing
	}
	rows, err := s.pool.Query(ctx, `SELECT c.id,c.name,c.kind,c.created_at,c.security_alerts,coalesce(o.status,''),coalesce(o.attempts,0)
		FROM vela.channels c LEFT JOIN LATERAL (
			SELECT status,attempts FROM vela.outbox WHERE channel_id=c.id ORDER BY proposal_id DESC LIMIT 1
		) o ON true WHERE c.owner=$1 ORDER BY c.created_at DESC,c.id`, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (channelInfo, error) {
		var c channelInfo
		err := row.Scan(&c.ID, &c.Name, &c.Kind, &c.CreatedAt, &c.SecurityAlerts, &c.Status, &c.Attempts)
		return c, err
	})
}

func (s *Store) addChannel(owner, actor, name, kind string, hook webhookCredentials, guards ...writeGuard) (channelInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 40 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return channelInfo{}, invalid("请输入 1 到 40 字的渠道名称")
	}
	if !hook.valid(kind) {
		return channelInfo{}, invalid("请核对飞书或 Lark 机器人的 Webhook 地址与签名密钥")
	}
	c := channelInfo{ID: rand.Text(), Name: name, Kind: kind}
	fingerprint := s.hookFingerprint(owner, hook.URL)
	raw, err := json.Marshal(hook)
	if err != nil {
		return channelInfo{}, err
	}
	payload := s.encode(channelBucket, c.binding(owner), raw)
	err = s.update(func(tx *writeTx) error {
		var exists, duplicate bool
		var count int
		err := tx.QueryRow(tx.ctx, `SELECT EXISTS(SELECT 1 FROM vela.users WHERE name=$1),
			count(*),coalesce(bool_or(name=$2 OR fingerprint=$3),false) FROM vela.channels WHERE owner=$1`,
			owner, name, fingerprint).Scan(&exists, &count, &duplicate)
		if err != nil {
			return err
		}
		if !exists {
			return missing
		}
		if duplicate {
			return invalid("此账号已绑定相同名称或地址的通知渠道")
		}
		if count >= 8 {
			return invalid("每个账号最多绑定 8 个通知渠道")
		}
		if err := tx.QueryRow(tx.ctx, `INSERT INTO vela.channels(id,owner,name,kind,fingerprint,payload)
			VALUES($1,$2,$3,$4,$5,$6) RETURNING created_at`, c.ID, owner, name, kind, fingerprint, payload).Scan(&c.CreatedAt); err != nil {
			return err
		}
		return logEvent(tx, "", "绑定通知渠道", actor, owner+" / "+kind+" / "+c.ID)
	}, guards...)
	return c, err
}

func (s *Store) enqueueNotifications(tx *writeTx, p Proposal) error {
	if p.Assignee == "" {
		return nil
	}
	// This batch entry follows the proposal INSERT. No HTTP or secret
	// decryption occurs under the configuration writer lock.
	tx.batch.Queue(`INSERT INTO vela.outbox(proposal_id,channel_id,source_store)
		SELECT $1,c.id,v.store_id FROM vela.channels c CROSS JOIN vela.control v
		WHERE c.owner=$2 AND v.singleton ON CONFLICT(proposal_id,channel_id) DO NOTHING`, p.ID, p.Assignee)
	return nil
}
