package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gitlayzer/vela/client"
)

// Opt-in only. Always starts a private loopback test server with a disposable DB.
// Fixed-work, closed-loop HTTP/1.1 clients. Includes token checks and response bodies.
func TestLoad(t *testing.T) {
	if os.Getenv("VELA_LOAD") != "1" {
		t.Skip("set VELA_LOAD=1 for the loopback load test")
	}
	t.Logf("%s %s/%s CPUs=%d GOMAXPROCS=%d", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.GOMAXPROCS(0))
	const fans = 1000
	var s *Store
	reader, writer := testReader, testAdmin
	if os.Getenv("VELA_LOAD_SECURE") == "1" {
		key := make([]byte, 32)
		rand.Read(key)
		s = testStore(t, key)
		var err error
		_, reader, err = s.mintToken(Principal{"test-client", "app", []string{"public"}}, nil)
		mustOK(t, err)
		writer = testAccount(t, handlerFor(s), "test-writer", "publisher", []string{"public"}).Token
		t.Log("encrypted PostgreSQL storage, scoped app token + approver session")
	} else {
		s = storeFor(t)
		t.Log("encrypted PostgreSQL storage, environment reader + admin session")
	}
	ts := serverFor(t, s)
	k := testKey
	addr := ts.URL + "/v1/configs/" + k.String()
	tr := &http.Transport{MaxIdleConns: 2048, MaxIdleConnsPerHost: 2048, IdleConnTimeout: time.Minute}
	defer tr.CloseIdleConnections()
	h := &http.Client{Transport: tr, Timeout: 15 * time.Second}
	body := strings.Repeat("v", 1024)
	v := put(t, s, k, 0, body)
	run := func(title string, workers, per int, fn func(int, int) bool) {
		t.Helper()
		if os.Getenv("VELA_FAN_ONLY") == "1" {
			return
		}
		if os.Getenv("VELA_MIX_ONLY") == "1" && !strings.HasPrefix(title, "mixed") {
			return
		}
		lat := make([]time.Duration, workers*per)
		var failures atomic.Int64
		gate := make(chan struct{})
		var wg sync.WaitGroup
		for i := range workers {
			wg.Go(func() {
				<-gate
				for j := range per {
					start := sampleTime()
					ok := fn(i, j)
					lat[i*per+j] = sampleTime() - start
					if !ok {
						failures.Add(1)
					}
				}
			})
		}
		start := time.Now()
		close(gate)
		wg.Wait()
		elapsed := time.Since(start)
		t.Logf("%s C=%d N=%d elapsed=%.3fs success/s=%.0f errors=%d %s", title, workers, len(lat), elapsed.Seconds(), float64(len(lat)-int(failures.Load()))/elapsed.Seconds(), failures.Load(), stats(lat))
		if failures.Load() != 0 {
			t.FailNow()
		}
	}
	read := func(tag string) func(int, int) bool {
		return func(_, _ int) bool {
			r, _ := http.NewRequest("GET", addr, nil)
			r.Header.Set("Authorization", "Bearer "+reader)
			if tag != "" {
				r.Header.Set("If-None-Match", tag)
			}
			resp, err := h.Do(r)
			if err != nil {
				return false
			}
			n, err := io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if tag != "" {
				return err == nil && n == 0 && resp.StatusCode == 304
			}
			return err == nil && n == 1024 && resp.StatusCode == 200 && resp.Header.Get("ETag") == v.tag()
		}
	}
	run("warmup", 64, 50, read(""))
	run("GET-1KiB", 64, 20000, read(""))
	run("GET-1KiB", 256, 5000, read(""))
	run("ETag-304", 64, 20000, read(v.tag()))
	var rejected, conflicts, other atomic.Int64
	publish := func(url string, expected int, value string) bool {
		payload := fmt.Sprintf(`{"format":"text","expectedVersion":%d,"content":%q}`, expected, value)
		r, _ := http.NewRequest("PUT", url, strings.NewReader(payload))
		r.Header.Set("Authorization", "Bearer "+writer)
		r.Header.Set("Content-Type", "application/json")
		res, err := h.Do(r)
		if err != nil {
			return false
		}
		switch res.StatusCode {
		case 429:
			rejected.Add(1)
		case 409:
			conflicts.Add(1)
		case 200:
		default:
			other.Add(1)
		}
		_, err = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return err == nil && res.StatusCode == 200
	}
	run("PUT-1KiB-sync", 8, 500, func(i, j int) bool { return publish(fmt.Sprintf("%s-%d", addr, i), j, body) })
	defer func() {
		t.Logf("PUT errors by status: 429=%d 409=%d other=%d", rejected.Load(), conflicts.Load(), other.Load())
	}()
	get := read("")
	// Keep each writer's CAS baseline at its last successful version. Count
	// every failed request; do not turn a rejection into cascading conflicts.
	var versions [64]int
	run("mixed-999GET-1PUT", 64, 10000, func(i, j int) bool {
		if (j+i*13)%1000 == 999 {
			if !publish(fmt.Sprintf("%s-mixed-%d", addr, i), versions[i], body) {
				return false
			}
			versions[i]++
			return true
		}
		return get(i, j)
	})
	for i, version := range versions {
		if os.Getenv("VELA_FAN_ONLY") == "1" {
			break
		}
		mixed := k
		mixed.DataID += fmt.Sprintf("-mixed-%d", i)
		last := s.get(mixed)
		if version != 10 || last == nil || last.Version != 10 || last.Content != body {
			t.Fatalf("mixed write state mismatch for worker %d", i)
		}
	}
	if os.Getenv("VELA_MIX_ONLY") == "1" {
		return
	}
	ctx, cancel := context.WithCancel(t.Context())
	var listeners sync.WaitGroup
	defer func() { cancel(); listeners.Wait() }()
	obs := &watchCounter{RoundTripper: tr}
	sdk := client.Client{BaseURL: ts.URL, Token: reader, HTTP: &http.Client{Transport: obs}}
	totals := func() {
		t.Logf("SSE: active=%d subscriptions=%d reads=%d transport_errors=%d unexpected_status=%d", s.hub.count(k), obs.streams.Load(), obs.gets.Load(), obs.errors.Load(), obs.status.Load())
	}
	type event struct {
		id      int
		version uint64
		at      time.Duration
		valid   bool
	}
	seen := make(chan event, fans*2)
	errs := make(chan error, fans)
	for id := range fans {
		listeners.Go(func() {
			err := sdk.Watch(ctx, k, func(val client.Value) error {
				valid := !val.Deleted && len(val.Content) == 1024 && val.Content[0] == 'v'+byte(val.Version-1)
				select {
				case seen <- event{id, val.Version, sampleTime(), valid}:
				case <-ctx.Done():
				}
				return nil
			})
			if ctx.Err() == nil {
				errs <- err
			}
		})
	}
	await := func(version uint64, start time.Duration) []time.Duration {
		t.Helper()
		timeout := time.NewTimer(30 * time.Second)
		defer timeout.Stop()
		unique := make(map[int]bool)
		lat := make([]time.Duration, 0, fans)
		for len(unique) < fans {
			select {
			case e := <-seen:
				if unique[e.id] || e.version != version || !e.valid {
					t.Fatalf("duplicate or invalid update: %+v", e)
				}
				unique[e.id] = true
				lat = append(lat, e.at-start)
			case err := <-errs:
				t.Fatal(err)
			case <-timeout.C:
				t.Fatalf("only %d/%d clients saw v%d", len(unique), fans, version)
			}
		}
		return lat
	}
	await(1, sampleTime())
	totals()
	t.Logf("SSE+SDK connected=%d; measuring from before HTTP PUT until each callback after GET", fans)
	for version := 2; version <= 4; version++ {
		value := strings.Repeat(string(rune('v'+version-1)), 1024)
		start := sampleTime()
		if !publish(addr, version-1, value) {
			t.Fatal("fanout publish failed")
		}
		lat := await(uint64(version), start)
		totals()
		t.Logf("fanout v%d delivered=%d/%d %s", version, len(lat), fans, stats(lat))
	}
	if obs.errors.Load() != 0 || obs.status.Load() != 0 || obs.streams.Load() != fans || s.hub.count(k) != fans {
		t.Fatal("delivery required retries or subscriptions were lost")
	}
}
func stats(d []time.Duration) string {
	slices.Sort(d)
	q := func(p int) float64 { return float64(d[(len(d)*p+99)/100-1]) / float64(time.Millisecond) }
	return fmt.Sprintf("p50=%.3fms p95=%.3fms p99=%.3fms max=%.3fms", q(50), q(95), q(99), q(100))
}

type watchCounter struct {
	http.RoundTripper
	streams, gets, errors, status atomic.Int64
}

func (w *watchCounter) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Accept") == "text/event-stream" {
		w.streams.Add(1)
	} else {
		w.gets.Add(1)
	}
	res, e := w.RoundTripper.RoundTrip(r)
	if e != nil {
		if w.errors.Add(1) < 4 {
			fmt.Println("transport", e)
		}
	} else if res.StatusCode != 200 && res.StatusCode != 304 {
		if w.status.Add(1) < 4 {
			fmt.Println("status", res.StatusCode)
		}
	}
	return res, e
}
