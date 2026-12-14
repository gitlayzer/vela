package main

import (
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gitlayzer/vela/client"
	"github.com/jackc/pgx/v5"
)

var duplicated = errors.New("此空间 ID 已存在或在回收站中，请换用其他 ID 或恢复原空间")

type Space struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type SpaceInfo struct {
	Space
	Version         uint64     `json:"version"`
	RequireApproval bool       `json:"requireApproval"`
	Archived        bool       `json:"archived"`
	ArchivedAt      *time.Time `json:"archivedAt,omitempty"`
	Affected        int        `json:"affected,omitempty"`
}
type summary struct {
	SpaceInfo
	Count   int `json:"count"`
	Deleted int `json:"deleted"`
	Gray    int `json:"gray"`
}
type spaceEdit struct {
	Name     string  `json:"name"`
	Expected *uint64 `json:"expectedVersion"`
	Approval *bool   `json:"requireApproval"`
	Confirm  string  `json:"confirmId"`
	Include  bool    `json:"includeConfigs"`
}
type Event struct {
	ID        uint64    `json:"id"`
	Namespace string    `json:"namespace"`
	Action    string    `json:"action"`
	Actor     string    `json:"actor"`
	Detail    string    `json:"detail"`
	Updated   time.Time `json:"updated"`
}

func checkOne(tag pgconn.CommandTag) error {
	if tag.RowsAffected() != 1 {
		return conflict
	}
	return nil
}
func logEvent(tx *writeTx, ns, action, author, detail string) error {
	tx.event++
	tx.batch.Queue(`INSERT INTO vela.events(id,detail) VALUES($1,$2)`, tx.event, Event{tx.event, ns, action, author, detail, time.Now().UTC()})
	return nil
}
func (s *Store) spaceInfo(id string) (SpaceInfo, error) {
	s.visibility.RLock()
	defer s.visibility.RUnlock()
	n, ok := s.namespaces[id]
	if !ok {
		return n, missing
	}
	return n, nil
}
func spaceInfo(tx *writeTx, id string) (SpaceInfo, error) {
	if n, ok := tx.spaces[id]; ok {
		return n, nil
	}
	return tx.store.spaceInfo(id)
}
func activeSpace(tx *writeTx, id string) (SpaceInfo, error) {
	n, e := spaceInfo(tx, id)
	if n.Archived {
		return n, missing
	}
	return n, e
}
func saveSpace(tx *writeTx, n SpaceInfo) error {
	n.Version++
	tx.spaces[n.ID] = n
	tx.batch.Queue(`INSERT INTO vela.namespaces(id,name,version,require_approval,archived_at,affected) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name,version=EXCLUDED.version,require_approval=EXCLUDED.require_approval,archived_at=EXCLUDED.archived_at,affected=EXCLUDED.affected WHERE vela.namespaces.version=EXCLUDED.version-1`, n.ID, n.Name, n.Version, n.RequireApproval, n.ArchivedAt, n.Affected).Exec(checkOne)
	return nil
}
func validSpace(n Space) bool {
	return client.ValidName(n.ID) && !strings.ContainsRune(n.Name, 0) && strings.TrimSpace(n.Name) != "" && utf8.RuneCountInString(n.Name) <= 40
}
func (s *Store) addSpace(n Space) error { return s.createSpace(n, "admin") }
func (s *Store) createSpace(n Space, who string, guards ...writeGuard) error {
	n.Name = strings.TrimSpace(n.Name)
	if !validSpace(n) {
		return invalid("空间 ID 不合法或名称为空、超过 40 字")
	}
	return s.update(func(tx *writeTx) error {
		if _, ok := s.namespaces[n.ID]; ok {
			return duplicated
		}
		if e := saveSpace(tx, SpaceInfo{Space: n}); e != nil {
			return e
		}
		return logEvent(tx, n.ID, "创建空间", who, n.Name)
	}, guards...)
}
func (s *Store) catalog(p Principal) ([]summary, []summary, error) {
	active, trash := []summary{}, []summary{}
	counts := map[string][3]int{}
	s.visibility.RLock()
	for k, v := range s.current {
		c := counts[k.Namespace]
		if v.Deleted {
			c[1]++
		} else {
			c[0]++
		}
		if s.gray[k] != nil {
			c[2]++
		}
		counts[k.Namespace] = c
	}
	for id, n := range s.namespaces {
		if !p.Allows(id) {
			continue
		}
		c := counts[id]
		if n.Archived {
			if p.Role == "admin" {
				trash = append(trash, summary{SpaceInfo: n})
			}
		} else {
			active = append(active, summary{n, c[0], c[1], c[2]})
		}
	}
	s.visibility.RUnlock()
	byID := func(a, b summary) int { return strings.Compare(a.ID, b.ID) }
	slices.SortFunc(active, byID)
	slices.SortFunc(trash, byID)
	return active, trash, nil
}
func (s *Store) editSpace(id, op, who string, in spaceEdit, guards ...writeGuard) (SpaceInfo, error) {
	var result SpaceInfo
	if !client.ValidName(id) || in.Expected == nil {
		return result, invalid("需要合法的空间 ID 和 expectedVersion")
	}
	e := s.update(func(tx *writeTx) error {
		n, err := spaceInfo(tx, id)
		if err != nil {
			return err
		}
		if n.Version != *in.Expected {
			return conflict
		}
		if (op == "restore") != n.Archived {
			return missing
		}

		now := time.Now().UTC()
		action, detail := "编辑空间", n.Name
		switch op {
		case "edit":
			if in.Name == "" && in.Approval == nil {
				return invalid("没有提供更改")
			}
			if in.Name != "" {
				n.Name = strings.TrimSpace(in.Name)
				if !validSpace(n.Space) {
					return invalid("请输入 1 到 40 字的空间名称")
				}
			}
			if in.Approval != nil {
				n.RequireApproval = *in.Approval
			}
			if n.RequireApproval && s.hasGray(id) {
				return grayActive
			}
			detail += " → " + n.Name + "，双人审批：" + strconv.FormatBool(n.RequireApproval)
		case "delete", "restore":
			if in.Confirm != id {
				return invalid("请输入完全匹配的空间 ID 进行确认")
			}
			if op == "delete" {
				if id == "public" {
					return invalid("默认 public 空间不可删除")
				}
				if n.RequireApproval {
					return invalid("该空间已启用双人审批，请先解除保护")
				}
				if s.hasGray(id) {
					return grayActive
				}
				pending, e := s.pending(tx, id)
				if e != nil {
					return e
				}
				if pending {
					return invalid("请先处理待审批的变更")
				}
				n.Archived = true
				n.ArchivedAt = &now
				action = "删除空间"
			} else {
				n.Archived = false
				n.ArchivedAt = nil
				action = "恢复空间"
			}
			rows := s.list(id, op == "restore")
			affected := 0
			for _, m := range rows {
				v := &Snapshot{Meta: Meta{Key: m.Key, Version: m.Version + 1, Action: "archive", Format: m.Format, Deleted: true, Note: action + " " + id, Author: who, Updated: now}}
				if op == "restore" {
					// Never resurrect a key that had been deleted before space removal.
					if m.Action != "archive" {
						continue
					}
					src, e := s.load(tx.ctx, tx, m.Key, m.Version-1)
					if e != nil {
						return e
					}
					if src.Deleted {
						return errors.New("invalid archive predecessor")
					}
					v.Deleted = false
					v.Content = src.Content
					v.From = src.Version
					v.Action = "restore"
				} else if !in.Include {
					return invalid("空间仍有配置，需明确确认连同配置一起删除")
				}
				if e := s.persist(tx, v); e != nil {
					return e
				}
				affected++
			}
			n.Affected = affected
			detail += "，影响 " + strconv.Itoa(affected) + " 条配置"
		default:
			return invalid("未知空间操作")
		}
		if err = saveSpace(tx, n); err != nil {
			return err
		}
		n.Version++
		result = n
		return logEvent(tx, id, action, who, detail)
	}, guards...)
	return result, e
}
func (a *api) spaces(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if r.Method == "POST" {
		var n Space
		if !decode(w, r, &n) {
			return
		}
		n.Name = strings.TrimSpace(n.Name)
		if err := a.store.createSpace(n, p.Name, a.guard(r)); err != nil {
			report(w, err)
			return
		}
		respond(w, 201, SpaceInfo{Space: n, Version: 1})
		return
	}
	rows, trash, err := a.store.catalog(p)
	if err != nil {
		report(w, err)
		return
	}
	respond(w, 200, map[string]any{"spaces": rows, "archived": trash, "principal": p, "encrypted": true, "storage": "postgresql"})
}
func (a *api) manageSpace(w http.ResponseWriter, r *http.Request) {
	var req spaceEdit
	if !decode(w, r, &req) {
		return
	}
	n, e := a.store.editSpace(r.PathValue("id"), map[string]string{"PATCH": "edit", "DELETE": "delete", "POST": "restore"}[r.Method], principal(r).Name, req, a.guard(r))
	if e != nil {
		report(w, e)
		return
	}
	respond(w, 200, n)
}
func (a *api) spaceLog(w http.ResponseWriter, r *http.Request) {
	rows := []Event{}
	before, _ := strconv.ParseUint(r.URL.Query().Get("before"), 10, 64)
	if before == 0 || before > 1<<63-1 {
		before = 1<<63 - 1
	}
	result, err := a.store.pool.Query(r.Context(), `SELECT detail FROM vela.events WHERE id<$1 ORDER BY id DESC LIMIT 100`, before)
	if err == nil {
		rows, err = pgx.CollectRows(result, pgx.RowTo[Event])
	}
	if err != nil {
		report(w, err)
		return
	}
	respond(w, 200, rows)
}
