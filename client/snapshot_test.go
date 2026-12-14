package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func testCache(t *testing.T) *SnapshotCache {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	return &SnapshotCache{Dir: filepath.Join(t.TempDir(), "cache"), Key: key, Scope: "service-user", MaxAge: time.Hour}
}

func TestWatchSnapshotFallbackAndRecovery(t *testing.T) {
	var mode atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vela-Instance") != "node-1" {
			t.Error("instance missing")
		}
		switch mode.Load() {
		case 1:
			w.WriteHeader(503)
			return
		case 2:
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/v1/configs/" + firstKey.String() + "/watch":
			io.WriteString(w, "data: {}\n\n")
		case "/v1/watch":
			io.WriteString(w, hint(firstKey))
		case "/v1/configs/" + firstKey.String():
			switch mode.Load() {
			case 0:
				reply(w, `"original"`, 1, 200, "original secret")
			case 3:
				reply(w, `"rejected"`, 1, 200, "bad config")
			case 4:
				if r.Header.Get("If-None-Match") != `"original"` {
					t.Error("missing cached etag during resync")
				}
				reply(w, `"deleted"`, 2, 404, "")
			}
		default:
			w.WriteHeader(400)
		}
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c := Client{BaseURL: ts.URL, Token: "private-token", Instance: "node-1", Snapshots: testCache(t)}
	if _, _, err := c.Get(ctx, firstKey, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.Snapshots.Dir); !os.IsNotExist(err) {
		t.Fatal("Get must not persist unvalidated values")
	}
	initial, done := context.WithCancel(ctx)
	defer done()
	err := c.Watch(initial, firstKey, func(v Value) error {
		if !v.CachedAt.IsZero() || string(v.Content) != "original secret" {
			t.Fatalf("unexpected live value: %+v", v)
		}
		clear(v.Content) // The client must not persist the modified buffer.
		done()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	mode.Store(3)
	rejected := errors.New("invalid")
	if err := c.Watch(ctx, firstKey, func(Value) error { return rejected }); err != rejected {
		t.Fatal(err)
	}
	mode.Store(2)
	if err := c.Watch(ctx, firstKey, func(Value) error { t.Fatal("fallback on forbidden"); return nil }); err != StatusError(403) {
		t.Fatal(err)
	}
	mode.Store(1)
	if _, changed, err := c.Get(ctx, firstKey, ""); changed || err != StatusError(503) {
		t.Fatal("Get must stay remote-only", err)
	}
	// A new watch starts offline, recovers with the cached ETag and accepts
	// a tombstone. A further restart must not resurrect the old content.
	reconnect, stop := context.WithCancel(ctx)
	defer stop()
	var calls int
	err = c.WatchMany(reconnect, []Key{firstKey}, func(k Key, v Value) error {
		calls++
		switch calls {
		case 1:
			if k != firstKey || v.CachedAt.IsZero() || string(v.Content) != "original secret" {
				t.Fatalf("unexpected fallback: %+v", v)
			}
			mode.Store(4)
		case 2:
			if !v.CachedAt.IsZero() || !v.Deleted || v.Version != 2 {
				t.Fatalf("expected live deletion: %+v", v)
			}
			stop()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || calls != 2 {
		t.Fatal(calls, err)
	}
	mode.Store(1)
	err = c.Watch(ctx, firstKey, func(v Value) error {
		if !v.Deleted || v.CachedAt.IsZero() || v.Version != 2 || len(v.Content) > 0 {
			t.Fatalf("stale resurrection: %+v", v)
		}
		return rejected
	})
	if err != rejected {
		t.Fatal(err)
	}
}

func TestSnapshotIsolationAndBounds(t *testing.T) {
	c := Client{BaseURL: "https://example.invalid", Token: "token-one", Instance: "node-1", Snapshots: testCache(t)}
	cache, err := newSnapshotStore(c)
	if err != nil {
		t.Fatal(err)
	}
	v := Value{ETag: `"1"`, Content: []byte("sensitive config text"), Version: 1, CachedAt: time.Now()}
	if err := cache.save(firstKey, v); err != nil {
		t.Fatal(err)
	}
	if got, ok := cache.load(firstKey); !ok || !bytes.Equal(got.Content, v.Content) {
		t.Fatalf("round trip failed: %+v", got)
	}
	entries, err := os.ReadDir(cache.dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("expected exactly one file, no stray temporary files", entries, err)
	}
	path, _ := cache.location(firstKey)
	stat, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && stat.Mode().Perm() != 0600 {
		t.Fatal(stat, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, v.Content) || bytes.Contains(data, []byte(c.Token)) {
		t.Fatal("expected encrypted content", err)
	}
	for _, change := range []func(*Client){
		func(c *Client) { c.Token = "token-two" },
		func(c *Client) { c.Token = "" },
		func(c *Client) { c.Instance = "node-2" },
		func(c *Client) { c.BaseURL += "/proxy" },
		func(c *Client) { c.Snapshots.Scope = "service-two" },
		func(c *Client) { c.Snapshots.Key = make([]byte, 32) },
	} {
		other, cfg := c, *c.Snapshots
		other.Snapshots = &cfg
		change(&other)
		s, err := newSnapshotStore(other)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := s.load(firstKey); ok {
			t.Fatal("shared snapshot between identities")
		}
	}
	otherPath, _ := cache.location(secondKey)
	if err := os.WriteFile(otherPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.load(secondKey); ok {
		t.Fatal("snapshot can be copied to another key")
	}
	data[len(data)-1] ^= 1
	for _, invalid := range [][]byte{nil, data, make([]byte, maxSnapshotSize+1)} {
		if err := os.WriteFile(path, invalid, 0600); err != nil {
			t.Fatal(err)
		}
		if _, ok := cache.load(firstKey); ok {
			t.Fatal("invalid snapshot accepted")
		}
	}
	for _, offset := range []time.Duration{-2 * time.Hour, time.Hour} {
		v.CachedAt = time.Now().Add(offset)
		if err := cache.save(firstKey, v); err != nil {
			t.Fatal(err)
		}
		if _, ok := cache.load(firstKey); ok {
			t.Fatal("expired or future snapshot accepted")
		}
	}
	for _, change := range []func(*SnapshotCache){
		func(s *SnapshotCache) { s.Dir = "" }, func(s *SnapshotCache) { s.MaxAge = 0 },
		func(s *SnapshotCache) { s.Key = nil }, func(s *SnapshotCache) { s.Scope = " " },
	} {
		other, cfg := c, *c.Snapshots
		other.Snapshots = &cfg
		change(other.Snapshots)
		if _, err := newSnapshotStore(other); err == nil {
			t.Fatal("accepted incomplete settings")
		}
	}
}
