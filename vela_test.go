package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gitlayzer/vela/client"
	"github.com/jackc/pgx/v5/pgxpool"
)

var testKey = Key{Namespace: "public", Group: "svc", DataID: "app.yaml"}

var testAdmin = func() string {
	var b [32]byte
	rand.Read(b[:])
	return sessionPrefix + base64.RawURLEncoding.EncodeToString(b[:])
}()
var fixtureHash = sync.OnceValue(func() string { return passwordHash(rand.Text()) })

const testReader = "reader-token-for-unit-tests-only"

func storeFor(t testing.TB) *Store {
	t.Helper()
	return testStore(t, bytes.Repeat([]byte{42}, 32))
}

func openExistingFor(t testing.TB, pool *pgxpool.Pool, key []byte) *Store {
	t.Helper()
	s, err := openPostgres(t.Context(), pool, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func restartFor(t testing.TB, s *Store) *Store {
	t.Helper()
	pool, key := s.pool, bytes.Clone(s.dataKey)
	s.Close()
	return openExistingFor(t, pool, key)
}

func handlerFor(s *Store) http.Handler {
	// Service-level tests seed an ordinary session row. Production has no
	// environment or option that can introduce a privileged bearer.
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO vela.users(name,role,spaces,password_hash,must_change) VALUES ('admin','admin',ARRAY['*'],$1,false) ON CONFLICT DO NOTHING`, fixtureHash()); err != nil {
		panic(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO vela.sessions(hash,name,version,expires_at) VALUES ($1,'admin',1,clock_timestamp()+interval '1 hour') ON CONFLICT DO NOTHING`, digest(testAdmin)); err != nil {
		panic(err)
	}
	return handler(s, options{reader: testReader, maxStreams: 2048})
}
func serverFor(t testing.TB, s *Store) *httptest.Server {
	ts := httptest.NewServer(handlerFor(s))
	t.Cleanup(ts.Close)
	return ts
}
func put(t testing.TB, s *Store, k Key, ver uint64, content string) *Snapshot {
	t.Helper()
	v, err := s.change(k, "publish", "test", Change{Expected: &ver, Format: "text", Content: &content})
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func TestRestartAndHistory(t *testing.T) {
	s := storeFor(t)
	k := testKey
	k2 := k
	k2.DataID += "-suffix"
	k3 := k
	k3.Namespace = "other"
	if err := s.addSpace(Space{"other", "另一个空间"}); err != nil {
		t.Fatal(err)
	}
	put(t, s, k, 0, "one")
	put(t, s, k2, 0, "neighbor")
	put(t, s, k3, 0, "tenant")
	two := put(t, s, k, 1, "two")
	deleted, err := s.change(k, "delete", "test", Change{Expected: &two.Version})
	if err != nil || !deleted.Deleted {
		t.Fatal(err)
	}
	s = restartFor(t, s)
	if !s.get(k).Deleted || s.get(k).Version != 3 || s.get(k3).Content != "tenant" || len(s.list("public", false)) != 1 {
		t.Fatal("bad recovery")
	}
	var zero uint64
	if _, err = s.change(k, "publish", "test", Change{Expected: &zero, Content: &two.Content, Format: "text"}); !errors.Is(err, conflict) {
		t.Fatal("deleted key lost CAS marker")
	}
	restored, err := s.change(k, "rollback", "test", Change{Expected: &deleted.Version, Target: 1})
	if err != nil || restored.Version != 4 || restored.Content != "one" || restored.From != 1 {
		t.Fatal(restored, err)
	}
	hist, err := s.history(&k, "", 0)
	if err != nil || len(hist) != 4 || hist[0].Version != 4 || hist[3].Version != 1 {
		t.Fatal(hist, err)
	}
	hist, err = s.history(&k, "", 3)
	if err != nil || len(hist) != 2 || hist[0].Version != 2 {
		t.Fatal(hist, err)
	}
	events, err := s.history(nil, "public", restored.Seq)
	if err != nil || len(events) != 4 || events[0].Action != "delete" {
		t.Fatal(events, err)
	}
	v, err := s.revision(k, 2)
	if err != nil || v.Content != "two" {
		t.Fatal(v, err)
	}
}
func TestConcurrentPublish(t *testing.T) {
	s := storeFor(t)
	k := testKey
	put(t, s, k, 0, "first")
	var wins, conflicts atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 128 {
		wg.Go(func() {
			<-start
			e := uint64(1)
			text := fmt.Sprint(i)
			_, err := s.change(k, "publish", "test", Change{Expected: &e, Content: &text, Format: "text"})
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, conflict):
				conflicts.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != 127 || s.get(k).Version != 2 {
		t.Fatal(wins.Load(), conflicts.Load())
	}
}
func TestReadDuringPublish(t *testing.T) {
	s := storeFor(t)
	k := testKey
	put(t, s, k, 0, "1")
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			last := uint64(0)
			for {
				select {
				case <-stop:
					return
				default:
				}
				v := s.get(k)
				if v.Version < last || v.Content != fmt.Sprint(v.Version) || v.Hash != digest(v.Content) {
					t.Errorf("torn snapshot %v", v)
					return
				}
				last = v.Version
			}
		})
	}
	for i := uint64(1); i <= 20; i++ {
		put(t, s, k, i, fmt.Sprint(i+1))
	}
	close(stop)
	wg.Wait()
}
func TestHTTP(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	path := "/v1/configs/" + testKey.String()
	call := func(method, route, body, token string, code int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, route, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s: got %d, want %d: %s", method, route, w.Code, code, w.Body.String())
		}
		return w
	}
	call("GET", "/", "", "", 200)
	call("GET", "/v1/status", "", "", 401)
	call("GET", "/v1/status", "", testReader, 403)
	var status map[string]any
	mustOK(t, json.Unmarshal(call("GET", "/v1/status", "", testAdmin, 200).Body.Bytes(), &status))
	if !strings.HasPrefix(version, "v") || status["version"] != version || status["ready"] != true {
		t.Fatalf("unexpected status: %v", status)
	}
	for _, field := range []string{"demo", "raft", "cluster", "leader", "isLeader"} {
		if _, ok := status[field]; ok {
			t.Errorf("obsolete status field %q", field)
		}
	}
	call("GET", "/v1/spaces", "", "", 401)
	call("GET", "/v1/spaces", "", testReader, 403)
	call("GET", path, "", testReader, 404)
	call("GET", path+"/history", "", testReader, 403)
	good := `{"format":"yaml","expectedVersion":0,"content":"port: 80"}`
	call("PUT", path, good, testReader, 403)
	call("PUT", path, good, testAdmin, 200)
	call("PUT", path, good, testAdmin, 409)
	if v := call("GET", path, "", testReader, 200); v.Body.String() != "port: 80" || v.Header().Get("ETag") == "" {
		t.Fatal(v)
	}
	for _, body := range []string{`{}`, `{"content":"x","format":"text"}`, `{"expectedVersion":1,"format":"json","content":"{"}`, `{"expectedVersion":1,"format":"yaml","content":"x: ["}`, `{"expectedVersion":1,"format":"yaml","content":"a\n---\nb"}`, good + "{}"} {
		call("PUT", path, body, testAdmin, 400)
	}
	call("DELETE", path, `{"expectedVersion":1}`, testAdmin, 200)
	call("GET", path, "", testReader, 404)
	call("POST", path+"/rollback", `{"expectedVersion":2,"targetVersion":1}`, testAdmin, 200)
	call("POST", "/v1/spaces", `{"id":"test","name":"测试"}`, testAdmin, 201)
	if !strings.Contains(call("GET", "/v1/metrics", "", testAdmin, 200).Body.String(), "vela_commits_total 3") {
		t.Fatal("wrong counter")
	}
	var hist []Meta
	if err := json.Unmarshal(call("GET", path+"/history", "", testAdmin, 200).Body.Bytes(), &hist); err != nil || len(hist) != 3 {
		t.Fatal(hist, err)
	}
	if validate("text", strings.Repeat("a", client.MaxContent+1)) == nil {
		t.Fatal("oversize accepted")
	}
}
func TestWatchLifecycle(t *testing.T) {
	s := storeFor(t)
	ts := serverFor(t, s)
	k := testKey
	c := client.Client{BaseURL: ts.URL, Token: testReader}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	changes := make(chan client.Value, 8)
	done := make(chan error, 1)
	go func() { done <- c.Watch(ctx, k, func(v client.Value) error { changes <- v; return nil }) }()
	expect := func(version uint64, del bool, body string) client.Value {
		t.Helper()
		select {
		case v := <-changes:
			if v.Version != version || v.Deleted != del || string(v.Content) != body {
				t.Fatal(v)
			}
			return v
		case err := <-done:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return client.Value{}
	}
	expect(0, true, "")
	first := put(t, s, k, 0, "one")
	v := expect(1, false, "one")
	if _, changed, err := c.Get(ctx, k, v.ETag); err != nil || changed {
		t.Fatal(changed, err)
	}
	if _, err := s.change(k, "delete", "test", Change{Expected: &first.Version}); err != nil {
		t.Fatal(err)
	}
	expect(2, true, "")
	put(t, s, k, 2, "back")
	expect(3, false, "back")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestReconnect(t *testing.T) {
	s := storeFor(t)
	k := testKey
	put(t, s, k, 0, "initial")
	var calls atomic.Int32
	h := handlerFor(s)
	// Simulate an upstream cleanly closing the first stream after one frame.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/watch") && calls.Add(1) == 1 {
			io.WriteString(w, "data: {}\n\n")
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c := client.Client{BaseURL: ts.URL, Token: testReader}
	stop := errors.New("done")
	err := c.Watch(ctx, k, func(v client.Value) error {
		switch v.Version {
		case 1:
			put(t, s, k, 1, "changed offline")
			return nil
		case 2:
			return stop
		}
		return errors.New("wrong version")
	})
	if !errors.Is(err, stop) || calls.Load() < 2 {
		t.Fatal(err, calls.Load())
	}
}
func TestStreamLimitAndIsolation(t *testing.T) {
	s := storeFor(t)
	ts := httptest.NewServer(handler(s, options{reader: testReader, maxStreams: 1}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	watch := func() *http.Response {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, "GET", ts.URL+"/v1/configs/"+testKey.String()+"/watch", nil)
		mustOK(t, err)
		r.Header.Set("Authorization", "Bearer "+testReader)
		res, err := ts.Client().Do(r)
		mustOK(t, err)
		return res
	}
	a := watch()
	defer a.Body.Close()
	b := watch()
	defer b.Body.Close()
	if a.StatusCode != 200 || b.StatusCode != 429 {
		t.Fatal(a.Status, b.Status)
	}
	wake := s.hub.next(testKey)
	other := testKey
	other.Group = "other"
	put(t, s, other, 0, "unrelated")
	select {
	case <-wake:
		t.Fatal("cross-key notification")
	default:
	}
}
