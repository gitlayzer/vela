package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gitlayzer/vela/client"
)

//go:embed public
var console embed.FS

type options struct {
	behindTLSProxy bool
	nacos          *nacosGateway
	reader         string
	maxStreams     int64
}
type api struct {
	store                                       *Store
	opts                                        options
	writes, waiting                             chan struct{}
	backingUp                                   atomic.Bool
	active, reads, commits, conflicts, rejected atomic.Int64
}

func handler(s *Store, o options) http.Handler {
	a := &api{store: s, opts: o, writes: make(chan struct{}, 32), waiting: make(chan struct{}, 96)}
	mux := http.NewServeMux()
	files, _ := fs.Sub(console, "public")
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", a.ready)
	mux.HandleFunc("GET /leaderz", a.ready)
	mux.HandleFunc("GET /v1/status", a.status)
	mux.HandleFunc("GET /v1/backup", a.backup)
	mux.HandleFunc("GET /v1/export", a.transfer)
	mux.HandleFunc("POST /v1/import", a.transfer)
	a.tokenRoutes(mux)
	a.accountRoutes(mux)
	a.securityRoutes(mux)
	a.notificationRoutes(mux)
	mux.HandleFunc("GET /v1/watch", a.watchMany)
	mux.HandleFunc("GET /v1/spaces/history", a.spaceLog)
	mux.HandleFunc("PATCH /v1/spaces/{id}", a.manageSpace)
	mux.HandleFunc("DELETE /v1/spaces/{id}", a.manageSpace)
	mux.HandleFunc("POST /v1/spaces/{id}/restore", a.manageSpace)
	mux.HandleFunc("GET /v1/spaces", a.spaces)
	mux.HandleFunc("POST /v1/spaces", a.spaces)
	mux.HandleFunc("GET /v1/configs", a.list)
	mux.HandleFunc("GET /v1/audit", a.history)
	mux.HandleFunc("GET /v1/metrics", a.metrics)
	const path = "/v1/configs/{namespace}/{group}/{id}"
	mux.HandleFunc("GET "+path, a.read)
	mux.HandleFunc("POST "+path+"/sensitivity", a.sensitivity)
	mux.HandleFunc("POST "+path+"/reveal", a.reveal)
	mux.HandleFunc("GET "+path+"/gray", a.grayConfig)
	mux.HandleFunc("PUT "+path+"/gray", a.grayConfig)
	mux.HandleFunc("DELETE "+path+"/gray", a.grayConfig)
	mux.HandleFunc("POST "+path+"/promote", a.grayConfig)
	mux.HandleFunc("POST "+path+"/proposals", a.proposal)
	mux.HandleFunc("GET /v1/releases", a.proposal)
	for _, op := range []string{"approve", "reject", "withdraw"} {
		mux.HandleFunc("POST /v1/releases/{id}/"+op, a.proposal)
	}
	mux.HandleFunc("GET "+path+"/watch", a.watch)
	mux.HandleFunc("GET "+path+"/history", a.history)
	mux.HandleFunc("GET "+path+"/revisions/{version}", a.revision)
	mux.HandleFunc("PUT "+path, a.change)
	mux.HandleFunc("DELETE "+path, a.change)
	mux.HandleFunc("POST "+path+"/rollback", a.change)
	mux.HandleFunc("GET /v1/", func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "接口或方法不存在") })
	protected := http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			if len(r.Header.Values(consoleHeader)) != 0 {
				var ok bool
				r, ok = a.consoleRequest(w, r)
				if !ok {
					return
				}
			}
			if r.Method == "POST" && r.URL.Path == "/v1/login" && r.URL.RawPath == "" {
				if !s.ready() {
					report(w, offline)
					return
				}
				a.login(w, r)
				return
			}
			var ok bool
			r, ok = a.authenticate(w, r)
			if !ok {
				return
			}
			if r.URL.Path != "/v1/status" && !s.ready() {
				report(w, offline)
				return
			}
			var minimum int64
			if raw := r.Header.Get("X-Vela-Min-Generation"); raw != "" {
				var err error
				minimum, err = strconv.ParseInt(raw, 10, 64)
				if err != nil || minimum < 0 {
					fail(w, 400, "同步序号不合法")
					return
				}
			}
			// The management plane must see a just-committed write even behind a load balancer.
			path := r.URL.Path
			rawRead := strings.HasPrefix(path, "/v1/configs/") && strings.Count(path, "/") == 5
			stream := path == "/v1/watch" || strings.Count(path, "/") == 6 && strings.HasSuffix(path, "/watch")
			strong := r.Header.Get("X-Vela-Consistency") == "strong" || !rawRead && !stream && path != "/v1/status"
			if r.Method == "GET" && (strong || !s.atLeast(minimum)) {
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				err := s.refresh(ctx, minimum, strong)
				cancel()
				if err != nil || !s.atLeast(minimum) {
					report(w, offline)
					return
				}
				r, ok = a.authenticate(w, r)
				if !ok {
					return
				}
			}
			if r.Method != "GET" {
				if !a.admitWrite(w, r) {
					return
				}
				defer func() { <-a.writes }()
			}
		}
		if !strings.HasPrefix(r.URL.Path, "/v1/") {
			h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")
		}
		mux.ServeHTTP(w, r)
	}))
	return protected
}

// Queue brief bursts before decoding potentially large request bodies. Bound
// both the number waiting and wait time, and recheck grants after queuing.
func (a *api) admitWrite(w http.ResponseWriter, r *http.Request) bool {
	select {
	case a.writes <- struct{}{}:
		return true
	default:
	}
	select {
	case a.waiting <- struct{}{}:
		defer func() { <-a.waiting }()
	default:
		a.busy(w)
		return false
	}
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
		return false
	case <-timer.C:
		a.busy(w)
		return false
	case a.writes <- struct{}{}:
		if r.Context().Err() != nil {
			<-a.writes
			return false
		}
		if principal(r).Role != "" {
			rr, ok := a.authenticate(w, r)
			if !ok {
				<-a.writes
				return false
			}
			*r = *rr
		}
		return true
	}
}
func equalToken(header, secret string) bool {
	return secret != "" && strings.HasPrefix(header, "Bearer ") && subtle.ConstantTimeCompare([]byte(header[7:]), []byte(secret)) == 1
}
func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, msg string) {
	respond(w, status, map[string]string{"error": msg})
}
func report(w http.ResponseWriter, err error) {
	var bad invalid
	switch {
	case errors.Is(err, offline), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		w.Header().Set("Retry-After", "1")
		fail(w, 503, offline.Error())
	case errors.Is(err, forbidden), errors.Is(err, approvalNeeded):
		fail(w, 403, err.Error())
	case errors.Is(err, conflict), errors.Is(err, duplicated), errors.Is(err, grayActive):
		fail(w, 409, err.Error())
	case errors.Is(err, missing):
		fail(w, 404, err.Error())
	case errors.As(err, &bad):
		fail(w, 400, err.Error())
	default:
		slog.Error("storage failure", "code", dbCode(err))
		fail(w, 500, "存储异常，请检查服务日志")
	}
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		fail(w, 415, "请使用 application/json")
		return false
	}
	limit := int64(6*client.MaxContent + 4096)
	if strings.HasPrefix(r.URL.Path, "/v1/security/") || strings.HasPrefix(r.URL.Path, "/v1/users") || r.URL.Path == "/v1/password" || r.URL.Path == "/v1/login" {
		limit = 96 << 10
	}
	if r.URL.Path == "/v1/import" {
		limit = 25 << 20
	}
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if e != nil {
		fail(w, 413, "请求体过大或传输中断")
		return false
	}
	if !utf8.Valid(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		fail(w, 400, "请输入有效的 UTF-8 JSON 对象")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.Decode(new(any)) != io.EOF {
		fail(w, 400, "请求格式错误或内容过大")
		return false
	}
	return true
}
func key(w http.ResponseWriter, r *http.Request) (Key, bool) {
	k := Key{Namespace: r.PathValue("namespace"), Group: r.PathValue("group"), DataID: r.PathValue("id")}
	if !k.Valid() {
		fail(w, 400, "配置标识仅支持字母、数字、下划线、点和短横线，不能以点或短横线开头，最多 128 字符")
		return k, false
	}
	return k, true
}
func (a *api) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ns := q.Get("namespace")
	if !client.ValidName(ns) {
		fail(w, 400, "请指定命名空间")
		return
	}
	candidates := a.store.candidates(ns, q.Get("deleted") == "true", q.Get("group"))
	policies, ok := a.policies(w, r, ns)
	if !ok {
		return
	}
	rows := filterConfigs(candidates, q.Get("q"), q.Get("content") == "true", policies)
	if q.Has("limit") {
		limit, e := strconv.Atoi(q.Get("limit"))
		offset := 0
		if q.Has("offset") && e == nil {
			offset, e = strconv.Atoi(q.Get("offset"))
		}
		if e != nil || limit < 1 || limit > 500 || offset < 0 {
			fail(w, 400, "limit 应为 1–500，offset 不得为负")
			return
		}
		offset = min(offset, len(rows))
		seen := map[string]bool{}
		groups := []string{}
		grayKeys := []string{}
		a.store.visibility.RLock()
		for k, v := range a.store.current {
			if k.Namespace == ns && a.store.gray[k] != nil {
				grayKeys = append(grayKeys, k.String())
			}
			if k.Namespace == ns && v.Deleted == (q.Get("deleted") == "true") && !seen[k.Group] {
				seen[k.Group] = true
				groups = append(groups, k.Group)
			}
		}
		a.store.visibility.RUnlock()
		slices.Sort(groups)
		respond(w, 200, map[string]any{"total": len(rows), "grayKeys": grayKeys, "groups": groups, "items": rows[offset:min(len(rows), offset+limit)]})
		return
	}
	respond(w, 200, rows)
}
func (a *api) history(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ns := q.Get("namespace")
	var filter *Key
	if r.PathValue("namespace") != "" {
		k, ok := key(w, r)
		if !ok {
			return
		}
		filter = &k
		ns = k.Namespace
	}
	if !client.ValidName(ns) {
		fail(w, 400, "请指定命名空间")
		return
	}
	var before uint64
	if raw := q.Get("before"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n == 0 {
			fail(w, 400, "游标无效")
			return
		}
		before = n
	}
	rows, err := a.store.filteredHistory(filter, ns, before, q.Get("q"), q.Get("group"))
	if err != nil {
		report(w, err)
		return
	}
	policies, ok := a.policies(w, r, ns)
	if !ok {
		return
	}
	for i := range rows {
		if policies[rows[i].Key] {
			rows[i].mask()
		}
	}
	respond(w, 200, rows)
}
func (a *api) revision(w http.ResponseWriter, r *http.Request) {
	k, ok := key(w, r)
	if !ok {
		return
	}
	v, err := strconv.ParseUint(r.PathValue("version"), 10, 64)
	if err != nil {
		fail(w, 400, "版本号无效")
		return
	}
	snap, err := a.store.revision(k, v)
	if err != nil {
		report(w, err)
		return
	}
	hidden, ok := a.protected(w, r, k)
	if !ok {
		return
	}
	if hidden {
		snap.mask()
		snap.Content = ""
	}
	respond(w, 200, snap)
}
func (a *api) read(w http.ResponseWriter, r *http.Request) {
	k, ok := key(w, r)
	if !ok {
		return
	}
	a.reads.Add(1)
	s, generation := a.store.effectiveAt(k, r.Header.Get("X-Vela-Instance"))
	var v uint64
	if s != nil {
		v = s.Version
	}
	hidden, ok := a.protected(w, r, k)
	if !ok {
		return
	}
	if hidden {
		report(w, forbidden)
		return
	}
	tag := s.tag()
	h := w.Header()
	h.Set("ETag", tag)
	h.Set("Vary", "X-Vela-Instance")
	h.Set("X-Vela-Generation", strconv.FormatInt(generation, 10))
	h.Set("X-Vela-Version", strconv.FormatUint(v, 10))
	if s == nil || s.Deleted {
		w.WriteHeader(404)
		return
	}
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(304)
		return
	}
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(s.Size))
	h.Set("X-Vela-Format", s.Format)
	if s.Action == "gray" {
		h.Set("X-Vela-Gray", "true")
	}
	_, _ = io.WriteString(w, s.Content)
}
func (a *api) change(w http.ResponseWriter, r *http.Request) {
	k, ok := key(w, r)
	if !ok {
		return
	}
	var c Change
	if !decode(w, r, &c) {
		return
	}
	action := map[string]string{"PUT": "publish", "DELETE": "delete", "POST": "rollback"}[r.Method]
	author := principal(r).Name
	snap, err := a.store.change(k, action, author, c, a.guard(r))
	if err != nil {
		if errors.Is(err, conflict) {
			a.conflicts.Add(1)
		}
		report(w, err)
		return
	}
	a.commits.Add(1)
	m := snap.Meta
	hidden, ok := a.protected(w, r, k)
	if !ok {
		return
	}
	if hidden {
		m.mask()
	}
	respond(w, 200, m)
}
func (a *api) busy(w http.ResponseWriter) {
	a.rejected.Add(1)
	w.Header().Set("Retry-After", "1")
	fail(w, 429, "服务繁忙，请稍后重试")
}
func (a *api) metrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintf(w, "vela_reads_total %d\nvela_commits_total %d\nvela_conflicts_total %d\nvela_watches %d\nvela_rejected_total %d\n", a.reads.Load(), a.commits.Load(), a.conflicts.Load(), a.active.Load(), a.rejected.Load())
	if g := a.opts.nacos; g != nil {
		fmt.Fprintf(w, "vela_nacos_streams %d\nvela_nacos_subscriptions %d\nvela_nacos_stream_limit %d\nvela_nacos_commits_total %d\nvela_nacos_notifications_total %d\n", g.streams.Load(), g.subscriptions.Load(), g.limit, g.commits.Load(), g.notifications.Load())
	}
}
func (a *api) watch(w http.ResponseWriter, r *http.Request) {
	k, ok := key(w, r)
	if !ok {
		return
	}
	if r.Method != "GET" {
		w.WriteHeader(405)
		return
	}
	n := a.active.Add(1)
	defer a.active.Add(-1)
	if n > a.opts.maxStreams {
		a.busy(w)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	leave := a.store.hub.join(k)
	defer leave()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	send := func(frame string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err := io.WriteString(w, frame)
		if err != nil || rc.Flush() != nil {
			return false
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return true
	}
	var last *Snapshot
	initial := true
	for {
		// Subscribe BEFORE sampling the snapshot. A concurrent change is either
		// visible to get(), or closes wake (or both). This also covers reconnects.
		wake := a.store.hub.next(k)
		s, generation := a.store.effectiveAt(k, r.Header.Get("X-Vela-Instance"))
		if initial || s != last {
			var v uint64
			if s != nil {
				v = s.Version
			}
			if !send(fmt.Sprintf("id: %d\ndata: {\"version\":%d,\"deleted\":%t,\"generation\":%d}\n\n", v, v, s == nil || s.Deleted, generation)) {
				return
			}
			last = s
			initial = false
		}
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-ticker.C:
			if !a.store.ready() || !send(": ping\n\n") {
				return
			}
		}
	}
}

func (a *api) ready(w http.ResponseWriter, r *http.Request) {
	if !a.store.ready() {
		report(w, offline)
		return
	}
	io.WriteString(w, "ready\n")
}
func (a *api) status(w http.ResponseWriter, r *http.Request) {
	s := a.store
	stats := s.pool.Stat()
	respond(w, 200, map[string]any{"ready": s.ready(), "encrypted": true, "storage": "postgresql", "version": version, "streams": a.active.Load(), "maxStreams": a.opts.maxStreams, "connections": stats.TotalConns(), "poolMax": stats.MaxConns()})
}
func (a *api) backup(w http.ResponseWriter, r *http.Request) {
	if !a.backingUp.CompareAndSwap(false, true) {
		w.Header().Set("Retry-After", "30")
		fail(w, http.StatusTooManyRequests, "本实例已有备份任务，请稍后重试")
		return
	}
	defer a.backingUp.Store(false)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Minute))
	f, e := a.store.snapshot(ctx)
	if e != nil {
		if ctx.Err() != nil {
			e = ctx.Err()
		}
		report(w, e)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="vela-backup.vela"`)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Minute))
	_, _ = io.Copy(w, f)
}
