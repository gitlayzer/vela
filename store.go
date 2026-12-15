package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"context"
	"github.com/gitlayzer/vela/client"
	"github.com/jackc/pgx/v5"
	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v3"
)

type Key = client.Key
type Meta struct {
	Key
	Sensitive bool      `json:"sensitive,omitempty"`
	Version   uint64    `json:"version"`
	Seq       uint64    `json:"seq"`
	Format    string    `json:"format"`
	Note      string    `json:"note"`
	Author    string    `json:"author"`
	Action    string    `json:"action"`
	From      uint64    `json:"from,omitempty"`
	Updated   time.Time `json:"updated"`
	Size      int       `json:"size"`
	Hash      string    `json:"hash"`
	Deleted   bool      `json:"deleted"`
}
type Snapshot struct {
	Meta
	Content    string      `json:"content"`
	wireDigest *wireDigest // shared only by copies of an immutable, published head
}

func (s *Snapshot) tag() string {
	if s == nil {
		return `"missing"`
	}
	return `"` + strconv.FormatUint(s.Version, 10) + "-" + s.Hash + `"`
}

type Change struct {
	Expected *uint64 `json:"expectedVersion"`
	Format   string  `json:"format"`
	Content  *string `json:"content"`
	Note     string  `json:"note"`
	Target   uint64  `json:"targetVersion"`
}

var (
	bodies         = []byte("bodies")
	conflict       = errors.New("版本冲突，请刷新后核对最新内容")
	missing        = errors.New("未找到对应配置、空间或版本")
	approvalNeeded = errors.New("此命名空间要求双人审批，请提交变更申请")
	grayActive     = errors.New("存在灰度配置，请先切换全量或撤销灰度")
	forbidden      = errors.New("无权执行此操作")
)

type invalid string

func (e invalid) Error() string { return string(e) }
func (s *Store) get(k Key) *Snapshot {
	s.visibility.RLock()
	defer s.visibility.RUnlock()
	return s.current[k]
}
func (s *Store) list(ns string, deleted bool) []Meta {
	return filterConfigs(s.candidates(ns, deleted, ""), "", false, nil)
}

// Sample immutable heads before consulting the primary for the policy. Never
// put a protected body or note through the case-folding/search path.
func (s *Store) candidates(ns string, deleted bool, group string) []*Snapshot {
	s.visibility.RLock()
	defer s.visibility.RUnlock()
	var rows []*Snapshot
	for k, v := range s.current {
		if k.Namespace == ns && v.Deleted == deleted && (group == "" || group == k.Group) {
			rows = append(rows, v)
		}
	}
	return rows
}
func filterConfigs(candidates []*Snapshot, q string, content bool, policies map[Key]bool) []Meta {
	rows := []Meta{}
	q = strings.ToLower(strings.TrimSpace(q))
	for _, v := range candidates {
		m := v.Meta
		if policies[v.Key] {
			m.mask()
		}
		if q == "" || strings.Contains(strings.ToLower(m.Group+" "+m.DataID+" "+m.Note), q) || content && !m.Sensitive && strings.Contains(strings.ToLower(v.Content), q) {
			rows = append(rows, m)
		}
	}
	slices.SortFunc(rows, func(a, b Meta) int { return cmp.Compare(b.Seq, a.Seq) })
	return rows
}
func num(v uint64) []byte          { return binary.BigEndian.AppendUint64(nil, v) }
func ref(k Key, v uint64) []byte   { return append([]byte(k.String()+"/"), num(v)...) }
func digest(content string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(content))) }
func (s *Store) decodeRevision(meta, body []byte) (*Snapshot, error) {
	var m Meta
	if err := json.Unmarshal(meta, &m); err != nil {
		return nil, err
	}
	raw, e := s.decode(bodies, ref(m.Key, m.Version), body)
	if e != nil {
		return nil, e
	}
	if !m.Key.Valid() || m.Version == 0 || m.Seq == 0 || m.Size != len(raw) || digest(string(raw)) != m.Hash {
		return nil, errors.New("corrupt configuration revision")
	}
	return &Snapshot{Meta: m, Content: string(raw)}, nil
}

type rowReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (s *Store) load(ctx context.Context, db rowReader, k Key, v uint64) (*Snapshot, error) {
	if v > math.MaxInt64 {
		return nil, missing
	}
	var meta, body []byte
	err := db.QueryRow(ctx, `SELECT meta,body FROM vela.revisions WHERE namespace=$1 AND group_name=$2 AND data_id=$3 AND version=$4`, k.Namespace, k.Group, k.DataID, v).Scan(&meta, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missing
	}
	if err != nil {
		return nil, err
	}
	snap, e := s.decodeRevision(meta, body)
	if e == nil && (snap.Key != k || snap.Version != v) {
		return nil, wrongDB
	}
	return snap, e
}
func (s *Store) revision(k Key, v uint64) (*Snapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.load(ctx, s.pool, k, v)
}
func (s *Store) history(k *Key, ns string, before uint64) ([]Meta, error) {
	return s.filteredHistory(k, ns, before, "", "")
}
func (s *Store) filteredHistory(k *Key, ns string, before uint64, q, group string) ([]Meta, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if before == 0 || before > math.MaxInt64 {
		before = math.MaxInt64
	}
	sql := `SELECT meta FROM vela.revisions WHERE namespace=$1 AND seq<$2 AND ($3='' OR group_name=$3)`
	args := []any{ns, before, group}
	order := "seq"
	if k != nil {
		if group != "" && k.Group != group {
			return []Meta{}, nil
		}
		sql = `SELECT meta FROM vela.revisions WHERE namespace=$1 AND version<$2 AND group_name=$3 AND data_id=$4`
		args = []any{k.Namespace, before, k.Group, k.DataID}
		order = "version"
	}
	if q != "" {
		args = append(args, q)
		sql += fmt.Sprintf(` AND strpos(lower(concat_ws(' ',group_name,data_id,CASE WHEN NOT EXISTS (SELECT FROM vela.sensitive_keys sk WHERE sk.namespace=revisions.namespace AND sk.group_name=revisions.group_name AND sk.data_id=revisions.data_id) THEN meta->>'note' END,meta->>'author')),lower($%d))>0`, len(args))
	}
	rows, e := s.pool.Query(ctx, sql+" ORDER BY "+order+" DESC LIMIT 100", args...)
	if e != nil {
		return nil, e
	}
	return pgx.CollectRows(rows, pgx.RowTo[Meta])
}
func validate(format, body string) error {
	if len(body) > client.MaxContent {
		return invalid("单条配置不能超过 1 MiB")
	}
	if !utf8.ValidString(body) {
		return invalid("仅支持 UTF-8")
	}
	switch format {
	case "json":
		if !json.Valid([]byte(body)) {
			return invalid("JSON 语法错误，请检查引号和逗号")
		}
	case "yaml":
		dec := yaml.NewDecoder(strings.NewReader(body))
		var doc any
		if err := dec.Decode(&doc); err != nil {
			return invalid("YAML 语法错误、键名重复或内容为空")
		}
		if err := dec.Decode(&doc); err != io.EOF {
			return invalid("仅支持单文档 YAML，请检查语法")
		}
	case "toml":
		var data map[string]any
		if err := toml.Unmarshal([]byte(body), &data); err != nil {
			return invalid("TOML 语法错误，请检查键名和赋值")
		}
	case "properties", "text":
	default:
		return invalid("不支持的配置类型")
	}
	return nil
}
func (s *Store) persist(tx *writeTx, v *Snapshot) error {
	tx.audit++
	v.Seq = tx.audit
	v.Size = len(v.Content)
	v.Hash = digest(v.Content)
	tx.batch.Queue(`INSERT INTO vela.revisions(namespace,group_name,data_id,version,seq,meta,body) VALUES($1,$2,$3,$4,$5,$6,$7)`, v.Namespace, v.Group, v.DataID, v.Version, v.Seq, v.Meta, s.encode(bodies, ref(v.Key, v.Version), []byte(v.Content)))
	tx.batch.Queue(`INSERT INTO vela.heads(namespace,group_name,data_id,version) VALUES($1,$2,$3,$4) ON CONFLICT(namespace,group_name,data_id) DO UPDATE SET version=EXCLUDED.version WHERE vela.heads.version=EXCLUDED.version-1`, v.Namespace, v.Group, v.DataID, v.Version).Exec(checkOne)
	copy := *v
	tx.heads[v.Key] = &copy
	return nil
}
func (s *Store) change(k Key, action, author string, c Change, guards ...writeGuard) (*Snapshot, error) {
	if err := checkChange(k, action, c); err != nil {
		return nil, err
	}
	var out *Snapshot
	err := s.update(func(tx *writeTx) error {
		var err error
		out, err = s.commitChange(tx, k, action, author, c, false)
		return err
	}, guards...)
	if err != nil {
		return nil, err
	}
	return out, nil
}
func checkChange(k Key, action string, c Change) error {
	if !k.Valid() || c.Expected == nil {
		return invalid("请提供合法配置标识与 expectedVersion")
	}
	if strings.IndexByte(c.Note, 0) >= 0 || utf8.RuneCountInString(c.Note) > 200 {
		return invalid("发布说明不能超过 200 字")
	}
	switch action {
	case "publish":
		if c.Content == nil || c.Target != 0 {
			return invalid("请提供配置正文，发布操作不能携带目标版本")
		}
		return validate(c.Format, *c.Content)
	case "rollback":
		if c.Target == 0 || c.Target >= *c.Expected {
			return invalid("请选择早于当前版本的历史配置")
		}
	case "delete":
		if c.Target != 0 {
			return invalid("删除无需目标版本")
		}
	default:
		return invalid("不支持的操作")
	}
	if c.Content != nil || c.Format != "" {
		return invalid("请勿提供多余的内容或格式字段")
	}
	return nil
}
func (s *Store) buildChange(tx *writeTx, k Key, action, author string, c Change) (*Snapshot, error) {
	if err := checkChange(k, action, c); err != nil {
		return nil, err
	}
	old := s.get(k)
	if old == nil && *c.Expected != 0 || old != nil && old.Version != *c.Expected {
		return nil, conflict
	}
	v := &Snapshot{Meta: Meta{Key: k, Version: *c.Expected + 1, Action: action, Note: c.Note, Author: author, Updated: time.Now().UTC()}}
	switch action {
	case "publish":
		v.Content = *c.Content
		v.Format = c.Format
	case "delete":
		if old == nil || old.Deleted {
			return nil, missing
		}
		v.Deleted = true
		v.Format = old.Format
	case "rollback":
		if old == nil {
			return nil, missing
		}
		target, err := s.load(tx.ctx, tx, k, c.Target)
		if err != nil {
			return nil, err
		}
		if target.Deleted {
			return nil, invalid("不能回滚到删除记录")
		}
		v.Content = target.Content
		v.Format = target.Format
		v.From = c.Target
		if old.Deleted {
			v.Action = "restore"
		}
	}
	return v, nil
}
func (s *Store) commitChange(tx *writeTx, k Key, action, author string, c Change, approved bool) (*Snapshot, error) {
	n, err := activeSpace(tx, k.Namespace)
	if err != nil {
		return nil, err
	}
	if n.RequireApproval && !approved {
		return nil, approvalNeeded
	}
	if s.grayFor(k) != nil {
		return nil, grayActive
	}
	v, err := s.buildChange(tx, k, action, author, c)
	if err != nil {
		return nil, err
	}
	if err = s.persist(tx, v); err != nil {
		return nil, err
	}
	return v, saveSpace(tx, n)
}

// A generation is shared by every listener of a key. No per-subscriber body queue.
type topic struct {
	wake  chan struct{}
	count int
	sinks map[*changeSet]struct{}
}
type hub struct {
	mu    sync.Mutex
	byKey map[Key]*topic
}

func (h *hub) join(k Key) func() { return h.observe(k, nil) }
func (h *hub) observe(k Key, sink *changeSet) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.byKey == nil {
		h.byKey = make(map[Key]*topic)
	}
	t := h.byKey[k]
	if t == nil {
		t = &topic{wake: make(chan struct{})}
		h.byKey[k] = t
	}
	if sink != nil {
		if t.sinks == nil {
			t.sinks = make(map[*changeSet]struct{})
		}
		t.sinks[sink] = struct{}{}
	}
	t.count++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if sink != nil {
			delete(t.sinks, sink)
			sink.forget(k)
		}
		t.count--
		if t.count == 0 {
			delete(h.byKey, k)
		}
	}
}
func (h *hub) next(k Key) <-chan struct{} { h.mu.Lock(); defer h.mu.Unlock(); return h.byKey[k].wake }
func (h *hub) signal(k Key) {
	h.mu.Lock()
	t := h.byKey[k]
	if t == nil {
		h.mu.Unlock()
		return
	}
	for sink := range t.sinks {
		sink.signal(k)
	}
	old := t.wake
	t.wake = make(chan struct{})
	h.mu.Unlock()
	close(old)
}
func (h *hub) count(k Key) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.byKey[k]; t != nil {
		return t.count
	}
	return 0
}
