package main

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"encoding/json"
	"errors"
	"github.com/gitlayzer/vela/client"
	"github.com/jackc/pgx/v5"
)

var grayBucket = []byte("gray")
var proposals = []byte("proposals")

type Gray struct {
	Candidate Snapshot `json:"candidate"`
	Revision  uint64   `json:"revision"`
	Percent   int      `json:"percent"`
	Instances []string `json:"instances"`
}
type grayInput struct {
	Change
	GrayRevision *uint64  `json:"expectedGray"`
	Percent      int      `json:"percent"`
	Instances    []string `json:"instances"`
}

func (s *Store) hasGray(ns string) bool {
	s.visibility.RLock()
	defer s.visibility.RUnlock()
	for k := range s.gray {
		if k.Namespace == ns {
			return true
		}
	}
	return false
}
func (s *Store) effective(k Key, instance string) *Snapshot {
	v, _ := s.effectiveAt(k, instance)
	return v
}

// Return the cursor from the very same publication as the body.
func (s *Store) effectiveAt(k Key, instance string) (*Snapshot, int64) {
	s.visibility.RLock()
	g, normal, gen := s.gray[k], s.current[k], s.generation
	s.visibility.RUnlock()
	if g != nil && client.ValidName(instance) {
		hash := sha256.Sum256([]byte(k.String() + "/" + instance))
		if slices.Contains(g.Instances, instance) || int(binary.BigEndian.Uint32(hash[:4])%100) < g.Percent {
			return &g.Candidate, gen
		}
	}
	return normal, gen
}
func (s *Store) grayFor(k Key) *Gray {
	s.visibility.RLock()
	defer s.visibility.RUnlock()
	return s.gray[k]
}
func (s *Store) rollout(k Key, action, author string, in grayInput, guards ...writeGuard) (any, error) {
	if in.Expected == nil || in.GrayRevision == nil || !k.Valid() {
		return nil, invalid("必须指定基准版本与灰度版本")
	}
	var result any
	err := s.update(func(tx *writeTx) error {
		n, e := activeSpace(tx, k.Namespace)
		if e != nil {
			return e
		}
		if n.RequireApproval {
			return approvalNeeded
		}
		base := s.get(k)
		if base == nil || base.Deleted {
			return missing
		}
		if base.Version != *in.Expected {
			return conflict
		}
		old := s.grayFor(k)
		if old == nil && *in.GrayRevision != 0 || old != nil && old.Revision != *in.GrayRevision {
			return conflict
		}
		id := []byte(k.String())
		label := "发布灰度"
		switch action {
		case "gray":
			if e := checkChange(k, "publish", in.Change); e != nil {
				return e
			}
			if in.Percent < 0 || in.Percent > 100 || len(in.Instances) > 128 || in.Percent == 0 && len(in.Instances) == 0 {
				return invalid("请指定 1–100% 的流量或最多 128 个实例 ID")
			}
			for _, v := range in.Instances {
				if !client.ValidName(v) {
					return invalid("实例 ID 不合法")
				}
			}
			body := *in.Content
			g := &Gray{Candidate: Snapshot{Meta: Meta{Key: k, Format: in.Format, Author: author, Note: in.Note, Action: "gray", Version: base.Version, Hash: digest(body), Updated: time.Now().UTC(), Size: len(body)}, Content: body}, Revision: n.Version + 1, Percent: in.Percent, Instances: in.Instances}
			raw, err := json.Marshal(g)
			if err != nil {
				return err
			}
			tx.gray[k] = g
			tx.batch.Queue(`INSERT INTO vela.gray(namespace,group_name,data_id,payload) VALUES($1,$2,$3,$4) ON CONFLICT(namespace,group_name,data_id) DO UPDATE SET payload=EXCLUDED.payload`, k.Namespace, k.Group, k.DataID, s.encode(grayBucket, id, raw))
			result = g
		case "cancel", "promote":
			if old == nil {
				return missing
			}
			tx.gray[k] = nil
			tx.batch.Queue(`DELETE FROM vela.gray WHERE namespace=$1 AND group_name=$2 AND data_id=$3`, k.Namespace, k.Group, k.DataID).Exec(checkOne)
			label = "撤销灰度"
			result = base.Meta
			if action == "promote" {
				v := old.Candidate
				v.Author = author
				v.Action = "promote"
				v.Updated = time.Now().UTC()
				v.Version++
				if e = s.persist(tx, &v); e != nil {
					return e
				}
				result = v.Meta
				label = "灰度转全量"
			}
		default:
			return invalid("未知灰度操作")
		}
		if e = saveSpace(tx, n); e != nil {
			return e
		}
		return logEvent(tx, k.Namespace, label, author, k.String())
	}, guards...)
	return result, err
}
func (a *api) grayConfig(w http.ResponseWriter, r *http.Request) {
	k, ok := key(w, r)
	if !ok {
		return
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		g, current := a.store.grayFor(k), currentMeta(a.store.get(k))
		hidden, ok := a.protected(w, r, k)
		if !ok {
			return
		}
		if hidden {
			g = maskedGray(g)
			if current != nil {
				m := *current
				m.mask()
				current = &m
			}
		}
		respond(w, 200, map[string]any{"gray": g, "listeners": a.store.hub.count(k), "current": current})
		return
	}
	var req grayInput
	if !decode(w, r, &req) {
		return
	}
	v, e := a.store.rollout(k, map[string]string{"PUT": "gray", "POST": "promote", "DELETE": "cancel"}[r.Method], principal(r).Name, req, a.guard(r))
	if e != nil {
		report(w, e)
		return
	}
	hidden, ok := a.protected(w, r, k)
	if !ok {
		return
	}
	if hidden {
		switch m := v.(type) {
		case *Gray:
			v = maskedGray(m)
		case Meta:
			m.mask()
			v = m
		}
	}
	respond(w, 200, v)
}
func currentMeta(s *Snapshot) *Meta {
	if s == nil {
		return nil
	}
	return &s.Meta
}

type proposalInput struct {
	Change
	Assignee  string `json:"assignee,omitempty"`
	Operation string `json:"operation"`
}
type Proposal struct {
	Sensitive bool   `json:"sensitive,omitempty"`
	ID        string `json:"id"`
	Key
	Operation string     `json:"operation"`
	Submitted time.Time  `json:"submitted"`
	Author    string     `json:"author"`
	Status    string     `json:"status"`
	Assignee  string     `json:"assignee,omitempty"`
	Reviewer  string     `json:"reviewer,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	Decided   *time.Time `json:"decided,omitempty"`
	Request   Change     `json:"request"`
	Published uint64     `json:"published,omitempty"`
}

func (s *Store) submit(k Key, p Principal, in proposalInput, guards ...writeGuard) (Proposal, error) {
	var v Proposal
	if !p.CanEdit() || !p.Allows(k.Namespace) {
		return v, forbidden
	}
	if strings.TrimSpace(in.Note) == "" {
		return v, invalid("审批申请需要填写变更说明")
	}
	err := s.update(func(tx *writeTx) error {
		n, e := activeSpace(tx, k.Namespace)
		if e != nil {
			return e
		}
		if s.grayFor(k) != nil {
			return grayActive
		}
		if _, e = s.buildChange(tx, k, in.Operation, p.Name, in.Change); e != nil {
			return e
		}
		if in.Assignee != "" {
			if in.Assignee == p.Name || !accountName.MatchString(in.Assignee) {
				return invalid("不能指定自己或无效的审批人")
			}
			var eligible bool
			if e = tx.QueryRow(tx.ctx, `SELECT EXISTS(SELECT 1 FROM vela.users WHERE name=$1 AND `+eligibleSQL+`)`, in.Assignee, k.Namespace).Scan(&eligible); e != nil {
				return e
			}
			if !eligible {
				return invalid("审批人不可用，请重新选择")
			}
		}
		tx.proposal++
		seq := tx.proposal
		v = Proposal{ID: fmt.Sprintf("%016x", seq), Key: k, Operation: in.Operation, Submitted: time.Now().UTC(), Author: p.Name, Assignee: in.Assignee, Status: "pending", Request: in.Change}
		if e = s.saveProposal(tx, v); e != nil {
			return e
		}
		if e = saveSpace(tx, n); e != nil {
			return e
		}
		detail := k.String() + " / " + v.ID
		if v.Assignee != "" {
			if e = s.enqueueNotifications(tx, v); e != nil {
				return e
			}
			detail += " / 指定 " + v.Assignee
		}
		return logEvent(tx, k.Namespace, "提交审批", p.Name, detail)
	}, guards...)
	return v, err
}
func (s *Store) pending(tx *writeTx, ns string) (bool, error) {
	var yes bool
	e := tx.QueryRow(tx.ctx, `SELECT EXISTS(SELECT 1 FROM vela.proposals WHERE namespace=$1 AND status='pending')`, ns).Scan(&yes)
	return yes, e
}
func (s *Store) saveProposal(tx *writeTx, v Proposal) error {
	raw, e := json.Marshal(v)
	if e != nil {
		return e
	}
	payload := s.encode(proposals, []byte(v.ID), raw)
	if v.Status == "pending" {
		tx.batch.Queue(`INSERT INTO vela.proposals(id,namespace,status,payload,assignee,author_name) VALUES($1,$2,$3,$4,NULLIF($5,''),$6)`, v.ID, v.Namespace, v.Status, payload, v.Assignee, v.Author)
	} else {
		tx.batch.Queue(`UPDATE vela.proposals SET status=$2,payload=$3 WHERE id=$1 AND status='pending'`, v.ID, v.Status, payload).Exec(checkOne)
	}
	return nil
}
func (s *Store) readProposal(row pgx.Row, v *Proposal) error {
	var payload []byte
	var id, ns, status string
	e := row.Scan(&id, &ns, &status, &payload)
	if errors.Is(e, pgx.ErrNoRows) {
		return missing
	}
	if e != nil {
		return e
	}
	raw, e := s.decode(proposals, []byte(id), payload)
	if e != nil {
		return e
	}
	if json.Unmarshal(raw, v) != nil || v.ID != id || v.Namespace != ns || v.Status != status {
		return wrongDB
	}
	return nil
}
func (s *Store) decide(id, action, reason string, p Principal, guards ...writeGuard) (Proposal, error) {
	var v Proposal
	if utf8.RuneCountInString(reason) > 200 {
		return v, invalid("审批说明不能超过 200 字")
	}
	err := s.update(func(tx *writeTx) error {
		if e := s.readProposal(tx.QueryRow(tx.ctx, `SELECT id,namespace,status,payload FROM vela.proposals WHERE id=$1`, id), &v); e != nil {
			return e
		}
		if !p.Allows(v.Namespace) || !p.CanEdit() {
			return forbidden
		}
		if v.Status != "pending" {
			return conflict
		}
		if action == "withdraw" {
			if v.Author != p.Name {
				return forbidden
			}
		} else if !p.CanPublish() || p.Name == v.Author || (v.Assignee != "" && v.Assignee != p.Name) {
			return forbidden
		}
		n, e := activeSpace(tx, v.Namespace)
		if e != nil {
			return e
		}
		switch action {
		case "approve":
			snap, e := s.commitChange(tx, v.Key, v.Operation, v.Author, v.Request, true)
			if e != nil {
				return e
			}
			v.Published = snap.Version
			v.Status = "approved"
		case "reject", "withdraw":
			if action == "reject" && strings.TrimSpace(reason) == "" {
				return invalid("驳回时请填写原因")
			}
			v.Status = map[string]string{"reject": "rejected", "withdraw": "withdrawn"}[action]
			if e = saveSpace(tx, n); e != nil {
				return e
			}
		default:
			return invalid("未知审批操作")
		}
		now := time.Now().UTC()
		v.Decided = &now
		v.Reviewer = p.Name
		v.Reason = reason
		if e = s.saveProposal(tx, v); e != nil {
			return e
		}
		return logEvent(tx, n.ID, map[string]string{"approve": "审批通过", "withdraw": "撤回审批", "reject": "驳回审批"}[action], p.Name, v.Key.String()+" / "+id)
	}, guards...)
	return v, err
}
func (a *api) proposal(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if r.Method == "GET" || r.Method == "HEAD" {
		ns := r.URL.Query().Get("namespace")
		if !client.ValidName(ns) || !p.Allows(ns) {
			report(w, forbidden)
			return
		}
		query := r.URL.Query()
		before := query.Get("before")
		id := query.Get("id")
		status := query.Get("status")
		mine := ""
		if query.Get("mine") == "true" {
			mine = p.Name
		}
		out := []Proposal{}
		rows, e := a.store.pool.Query(r.Context(), `SELECT id,namespace,status,payload FROM vela.proposals WHERE namespace=$1 AND ($2='' OR id<$2) AND ($3='' OR id=$3) AND ($4='' OR status=$4) AND ($5='' OR assignee=$5) ORDER BY id DESC LIMIT 50`, ns, before, id, status, mine)
		if e == nil {
			out, e = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Proposal, error) {
				var v Proposal
				err := a.store.readProposal(row, &v)
				if id == "" {
					v.Request.Content = nil
				}
				return v, err
			})
		}
		if e != nil {
			report(w, e)
			return
		}
		policies, ok := a.policies(w, r, ns)
		if !ok {
			return
		}
		for i := range out {
			if policies[out[i].Key] {
				out[i].mask()
			}
		}
		respond(w, 200, out)
		return
	}
	if r.PathValue("namespace") != "" {
		k, ok := key(w, r)
		if !ok {
			return
		}
		var in proposalInput
		if !decode(w, r, &in) {
			return
		}
		v, e := a.store.submit(k, p, in, a.guard(r))
		if e != nil {
			report(w, e)
			return
		}
		hidden, ok := a.protected(w, r, v.Key)
		if !ok {
			return
		}
		if hidden {
			v.mask()
		}
		respond(w, 201, v)
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if !decode(w, r, &req) {
		return
	}
	parts := strings.Split(r.URL.Path, "/")
	v, e := a.store.decide(r.PathValue("id"), parts[len(parts)-1], req.Reason, p, a.guard(r))
	if e != nil {
		report(w, e)
		return
	}
	hidden, ok := a.protected(w, r, v.Key)
	if !ok {
		return
	}
	if hidden {
		v.mask()
	}
	respond(w, 200, v)
}

// Portable current-state export and atomic import, never silently overwrite.
type portable struct {
	Group    string  `json:"group"`
	DataID   string  `json:"dataId"`
	Format   string  `json:"format"`
	Content  string  `json:"content"`
	Expected *uint64 `json:"expectedVersion,omitempty"`
}
type bundle struct {
	Schema int        `json:"schema"`
	Items  []portable `json:"items"`
}

func (s *Store) importAll(ns, who string, in bundle, guards ...writeGuard) ([]Meta, error) {
	if in.Schema != 1 || len(in.Items) == 0 || len(in.Items) > 500 {
		return nil, invalid("请提供 schema=1 且包含 1 到 500 条配置的文件")
	}
	var out []Meta
	err := s.update(func(tx *writeTx) error {
		seen := map[Key]bool{}
		size := 0
		for i, row := range in.Items {
			k := Key{Namespace: ns, Group: row.Group, DataID: row.DataID}
			if seen[k] {
				return invalid("导入文件有重复键：" + k.String())
			}
			seen[k] = true
			size += len(row.Content)
			if size > 4<<20 {
				return invalid("单次导入正文总量不能超过 4 MiB")
			}
			if row.Expected == nil {
				row.Expected = new(uint64)
			}
			v, e := s.commitChange(tx, k, "publish", who, Change{Expected: row.Expected, Format: row.Format, Content: &row.Content, Note: "批量导入"}, false)
			if bad, ok := e.(invalid); ok {
				return invalid("第 " + strconv.Itoa(i+1) + " 条：" + string(bad))
			}
			if e != nil {
				return e
			}
			out = append(out, v.Meta)
		}
		return logEvent(tx, ns, "批量导入", who, strconv.Itoa(len(out))+" 条配置")
	}, guards...)
	if err != nil {
		return nil, err
	}
	return out, nil
}
func (a *api) transfer(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	p := principal(r)
	if !client.ValidName(ns) || !p.Allows(ns) {
		report(w, forbidden)
		return
	}
	if r.Method == "POST" {
		var in bundle
		if !decode(w, r, &in) {
			return
		}
		out, e := a.store.importAll(ns, p.Name, in, a.guard(r))
		if e != nil {
			report(w, e)
			return
		}
		policies, ok := a.policies(w, r, ns)
		if !ok {
			return
		}
		for i := range out {
			if policies[out[i].Key] {
				out[i].mask()
			}
		}
		respond(w, 200, out)
		return
	}
	rows := bundle{Schema: 1, Items: []portable{}}
	a.store.visibility.RLock()
	for k, v := range a.store.current {
		if k.Namespace == ns && !v.Deleted {
			rows.Items = append(rows.Items, portable{Group: k.Group, DataID: k.DataID, Format: v.Format, Content: v.Content})
		}
	}
	a.store.visibility.RUnlock()
	policies, ok := a.policies(w, r, ns)
	if !ok {
		return
	}
	rows.Items = slices.DeleteFunc(rows.Items, func(v portable) bool { return policies[Key{Namespace: ns, Group: v.Group, DataID: v.DataID}] })
	slices.SortFunc(rows.Items, func(x, y portable) int { return strings.Compare(x.Group+"/"+x.DataID, y.Group+"/"+y.DataID) })
	w.Header().Set("Content-Disposition", `attachment; filename="vela-`+ns+`.json"`)
	respond(w, 200, rows)
}
