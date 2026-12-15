package main

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var accountName = regexp.MustCompile(`^[a-z][a-z0-9_.-]{2,47}$`)

type userInfo struct {
	Principal
	Disabled   bool      `json:"disabled"`
	MustChange bool      `json:"mustChange"`
	Version    int64     `json:"version"`
	CreatedAt  time.Time `json:"createdAt"`
}
type newAccount struct {
	User              userInfo `json:"user"`
	TemporaryPassword string   `json:"temporaryPassword"`
}
type accountEdit struct {
	Role     string   `json:"role"`
	Spaces   []string `json:"spaces"`
	Disabled *bool    `json:"disabled"`
	Version  int64    `json:"version"`
}

const userColumns = `name,role,spaces,disabled,must_change,version,created_at`

func readUser(row pgx.Row) (userInfo, error) {
	var v userInfo
	err := row.Scan(&v.Name, &v.Role, &v.Spaces, &v.Disabled, &v.MustChange, &v.Version, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = missing
	}
	return v, err
}
func (a *api) accountRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/password", a.password)
	mux.HandleFunc("POST /v1/logout", a.logout)
	mux.HandleFunc("GET /v1/users", a.users)
	mux.HandleFunc("POST /v1/users", a.users)
	mux.HandleFunc("PATCH /v1/users/{name}", a.users)
	mux.HandleFunc("POST /v1/users/{name}/reset", a.users)
	mux.HandleFunc("GET /v1/approvers", a.approvers)
}
func validAccount(p Principal) bool {
	if !accountName.MatchString(p.Name) || p.Name == "system" || p.Name == "admin" || p.Name == "root" || p.Name == "reader" || p.Name == "demo" {
		return false
	}
	if p.Role == "auditor" {
		return len(p.Spaces) == 0
	}
	return p.Role != "app" && len(p.Spaces) <= 512 && p.validGrant()
}
func (a *api) users(w http.ResponseWriter, r *http.Request) {
	if principal(r).Role != "admin" {
		report(w, forbidden)
		return
	}
	if r.Method == "GET" {
		rows, e := a.store.pool.Query(r.Context(), `SELECT `+userColumns+` FROM vela.users ORDER BY (role='admin') DESC,created_at DESC,name`)
		if e != nil {
			report(w, e)
			return
		}
		users, e := pgx.CollectRows(rows, func(row pgx.CollectableRow) (userInfo, error) { return readUser(row) })
		if e != nil {
			report(w, e)
			return
		}
		respond(w, 200, users)
		return
	}
	var in accountEdit
	var acct userInfo
	var temporary, encoded string
	create := r.PathValue("name") == ""
	reset := !create && r.Method == "POST"
	acct.Name = r.PathValue("name")
	if create {
		if !decode(w, r, &acct.Principal) {
			return
		}
	} else if acct.Name == "admin" {
		report(w, forbidden)
		return
	} else if reset {
		var req struct {
			Version int64 `json:"version"`
		}
		if !decode(w, r, &req) {
			return
		}
		in.Version = req.Version
	} else {
		if !decode(w, r, &in) {
			return
		}
		if in.Disabled == nil {
			fail(w, 400, "请明确是否停用此账号")
			return
		}
		acct.Role, acct.Spaces, acct.Disabled = in.Role, in.Spaces, *in.Disabled
	}
	if !reset {
		if !validAccount(acct.Principal) {
			fail(w, 400, "请检查用户名、角色和授权空间，不能使用系统保留名")
			return
		}
		if acct.Spaces == nil {
			acct.Spaces = []string{}
		}
		slices.Sort(acct.Spaces)
		acct.Spaces = slices.Compact(acct.Spaces)
	}
	if create || reset {
		if !acquireHash(w) {
			return
		}
		defer releaseHash()
		temporary = rand.Text()
		encoded = passwordHash(temporary)
	}
	actor := principal(r).Name
	err := a.store.update(func(tx *writeTx) error {
		var old userInfo
		var err error
		if create {
			var taken bool
			if err = tx.QueryRow(tx.ctx, `SELECT EXISTS(SELECT 1 FROM vela.users WHERE name=$1 UNION ALL SELECT 1 FROM vela.token_names WHERE name=$1)`, acct.Name).Scan(&taken); err != nil {
				return err
			}
			if taken {
				return invalid("用户名已被账号或历史凭据占用")
			}
		} else {
			old, err = readUser(tx.QueryRow(tx.ctx, `SELECT `+userColumns+` FROM vela.users WHERE name=$1`, acct.Name))
			if err != nil {
				return err
			}
			if old.Version != in.Version {
				return conflict
			}
		}
		if !reset {
			for _, ns := range acct.Spaces {
				if _, err = activeSpace(tx, ns); err != nil && !slices.Contains(old.Spaces, ns) {
					return invalid("授权空间不存在或已归档")
				}
			}
		}
		action := "创建用户"
		switch {
		case create:
			acct, err = readUser(tx.QueryRow(tx.ctx, `INSERT INTO vela.users(name,role,spaces,password_hash) VALUES($1,$2,$3,$4) RETURNING `+userColumns, acct.Name, acct.Role, acct.Spaces, encoded))
		case reset:
			action = "重置密码"
			acct, err = readUser(tx.QueryRow(tx.ctx, `UPDATE vela.users SET password_hash=$2,must_change=true,failures=0,locked_until=NULL,version=version+1 WHERE name=$1 RETURNING `+userColumns, acct.Name, encoded))
		default:
			action = "调整用户权限"
			if acct.Disabled != old.Disabled {
				if acct.Disabled {
					action = "停用用户"
				} else {
					action = "启用用户"
				}
			}
			acct, err = readUser(tx.QueryRow(tx.ctx, `UPDATE vela.users SET role=$2,spaces=$3,disabled=$4,version=version+1 WHERE name=$1 RETURNING `+userColumns, acct.Name, acct.Role, acct.Spaces, acct.Disabled))
			if err == nil {
				err = a.store.closeIneligible(tx, acct, actor)
			}
		}
		if err != nil {
			return err
		}
		if !create {
			tx.batch.Queue(`DELETE FROM vela.sessions WHERE name=$1`, acct.Name)
		}
		return logEvent(tx, "", action, actor, acct.Name+" / "+acct.Role+" / "+strings.Join(acct.Spaces, ", ")+" / disabled="+strconv.FormatBool(acct.Disabled))
	}, a.guard(r))
	if err != nil {
		report(w, err)
		return
	}
	if create {
		respond(w, 201, newAccount{acct, temporary})
	} else if reset {
		respond(w, 200, newAccount{acct, temporary})
	} else {
		respond(w, 200, acct)
	}
}

func verifyAccounts(ctx context.Context, tx pgx.Tx) error {
	var p Principal
	var encoded string
	if !checkBackupRows(ctx, tx, `SELECT name,role,spaces,password_hash FROM vela.users`, []any{&p.Name, &p.Role, &p.Spaces, &encoded}, func() bool {
		_, _, ok := parseHash(encoded)
		return ok && (p.Role == "admin" || validAccount(p))
	}) {
		return errors.New("invalid user record")
	}
	var bad bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vela.users u CROSS JOIN LATERAL unnest(u.spaces) ns(id) LEFT JOIN vela.namespaces n ON n.id=ns.id WHERE u.role<>'admin' AND n.id IS NULL) OR EXISTS(SELECT 1 FROM vela.users JOIN vela.token_names USING(name))`).Scan(&bad); err != nil || bad {
		return errors.New("invalid user scope or duplicate identity")
	}
	return nil
}
