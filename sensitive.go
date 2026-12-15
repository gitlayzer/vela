package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Policies are checked on the primary, not inferred from a possibly stale head.
// They cover every revision and pending proposal, even across a delete/recreate.
func isSensitive(ctx context.Context, db rowReader, k Key) (bool, error) {
	var hidden bool
	err := db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM vela.sensitive_keys WHERE namespace=$1 AND group_name=$2 AND data_id=$3)`, k.Namespace, k.Group, k.DataID).Scan(&hidden)
	return hidden, err
}

func (a *api) policies(w http.ResponseWriter, r *http.Request, ns string) (map[Key]bool, bool) {
	rows, err := a.store.pool.Query(r.Context(), `SELECT group_name,data_id FROM vela.sensitive_keys WHERE namespace=$1`, ns)
	if err != nil {
		report(w, offline)
		return nil, false
	}
	defer rows.Close()
	out := map[Key]bool{}
	for rows.Next() {
		k := Key{Namespace: ns}
		if rows.Scan(&k.Group, &k.DataID) != nil {
			report(w, offline)
			return nil, false
		}
		out[k] = true
	}
	if rows.Err() != nil {
		report(w, offline)
		return nil, false
	}
	return out, true
}

func (a *api) protected(w http.ResponseWriter, r *http.Request, k Key) (bool, bool) {
	if principal(r).Role == "app" {
		return false, true
	}
	hidden, err := isSensitive(r.Context(), a.store.pool, k)
	if err != nil {
		report(w, offline)
		return false, false
	}
	return hidden, true
}
func (m *Meta) mask() { m.Sensitive = true; m.Hash = ""; m.Note = ""; m.Size = 0 }
func (p *Proposal) mask() {
	p.Sensitive = true
	p.Request.Content = nil
	p.Request.Note = ""
	p.Reason = ""
}
func maskedGray(g *Gray) *Gray {
	if g == nil {
		return nil
	}
	copy := *g
	copy.Candidate.mask()
	copy.Candidate.Content = ""
	return &copy
}

func (a *api) sensitivity(w http.ResponseWriter, r *http.Request) {
	k, ok := key(w, r)
	if !ok {
		return
	}
	var in struct {
		Sensitive *bool   `json:"sensitive"`
		Confirm   string  `json:"confirm"`
		Expected  *uint64 `json:"expectedVersion"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Sensitive == nil || in.Expected == nil || in.Confirm != k.String() {
		fail(w, 400, "请确认完整配置键和当前版本")
		return
	}
	err := a.store.update(func(tx *writeTx) error {
		if _, err := activeSpace(tx, k.Namespace); err != nil {
			return err
		}
		var version uint64
		if head := a.store.get(k); head != nil {
			version = head.Version
		}
		if version != *in.Expected {
			return conflict
		}
		action := "保护敏感配置"
		stmt := `INSERT INTO vela.sensitive_keys(namespace,group_name,data_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`
		if !*in.Sensitive {
			stmt = `DELETE FROM vela.sensitive_keys WHERE namespace=$1 AND group_name=$2 AND data_id=$3`
			action = "解除敏感保护"
		}
		tag, err := tx.Exec(tx.ctx, stmt, k.Namespace, k.Group, k.DataID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return conflict
		}
		return logEvent(tx, k.Namespace, action, principal(r).Name, k.String())
	}, a.guard(r))
	if err != nil {
		report(w, err)
		return
	}
	w.WriteHeader(204)
}

// Only an explicit one-shot POST can return cleartext to a human. Recheck the
// password outside the writer lock, then revalidate this session inside the
// transaction and commit the audit event before releasing the response.
func (a *api) reveal(w http.ResponseWriter, r *http.Request) {
	k, ok := key(w, r)
	if !ok {
		return
	}
	var in struct {
		CurrentPassword string `json:"currentPassword"`
		Version         uint64 `json:"version"`
		Gray            uint64 `json:"grayRevision"`
		Proposal        string `json:"proposalId"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !decode(w, r, &in) {
		return
	}
	choices := 0
	for _, present := range []bool{in.Version != 0, in.Gray != 0, in.Proposal != ""} {
		if present {
			choices++
		}
	}
	if choices != 1 || in.CurrentPassword == "" || len(in.CurrentPassword) > 512 {
		fail(w, 400, "请选择一份内容并输入当前密码")
		return
	}
	if !acquireHash(w) {
		return
	}
	defer releaseHash()
	ctx := r.Context()
	actor := principal(r).Name
	var encoded string
	var version int64
	err := a.store.pool.QueryRow(ctx, `SELECT password_hash,version FROM vela.users WHERE name=$1 AND NOT disabled AND (locked_until IS NULL OR locked_until<=clock_timestamp())`, actor).Scan(&encoded, &version)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		report(w, offline)
		return
	}
	if !passwordMatches(encoded, in.CurrentPassword) {
		if e := a.store.failedLogin(withLoginOrigin(r, "敏感查看确认"), actor, version); e != nil {
			report(w, offline)
			return
		}
		fail(w, 403, "当前密码不正确或账号暂不可用")
		return
	}
	var body string
	err = a.store.update(func(tx *writeTx) error {
		if _, e := activeSpace(tx, k.Namespace); e != nil {
			return e
		}
		hidden, e := isSensitive(tx.ctx, tx, k)
		if e != nil {
			return e
		}
		if !hidden {
			return conflict
		}
		var detail string
		switch {
		case in.Version > 0:
			snap, e := a.store.load(tx.ctx, tx, k, in.Version)
			if e != nil {
				return e
			}
			if snap.Deleted {
				return missing
			}
			body, detail = snap.Content, "版本 "+strconv.FormatUint(in.Version, 10)
		case in.Gray > 0:
			g := a.store.grayFor(k)
			if g == nil || g.Revision != in.Gray {
				return conflict
			}
			body, detail = g.Candidate.Content, "灰度 "+strconv.FormatUint(in.Gray, 10)
		default:
			var p Proposal
			if e := a.store.readProposal(tx.QueryRow(tx.ctx, `SELECT id,namespace,status,payload FROM vela.proposals WHERE id=$1`, in.Proposal), &p); e != nil {
				return e
			}
			if p.Key != k || p.Request.Content == nil {
				return missing
			}
			body, detail = *p.Request.Content, "申请 "+p.ID
		}
		return logEvent(tx, k.Namespace, "查看敏感配置", actor, k.String()+" / "+detail)
	}, a.guard(r))
	if err != nil {
		report(w, err)
		return
	}
	respond(w, 200, map[string]string{"content": body})
}

// A human SDK login cannot bypass the interactive reveal path. App grants keep
// the original cached data path and do not pay for a per-request policy query.
func (s *Store) allowSDKRead(v identity, k Key) error {
	if v.Role == "app" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hidden, err := isSensitive(ctx, s.pool, k)
	if err != nil {
		return offline
	}
	if hidden {
		return forbidden
	}
	return nil
}
