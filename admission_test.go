package main

import (
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type countedBody struct {
	io.Reader
	entered *sync.WaitGroup
	once    sync.Once
}

func (b *countedBody) Read(p []byte) (int, error) { b.once.Do(b.entered.Done); return b.Reader.Read(p) }

// Hold the writer briefly, as during a slow disk sync. The 32 admitted
// handlers are already reading their bodies before the second burst arrives.
func TestHTTPWriteBurst(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	s.writer.Lock()
	var started, reading sync.WaitGroup
	reading.Add(32)
	started.Add(64)
	codes := make(chan int, 64)
	for i := range 64 {
		if i == 32 {
			reading.Wait()
		}
		go func() {
			var body io.Reader = strings.NewReader(`{"expectedVersion":0,"content":"a","format":"text"}`)
			if i < 32 {
				body = &countedBody{Reader: body, entered: &reading}
			}
			r := httptest.NewRequest("PUT", fmt.Sprintf("/v1/configs/public/burst/k%d", i), body)
			r.Header.Set("Authorization", "Bearer "+testAdmin)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			started.Done()
			h.ServeHTTP(w, r)
			codes <- w.Code
		}()
	}
	started.Wait()
	time.Sleep(75 * time.Millisecond)
	s.writer.Unlock()
	counts := map[int]int{}
	for range 64 {
		counts[<-codes]++
	}
	if counts[200] != 64 || len(s.list("public", false)) != 64 {
		t.Fatalf("burst admission: %v", counts)
	}
	mustOK(t, s.verify())
}

func TestBoundedWriteAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &api{writes: make(chan struct{}, 1), waiting: make(chan struct{}, 1)}
		a.writes <- struct{}{}
		r := httptest.NewRequest("PUT", "/v1/configs/public/g/k", nil)
		timeout := httptest.NewRecorder()
		done := make(chan bool, 1)
		go func() { done <- a.admitWrite(timeout, r) }()
		synctest.Wait()
		full := httptest.NewRecorder()
		if len(a.waiting) != 1 || a.admitWrite(full, r) || full.Code != 429 || full.Header().Get("Retry-After") == "" {
			t.Fatal("write admission unbounded")
		}
		time.Sleep(501 * time.Millisecond)
		if <-done || timeout.Code != 429 || len(a.waiting) != 0 || a.rejected.Load() != 2 {
			t.Fatal("timeout did not release slot")
		}
		ctx, cancel := context.WithCancel(r.Context())
		cancel()
		if a.admitWrite(httptest.NewRecorder(), r.WithContext(ctx)) || len(a.waiting) != 0 {
			t.Fatal("cancelled waiter leaked")
		}
		<-a.writes
		if !a.admitWrite(httptest.NewRecorder(), r) {
			t.Fatal("did not recover")
		}
	})
}
