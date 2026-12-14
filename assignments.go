package main

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

const eligibleSQL = `NOT disabled AND NOT must_change AND (role='admin' OR (role='publisher' AND $2=ANY(spaces)))`

func (a *api) approvers(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	if n, err := a.store.spaceInfo(ns); err != nil || n.Archived {
		report(w, missing)
		return
	}
	rows, err := a.store.pool.Query(r.Context(), `SELECT name,role FROM vela.users WHERE name<>$1 AND `+eligibleSQL+` ORDER BY role='admin',name`, principal(r).Name, ns)
	if err != nil {
		report(w, err)
		return
	}
	type candidate struct {
		Name string `json:"name"`
		Role string `json:"role"`
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		e := row.Scan(&c.Name, &c.Role)
		return c, e
	})
	if err != nil {
		report(w, err)
		return
	}
	respond(w, 200, list)
}

// Never silently open an assigned review to a different approver. Withdraw
// only the affected requests, in the same transaction as the account change.
// Stream IDs first and process one encrypted body at a time to bound memory.
func (s *Store) closeIneligible(tx *writeTx, u userInfo, actor string) error {
	rows, err := tx.Query(tx.ctx, `SELECT id FROM vela.proposals WHERE status='pending' AND
 ((assignee=$1 AND ($2 OR NOT namespace=ANY($3))) OR
 (author_name=$1 AND ($4 OR NOT namespace=ANY($3)))) ORDER BY id`, u.Name, u.Disabled || !u.CanPublish(), u.Spaces, u.Disabled || !u.CanEdit())
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	touched := map[string]bool{}
	for _, id := range ids {
		var v Proposal
		if err = s.readProposal(tx.QueryRow(tx.ctx, `SELECT id,namespace,status,payload FROM vela.proposals WHERE id=$1`, id), &v); err != nil {
			return err
		}
		if v.Status != "pending" || (v.Author != u.Name && v.Assignee != u.Name) {
			return wrongDB
		}
		now := time.Now().UTC()
		v.Status, v.Decided, v.Reviewer = "withdrawn", &now, actor
		v.Reason = "账号 " + u.Name + " 已停用或授权变更，申请自动撤回"
		raw, e := json.Marshal(v)
		if e != nil {
			return e
		}
		tag, e := tx.Exec(tx.ctx, `UPDATE vela.proposals SET status='withdrawn',payload=$2 WHERE id=$1 AND status='pending'`, id, s.encode(proposals, []byte(id), raw))
		if e != nil {
			return e
		}
		if e = checkOne(tag); e != nil {
			return e
		}
		if !touched[v.Namespace] {
			n, e := activeSpace(tx, v.Namespace)
			if e != nil {
				return e
			}
			if e = saveSpace(tx, n); e != nil {
				return e
			}
			touched[v.Namespace] = true
		}
		if e = logEvent(tx, v.Namespace, "权限变更撤回审批", actor, id+" / "+u.Name); e != nil {
			return e
		}
	}
	return nil
}
