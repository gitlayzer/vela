package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/gitlayzer/vela/client"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestHintCannotReadEarlierReplica(t *testing.T) {
	s := storeFor(t)
	follower := openExistingFor(t, s.pool, s.dataKey)
	follower.cancel()
	follower.stopped.Wait()
	put(t, s, testKey, 0, "initial")
	leaderHandler, otherHandler := handlerFor(s), handlerFor(follower)
	// Deliberately route the event stream and its fetches to different processes'
	// state. The receiver has no polling or LISTEN and must honor the cursor.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/watch") {
			leaderHandler.ServeHTTP(w, r)
		} else {
			otherHandler.ServeHTTP(w, r)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	values := make(chan string, 4)
	go func() {
		c := client.Client{BaseURL: server.URL, Token: testReader, Instance: "canary"}
		done <- c.Watch(ctx, testKey, func(v client.Value) error { values <- string(v.Content); return nil })
	}()
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-values:
			if got != want {
				t.Fatalf("%s vs %s", got, want)
			}
		case err := <-done:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	expect("initial")
	g := grayInput{Change: Change{Expected: ptr(uint64(1)), Content: ptr("canary body"), Format: "text"}, Percent: 100, GrayRevision: ptr(uint64(0))}
	_, e := s.rollout(testKey, "gray", "admin", g)
	mustOK(t, e)
	expect("canary body")
	g.GrayRevision = &s.grayFor(testKey).Revision
	_, e = s.rollout(testKey, "cancel", "admin", g)
	mustOK(t, e)
	expect("initial")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestGrantFile(t *testing.T) {
	// Dedicated WASM backend has no shared role catalog. Never provision a role
	// in a user PostgreSQL cluster, even when connected to a disposable DB.
	if isolatedPool == nil {
		t.Skip("isolated engine only")
	}
	p := testPool(t)
	key := bytes.Repeat([]byte{55}, 32)
	ctx := t.Context()
	mustOK(t, migrate(ctx, p, key))
	sql, err := os.ReadFile("deploy/runtime-grants.sql")
	mustOK(t, err)
	_, err = p.Exec(ctx, `CREATE ROLE vela_runtime`)
	mustOK(t, err)
	_, err = p.Exec(ctx, string(sql))
	mustOK(t, err)
	_, err = p.Exec(ctx, `SET ROLE vela_runtime`)
	mustOK(t, err)
	s := openExistingFor(t, p, key)
	v := put(t, s, testKey, 0, "original")
	put(t, s, testKey, v.Version, "next")
	_, err = s.change(testKey, "rollback", "admin", Change{Expected: ptr(uint64(2)), Target: 1})
	mustOK(t, err)
	info, _, err := s.mintToken(Principal{"restricted", "app", []string{"public"}}, nil)
	mustOK(t, err)
	mustOK(t, s.revokeToken(info.ID))
	// Run the management and outbox path without table ownership.
	h := handlerFor(s)
	review := testAccount(t, h, "operator", "publisher", []string{"public"})
	_, err = s.addChannel(review.Name, review.Name, "ops", "feishu", webhookCredentials{URL: fixtureHook("open.feishu.cn")})
	mustOK(t, err)
	accessCall(t, h, "POST", "/v1/configs/public/ops/check/proposals", testAdmin, `{"assignee":"operator","operation":"publish","expectedVersion":0,"content":"test","note":"check","format":"text"}`, 201)
	delivered := false
	found, err := s.dispatchNotification(ctx, "", notificationReceiver(func(r *http.Request) (*http.Response, error) {
		delivered = true
		return hookResponse(200, `{"code":0}`), nil
	}))
	mustOK(t, err)
	if !found || !delivered {
		t.Fatal("worker failed with restricted grants")
	}
	accessCall(t, h, "POST", "/v1/logout", review.Token, `{}`, 204)
	t.Log("runtime role created user, rotated password, dispatched notification and revoked session")
	// Exercise schema 3 using only the documented runtime grants.
	channel, err := s.addChannel("admin", "admin", "security", "lark", webhookCredentials{URL: fixtureHook("open.larksuite.com")})
	mustOK(t, err)
	accessCall(t, h, "POST", "/v1/security/channel", testAdmin, bodyJSON(map[string]any{"id": channel.ID, "enabled": true}), 204)
	for range 8 {
		mustOK(t, s.failedLogin(ctx, "admin", 1))
	}
	found, err = s.dispatchLoginAlert(ctx, notificationReceiver(func(*http.Request) (*http.Response, error) {
		return hookResponse(200, `{"code":0}`), nil
	}))
	mustOK(t, err)
	if !found {
		t.Fatal("runtime role could not lease a security alert")
	}
	accessCall(t, h, "GET", "/v1/security/logins?result=locked", testAdmin, "", 200)
	accessCall(t, h, "POST", "/v1/configs/public/ops/new/sensitivity", testAdmin, `{"expectedVersion":0,"confirm":"public/ops/new","sensitive":true}`, 204)
	mustOK(t, s.verify())
	_ = readTestBackup(t, s)
	for _, q := range []string{`DELETE FROM vela.revisions`, `UPDATE vela.control SET schema_version=2`, `DELETE FROM vela.token_names`, `CREATE TABLE vela.forbidden(i int)`} {
		if _, err = p.Exec(ctx, q); dbCode(err) != "42501" {
			t.Fatalf("unsafe grant: %s: %v", q, err)
		}
	}
}
func TestReadOnlySessionUnready(t *testing.T) {
	if isolatedPool == nil {
		t.Skip("requires an isolated single-session database")
	}
	s := storeFor(t)
	s.cancel()
	s.stopped.Wait()
	ctx := t.Context()
	_, err := s.pool.Exec(ctx, `SET default_transaction_read_only = on`)
	mustOK(t, err)
	if err = s.syncFromDB(ctx); !errors.Is(err, offline) || s.ready() {
		t.Fatalf("read-only endpoint accepted: %v", err)
	}
	w := httptest.NewRecorder()
	handler(s, options{}).ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code)
	}
	_, err = s.pool.Exec(ctx, `SET default_transaction_read_only = off`)
	mustOK(t, err)
	mustOK(t, s.syncFromDB(ctx))
	if !s.ready() {
		t.Fatal("writable session failed to recover")
	}
}

func TestDBIdentityAndStrongRead(t *testing.T) {
	a := storeFor(t)
	b := openExistingFor(t, a.pool, a.dataKey)
	b.cancel()
	b.stopped.Wait()
	h := handlerFor(b)
	_, tok, err := a.mintToken(Principal{"member", "app", []string{"public"}}, nil)
	mustOK(t, err)
	mustOK(t, b.syncFromDB(t.Context()))
	request := func(want int) {
		t.Helper()
		req := httptest.NewRequest("GET", "/v1/configs/public/g/id", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Vela-Consistency", "strong")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
	}
	request(404)
	for _, v := range a.tokens {
		mustOK(t, a.revokeToken(v.ID))
	}
	request(401)
	_, err = a.pool.Exec(t.Context(), `UPDATE vela.control SET store_id='replacement'`)
	mustOK(t, err)
	if !errors.Is(b.syncFromDB(t.Context()), wrongDB) || b.ready() {
		t.Fatal("silently adopted different database")
	}
	if _, err = b.change(testKey, "publish", "admin", Change{Expected: ptr(uint64(0)), Content: ptr("bad"), Format: "text"}); !errors.Is(err, wrongDB) {
		t.Fatal("stale store wrote to replacement")
	}
}
