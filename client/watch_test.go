package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var (
	firstKey  = Key{Namespace: "a", Group: "svc", DataID: "main"}
	secondKey = Key{Namespace: "b", Group: "svc", DataID: "main"}
)

func hint(k Key) string { return fmt.Sprintf("data: {\"key\":%q}\n\n", k.String()) }

func reply(w http.ResponseWriter, tag string, version int, status int, body string) {
	w.Header().Set("ETag", tag)
	w.Header().Set("X-Vela-Version", fmt.Sprint(version))
	w.WriteHeader(status)
	if body != "" {
		io.WriteString(w, body)
	}
}

func TestWatchManyReconnectAndResync(t *testing.T) {
	var streams, aReads, bReads atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer service" || r.Header.Get("X-Vela-Instance") != "node-5" {
			t.Error("missing credentials or instance")
		}
		checkTag := func(want string) {
			if got := r.Header.Get("If-None-Match"); got != want {
				t.Errorf("%s: If-None-Match = %q, want %q", r.URL.Path, got, want)
			}
		}
		switch r.URL.Path {
		case "/v1/watch":
			if !slices.Equal(r.URL.Query()["key"], []string{firstKey.String(), secondKey.String()}) || r.Header.Get("Accept") != "text/event-stream" {
				t.Error("bad subscription")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			switch streams.Add(1) {
			case 1:
				w.WriteHeader(http.StatusTooManyRequests)
			case 2:
				// The last frame was interrupted before the delete arrived.
				io.WriteString(w, hint(firstKey)+hint(secondKey)+`data: {"key":"a/`)
			case 3:
				io.WriteString(w, hint(Key{"foreign", "svc", "main"})+hint(firstKey)+hint(secondKey)+": ping\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			default:
				t.Error("extra stream")
				w.WriteHeader(403)
			}
		case "/v1/configs/" + firstKey.String():
			switch aReads.Add(1) {
			case 1:
				checkTag("")
				reply(w, `"a1"`, 1, 200, "original")
			case 2:
				checkTag(`"a1"`)
				reply(w, `"a2"`, 2, 404, "")
			case 3:
				checkTag(`"a2"`)
				reply(w, `"a2"`, 2, 404, "")
			}
		case "/v1/configs/" + secondKey.String():
			switch bReads.Add(1) {
			case 1:
				checkTag("")
				reply(w, `"b1"`, 1, 200, "neighbor")
			case 2:
				checkTag(`"b1"`)
				w.WriteHeader(304)
			case 3:
				checkTag(`"b1"`)
				// No event was sent for this change. Only the ping repairs it.
				reply(w, `"b2"`, 2, 200, "updated")
			}
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			w.WriteHeader(403)
		}
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c := Client{BaseURL: ts.URL, Token: "service", Instance: "node-5"}
	var got []string
	stop := StatusError(503) // callback errors are terminal even for this status
	err := c.WatchMany(ctx, []Key{firstKey, secondKey}, func(k Key, v Value) error {
		got = append(got, fmt.Sprintf("%s/%d/%t/%s", k.Namespace, v.Version, v.Deleted, v.Content))
		if string(v.Content) == "updated" {
			return stop
		}
		return nil
	})
	want := []string{"a/1/false/original", "b/1/false/neighbor", "a/2/true/", "b/2/false/updated"}
	if err != stop || !slices.Equal(got, want) || streams.Load() != 3 || aReads.Load() != 3 || bReads.Load() != 3 {
		t.Fatalf("err=%v, callbacks=%v, streams=%d, reads=%d/%d", err, got, streams.Load(), aReads.Load(), bReads.Load())
	}
}

func TestWatchManyValidationAndFailures(t *testing.T) {
	calls := atomic.Int32{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/auth/v1/watch":
			w.WriteHeader(401)
		case "/bad/v1/watch":
			io.WriteString(w, "data: {}\n\n")
		case "/long/v1/watch":
			io.WriteString(w, "data: "+strings.Repeat("x", 8192)+"\n\n")
		case "/get/v1/watch", "/body/v1/watch", "/redirect/v1/watch", "/304/v1/watch":
			io.WriteString(w, hint(firstKey))
		case "/304/v1/configs/" + firstKey.String():
			w.WriteHeader(304)
		case "/redirect/v1/configs/" + firstKey.String():
			http.Redirect(w, r, "/redirect/v1/configs/"+secondKey.String(), 302)
		case "/redirect/v1/configs/" + secondKey.String():
			t.Error("followed cross-key redirect")
			w.WriteHeader(403)
		case "/body/v1/configs/" + firstKey.String():
			reply(w, `"large"`, 1, 200, strings.Repeat("x", MaxContent+1))
		default:
			w.WriteHeader(403)
		}
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	apply := func(Key, Value) error { t.Error("unexpected value"); return nil }
	c := Client{BaseURL: ts.URL}
	for _, keys := range [][]Key{nil, {firstKey, firstKey}, {firstKey, {"a", "svc", "../x"}}, make([]Key, MaxWatchKeys+1)} {
		if err := c.WatchMany(ctx, keys, apply); err == nil {
			t.Errorf("accepted invalid input %v", keys)
		}
	}
	if c.WatchMany(ctx, []Key{firstKey}, nil) == nil || calls.Load() != 0 {
		t.Fatal("invalid subscription reached the server")
	}
	for path, want := range map[string]error{
		"auth": StatusError(401), "get": StatusError(403), "redirect": StatusError(302),
		"bad": nil, "long": nil, "body": errTooLarge, "304": nil,
	} {
		c.BaseURL = ts.URL + "/" + path
		err := c.WatchMany(ctx, []Key{firstKey}, apply)
		if err == nil || ctx.Err() != nil || want != nil && !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want permanent error %v", path, err, want)
		}
	}
}

func TestWatchManyCancelInFlight(t *testing.T) {
	started := make(chan struct{})
	closed := make(chan struct{}, 2)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/watch" {
			io.WriteString(w, hint(firstKey))
			w.(http.Flusher).Flush()
		} else {
			close(started)
		}
		<-r.Context().Done()
		closed <- struct{}{}
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c := Client{BaseURL: ts.URL}
	done := make(chan error, 1)
	go func() { done <- c.WatchMany(ctx, []Key{firstKey}, func(Key, Value) error { return nil }) }()
	select {
	case <-started:
		cancel()
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
			t.Fatal("request still open")
		}
	}
}
