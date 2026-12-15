package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type loginOriginKey struct{}
type loginOrigin struct{ ip, device string }

// Never persist untrusted forwarding headers, raw user agents or submitted user names.
// A proxy is itself the TCP peer; a device category is informational, not authority.
func withLoginOrigin(r *http.Request, kind string) context.Context {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	info := loginOrigin{device: kind}
	if ip := net.ParseIP(host); ip != nil {
		info.ip = ip.String()
	}
	if kind == "控制台" {
		agent := r.UserAgent()
		for _, pair := range [][2]string{{"Edg/", "Edge"}, {"Firefox/", "Firefox"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"}} {
			if strings.Contains(agent, pair[0]) {
				info.device = pair[1]
				break
			}
		}
		for _, os := range []string{"Android", "iPhone", "iPad", "Windows", "Mac OS", "Linux"} {
			if strings.Contains(agent, os) {
				info.device += " · " + os
				break
			}
		}
	}
	return context.WithValue(r.Context(), loginOriginKey{}, info)
}

func loginSource(ctx context.Context) loginOrigin {
	v, _ := ctx.Value(loginOriginKey{}).(loginOrigin)
	if v.device == "" {
		v.device = "Nacos"
	}
	return v
}

// The result, account lock and alert fan-out commit together. Unknown accounts
// are deliberately anonymous. Retention is enforced on write and on read.
func recordLogin(ctx context.Context, tx pgx.Tx, name, result string) error {
	info := loginSource(ctx)
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO vela.login_history(account,source_ip,device,result)
 VALUES(coalesce((SELECT name FROM vela.users WHERE name=$1),''),$2,$3,$4) RETURNING id::text`, name, info.ip, info.device, result).Scan(&id); err != nil {
		return err
	}
	if result == "locked" {
		if _, err := tx.Exec(ctx, `INSERT INTO vela.login_alerts(event_id,channel_id,source_store)
   SELECT $1::uuid,c.id,v.store_id FROM vela.channels c CROSS JOIN vela.control v
   WHERE c.owner='admin' AND c.security_alerts AND v.singleton ON CONFLICT DO NOTHING`, id); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `DELETE FROM vela.login_history WHERE occurred_at<now()-interval '30 days'
 OR id IN (SELECT id FROM vela.login_history ORDER BY occurred_at DESC,id DESC OFFSET 5000)`)
	return err
}

func (s *Store) failedLogin(ctx context.Context, name string, version int64) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		result := "failure"
		if version > 0 {
			var locked bool
			err := tx.QueryRow(ctx, `UPDATE vela.users SET failures=CASE WHEN locked_until IS NOT NULL THEN 1 ELSE failures+1 END,
    locked_until=CASE WHEN locked_until IS NULL AND failures>=7 THEN clock_timestamp()+interval '60 seconds' END
    WHERE name=$1 AND version=$2 AND NOT disabled AND (locked_until IS NULL OR locked_until<=clock_timestamp())
    RETURNING locked_until IS NOT NULL`, name, version).Scan(&locked)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if locked {
				result = "locked"
			}
		}
		return recordLogin(ctx, tx, name, result)
	})
}

func (s *Store) touchSession(ctx context.Context, v identity) {
	if !v.inactive {
		return
	}
	// A conditional write also coalesces simultaneous requests on different replicas.
	// Activity is approximate and never extends the original absolute expiry.
	_, _ = s.pool.Exec(ctx, `UPDATE vela.sessions SET last_active=clock_timestamp()
 WHERE hash=$1 AND last_active<now()-interval '1 minute' AND expires_at>clock_timestamp()`, v.hash)
}

type loginRecord struct {
	ID      string    `json:"id"`
	Account string    `json:"account"`
	At      time.Time `json:"at"`
	Source  string    `json:"source"`
	Device  string    `json:"device"`
	Result  string    `json:"result"`
	Alerts  []string  `json:"alerts"`
}
type onlineDevice struct {
	ID         string    `json:"id"`
	Account    string    `json:"account"`
	Source     string    `json:"source"`
	Device     string    `json:"device"`
	CreatedAt  time.Time `json:"createdAt"`
	LastActive time.Time `json:"lastActive"`
	ExpiresAt  time.Time `json:"expiresAt"`
	Current    bool      `json:"current"`
}

func (a *api) securityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/security/channel", a.alertChannel)
	mux.HandleFunc("GET /v1/security/logins", a.securityList)
	mux.HandleFunc("GET /v1/security/devices", a.securityList)
	mux.HandleFunc("POST /v1/security/revoke", a.revokeDevices)
	mux.HandleFunc("GET /v1/security/audit", a.securityList)
}

func (a *api) securityList(w http.ResponseWriter, r *http.Request) {
	actor := principal(r)
	q := r.URL.Query()
	account, result := q.Get("account"), q.Get("result")
	offset, err := strconv.Atoi(q.Get("offset"))
	if q.Has("offset") && (err != nil || offset < 0 || offset > 1000000) ||
		account != "" && !accountName.MatchString(account) ||
		result != "" && result != "success" && result != "failure" && result != "locked" ||
		q.Has("scope") && q.Get("scope") != "self" && q.Get("scope") != "all" {
		fail(w, 400, "请检查账号、结果或分页参数")
		return
	}
	if q.Get("scope") == "all" {
		if actor.Role != "admin" && !(actor.Role == "auditor" && r.URL.Path != "/v1/security/devices") {
			report(w, forbidden)
			return
		}
	} else {
		if account != "" && account != actor.Name {
			report(w, forbidden)
			return
		}
		account = actor.Name
	}
	ctx := r.Context()
	switch r.URL.Path {
	case "/v1/security/logins":
		rows, e := a.store.pool.Query(ctx, `SELECT h.id::text,h.account,h.occurred_at,h.source_ip,h.device,h.result,
   ARRAY(SELECT a.status FROM vela.login_alerts a WHERE a.event_id=h.id ORDER BY a.channel_id)
   FROM vela.login_history h WHERE ($1='' OR h.account=$1) AND ($2='' OR h.result=$2)
   AND h.occurred_at>=now()-interval '30 days' ORDER BY h.occurred_at DESC,h.id DESC LIMIT 26 OFFSET $3`, account, result, offset)
		securityPage(w, rows, e, pgx.RowToStructByPos[loginRecord])
	case "/v1/security/devices":
		rows, e := a.store.pool.Query(ctx, `SELECT t.device_id::text,t.name,t.source_ip,t.device,t.created_at,t.last_active,t.expires_at,t.hash=$1
   FROM vela.sessions t JOIN vela.users u USING(name) WHERE t.version=u.version AND NOT u.disabled
   AND t.expires_at>clock_timestamp() AND ($2='' OR t.name=$2) ORDER BY t.created_at DESC,t.device_id DESC LIMIT 26 OFFSET $3`, currentSession(r).hash, account, offset)
		securityPage(w, rows, e, pgx.RowToStructByPos[onlineDevice])
	case "/v1/security/audit":
		rows, e := a.store.pool.Query(ctx, `SELECT detail FROM vela.events WHERE detail->>'action' IN ('启用锁定告警','停用锁定告警','结束会话','保护敏感配置','解除敏感保护','查看敏感配置','调整用户权限','创建用户','停用用户','启用用户','重置密码','修改密码')
   AND ($1='' OR detail->>'actor'=$1) ORDER BY id DESC LIMIT 26 OFFSET $2`, account, offset)
		securityPage(w, rows, e, pgx.RowTo[Event])
	}
}

func securityPage[T any](w http.ResponseWriter, rows pgx.Rows, err error, scan pgx.RowToFunc[T]) {
	if err != nil {
		report(w, err)
		return
	}
	items, err := pgx.CollectRows(rows, scan)
	if err != nil {
		report(w, err)
		return
	}
	respond(w, 200, map[string]any{"items": items[:min(25, len(items))], "more": len(items) > 25})
}

func (a *api) revokeDevices(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Account string `json:"account"`
		ID      string `json:"id"`
		Others  bool   `json:"others"`
		Confirm bool   `json:"confirm"`
	}
	if !decode(w, r, &req) {
		return
	}
	v := currentSession(r)
	if req.Account != v.Name && v.Role != "admin" {
		report(w, forbidden)
		return
	}
	if !req.Confirm || !accountName.MatchString(req.Account) || req.Others != (req.ID == "") || len(req.ID) > 36 {
		fail(w, 400, "请选择设备并确认下线")
		return
	}
	var count int64
	err := a.store.update(func(tx *writeTx) error {
		// Serialize against a simultaneous login for this account.
		var version int64
		err := tx.QueryRow(tx.ctx, `SELECT version FROM vela.users WHERE name=$1 AND NOT disabled FOR UPDATE`, req.Account).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) {
			return missing
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(tx.ctx, `DELETE FROM vela.sessions WHERE name=$1 AND version=$2 AND expires_at>clock_timestamp()
    AND hash<>$3 AND ($4 OR device_id::text=$5)`, req.Account, version, v.hash, req.Others, req.ID)
		if err != nil {
			return err
		}
		count = tag.RowsAffected()
		if count == 0 {
			return missing
		}
		target := req.ID
		if req.Others {
			target = "其余设备"
		}
		return logEvent(tx, "", "结束会话", v.Name, req.Account+" / "+target+" / "+strconv.FormatInt(count, 10))
	}, a.guard(r))
	if err != nil {
		report(w, err)
		return
	}
	respond(w, 200, map[string]int64{"ended": count})
}
