package main

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gitlayzer/vela/client"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Only the cache and subscription hub are used inside a synctest bubble.
func watchStore() *Store {
	return &Store{current: make(map[Key]*Snapshot), gray: make(map[Key]*Gray)}
}

func TestMultiWatchLifecycle(t *testing.T) {
	s := storeFor(t)
	first, other := testKey, testKey
	other.Group = "peer"
	base := put(t, s, first, 0, "base")
	ts := serverFor(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	c := client.Client{BaseURL: ts.URL, Token: testReader, Instance: "canary"}
	type update struct {
		k Key
		v client.Value
	}
	updates := make(chan update, 8)
	done := make(chan error, 1)
	go func() {
		done <- c.WatchMany(ctx, []Key{first, other}, func(k Key, v client.Value) error {
			select {
			case updates <- update{k, v}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	expect := func(k Key, version uint64, deleted bool, body string) string {
		t.Helper()
		select {
		case u := <-updates:
			if u.k != k || u.v.Version != version || u.v.Deleted != deleted || string(u.v.Content) != body {
				t.Fatalf("unexpected update: %+v", u)
			}
			return u.v.ETag
		case err := <-done:
			t.Fatalf("watch exited early: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return ""
	}
	tag := expect(first, 1, false, "base")
	expect(other, 0, true, "")
	if s.hub.count(first) != 1 || s.hub.count(other) != 1 {
		t.Fatal("not subscribed to both keys")
	}
	var rev uint64
	candidate := "candidate"
	in := grayInput{Change: Change{Expected: &base.Version, Format: "text", Content: &candidate}, GrayRevision: &rev, Instances: []string{c.Instance}}
	if _, err := s.rollout(first, "gray", "test", in); err != nil {
		t.Fatal(err)
	}
	if expect(first, 1, false, candidate) == tag {
		t.Fatal("gray candidate reused the stable ETag")
	}
	stable := c
	stable.Instance = "control"
	if v, changed, err := stable.Get(ctx, first, ""); err != nil || !changed || string(v.Content) != "base" {
		t.Fatal(v, changed, err)
	}
	rev = s.grayFor(first).Revision
	if _, err := s.rollout(first, "cancel", "test", in); err != nil {
		t.Fatal(err)
	}
	if expect(first, 1, false, "base") != tag {
		t.Fatal("stable ETag not restored")
	}
	published := put(t, s, other, 0, "neighbor")
	expect(other, 1, false, "neighbor")
	if _, err := s.change(other, "delete", "test", Change{Expected: &published.Version}); err != nil {
		t.Fatal(err)
	}
	expect(other, 2, true, "")
	put(t, s, other, 2, "restored")
	expect(other, 3, false, "restored")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	ts.Close() // wait for the request handler to finish its deferred leaves
	if s.hub.count(first) != 0 || s.hub.count(other) != 0 {
		t.Fatal("stream leaked subscriptions after cancellation")
	}
}

// The fake clock can advance while the test sleeps. Read only immutable
// flush snapshots until the handler returns, never a live ResponseRecorder.
type capturedStream struct {
	*httptest.ResponseRecorder
	frames chan string
}

func (w *capturedStream) Flush() { w.ResponseRecorder.Flush(); w.frames <- w.Body.String() }

func TestMultiWatchAdmissionAndHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := watchStore()
		// A non-nil pool enables the freshness check. No connection is opened.
		s.pool = new(pgxpool.Pool)
		s.healthyAt.Store(time.Now().UnixNano())
		a := &api{store: s, opts: options{maxStreams: 1}}
		query := url.Values{}
		for i := range client.MaxWatchKeys {
			query.Add("key", fmt.Sprintf("ns/group/id-%d", i))
		}
		path := "/v1/watch?" + query.Encode()
		for _, bad := range []string{"", "key=", "key=a/b/c&key=a/b/c", "key=ns/g/../x", "key=a/b/c&key=%zz", "key=a/b/c&extra=1", query.Encode() + "&key=a/b/c"} {
			r := httptest.NewRequest("GET", "/v1/watch?"+bad, nil)
			w := httptest.NewRecorder()
			a.watchMany(w, r)
			if w.Code != 400 || len(s.hub.byKey) != 0 || a.active.Load() != 0 {
				t.Fatalf("bad subscription not rejected: %d", w.Code)
			}
		}
		w := &capturedStream{httptest.NewRecorder(), make(chan string, 3)}
		r := httptest.NewRequestWithContext(t.Context(), "GET", path, nil)
		done := make(chan struct{})
		go func() { defer close(done); a.watchMany(w, r) }()
		synctest.Wait()
		if len(w.frames) != 1 || strings.Count(<-w.frames, "data: ") != client.MaxWatchKeys {
			t.Fatal("missing initial SSE frames")
		}
		if len(s.hub.byKey) != client.MaxWatchKeys || a.active.Load() != 1 {
			t.Fatal("wrong stream or topic count")
		}
		busy := httptest.NewRecorder()
		a.watchMany(busy, httptest.NewRequest("GET", path, nil))
		if busy.Code != 429 || busy.Header().Get("Retry-After") == "" || a.active.Load() != 1 || s.hub.count(Key{Namespace: "ns", Group: "group", DataID: "id-0"}) != 1 {
			t.Fatal("stream limit did not reject cleanly")
		}
		// Refresh just before the first heartbeat, then let the health check expire.
		time.Sleep(14 * time.Second)
		s.healthyAt.Store(time.Now().UnixNano())
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if len(w.frames) != 1 || !strings.HasSuffix(<-w.frames, ": ping\n\n") {
			t.Fatal("no heartbeat")
		}
		time.Sleep(15 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("handler still active")
		}
		if w.Code != 200 || !w.Flushed || w.Header().Get("Content-Type") != "text/event-stream" {
			t.Fatal("invalid SSE headers")
		}
		if len(s.hub.byKey) != 0 || a.active.Load() != 0 || strings.Count(w.Body.String(), ": ping") != 1 {
			t.Fatal("unhealthy stream did not close at heartbeat")
		}
	})
}

// Pause after the first flush. A slow reader must not block writes to a key
// or create a queue of intermediate versions. Fail the next flush like a
// disconnected socket, without relying on OS-specific TCP buffer sizes.
type pausedStream struct {
	*httptest.ResponseRecorder
	resume chan struct{}
	writes int
}

func (p *pausedStream) FlushError() error {
	p.writes++
	if p.writes == 1 {
		<-p.resume
		return nil
	}
	return errors.New("connection lost")
}

func TestMultiWatchCoalescesDuringBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := watchStore()
		a := &api{store: s, opts: options{maxStreams: 1}}
		w := &pausedStream{ResponseRecorder: httptest.NewRecorder(), resume: make(chan struct{})}
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/v1/watch?key="+testKey.String()+"&key=public/other/key", nil)
		go a.watchMany(w, r)
		synctest.Wait()
		if w.writes != 1 {
			t.Fatal("expected one batched flush")
		}
		for i := uint64(1); i <= 50; i++ {
			s.visibility.Lock()
			s.current[testKey] = &Snapshot{Meta: Meta{Key: testKey, Version: i}, Content: "secret"}
			s.visibility.Unlock()
			s.hub.signal(testKey)
		}
		close(w.resume)
		synctest.Wait()
		body := w.Body.String()
		if w.writes != 2 || strings.Contains(body, "secret") || strings.Count(body, "data:") != 3 || !strings.Contains(body, `"version":50`) {
			t.Fatalf("failed to coalesce: %s", body)
		}
		if len(s.hub.byKey) != 0 || a.active.Load() != 0 {
			t.Fatal("socket error leaked subscriptions")
		}
	})
}
