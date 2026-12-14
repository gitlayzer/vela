package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func bodyJSON(v any) string {
	b, e := json.Marshal(v)
	if e != nil {
		panic(e)
	}
	return string(b)
}
func testLogin(t *testing.T, h http.Handler, name, password string, mustChange bool) string {
	t.Helper()
	w := accessCall(t, h, "POST", "/v1/login", "", bodyJSON(map[string]string{"name": name, "password": password}), 200)
	var v loginResponse
	if json.Unmarshal(w.Body.Bytes(), &v) != nil || v.MustChange != mustChange || !v.ExpiresAt.After(time.Now()) || !strings.HasPrefix(v.Token, sessionPrefix) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid login response")
	}
	return v.Token
}
func changeSecret(t *testing.T, h http.Handler, token, current, next string, code int) {
	t.Helper()
	accessCall(t, h, "POST", "/v1/password", token, bodyJSON(map[string]string{"currentPassword": current, "newPassword": next}), code)
}
func testAccount(t *testing.T, h http.Handler, name, role string, spaces []string) testGrant {
	t.Helper()
	p := Principal{name, role, spaces}
	var out newAccount
	w := accessCall(t, h, "POST", "/v1/users", testAdmin, bodyJSON(p), 201)
	mustOK(t, json.Unmarshal(w.Body.Bytes(), &out))
	if !out.User.MustChange || out.User.Version != 1 || out.TemporaryPassword == "" {
		t.Fatal("missing temporary credential")
	}
	pre := testLogin(t, h, name, out.TemporaryPassword, true)
	password := rand.Text()
	changeSecret(t, h, pre, out.TemporaryPassword, password, 204)
	return testGrant{tokenInfo: tokenInfo{Principal: p, ID: name}, Token: testLogin(t, h, name, password, false)}
}
func TestBootstrapAndSessionLife(t *testing.T) {
	s := storeFor(t)
	ctx := t.Context()
	b := openExistingFor(t, s.pool, s.dataKey)
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	var wg sync.WaitGroup
	for _, db := range []*Store{s, b} {
		wg.Go(func() {
			if e := db.bootstrapAdmin(ctx, logger); e != nil {
				t.Error(dbCode(e))
			}
		})
	}
	wg.Wait()
	var entry struct {
		InitialPassword string `json:"initialPassword"`
	}
	if json.Unmarshal(log.Bytes(), &entry) != nil || len(entry.InitialPassword) < 20 {
		t.Fatal("expected exactly one initial credential log")
	}
	initial := entry.InitialPassword
	log.Reset()
	mustOK(t, b.bootstrapAdmin(ctx, logger))
	if log.Len() != 0 {
		t.Fatal("logged twice")
	}
	h := handler(s, options{})
	other := handler(b, options{})
	accessCall(t, h, "GET", "/v1/spaces", initial, "", 401)
	accessCall(t, h, "GET", "/v1/spaces", testAdmin, "", 401)
	first := testLogin(t, h, "admin", initial, true)
	second := testLogin(t, other, "admin", initial, true)
	for _, path := range []string{"/v1/users", "/v1/spaces", "/v1/status", "/v1/backup", "/v1/configs/public/g/k", "/v1/users/admin/channels"} {
		accessCall(t, h, "GET", path, first, "", 403)
	}
	accessCall(t, h, "POST", "/v1/tokens", first, `{"name":"any","role":"app","spaces":["public"]}`, 403)
	changeSecret(t, h, first, initial, initial, 400)
	changeSecret(t, h, first, initial, "short", 400)
	changed := rand.Text()
	changeSecret(t, h, first, rand.Text(), changed, 400)
	changeSecret(t, h, first, initial, changed, 204)
	changeSecret(t, other, second, initial, rand.Text(), 401)
	accessCall(t, other, "GET", "/v1/spaces", first, "", 401)
	accessCall(t, h, "POST", "/v1/login", "", bodyJSON(map[string]string{"name": "admin", "password": initial}), 401)
	var encoded, events string
	mustOK(t, s.pool.QueryRow(ctx, `SELECT password_hash,(SELECT jsonb_agg(detail)::text FROM vela.events) FROM vela.users WHERE name='admin'`).Scan(&encoded, &events))
	if !passwordMatches(encoded, changed) || strings.Contains(encoded, changed) || strings.Contains(events, initial) || strings.Contains(events, changed) || strings.Contains(events, encoded) {
		t.Fatal("incorrect secret persistence")
	}
	s = restartFor(t, s)
	mustOK(t, s.bootstrapAdmin(ctx, logger))
	if log.Len() != 0 {
		t.Fatal("restart changed admin password")
	}
	h = handler(s, options{})
	token := testLogin(t, h, "admin", changed, false)
	accessCall(t, other, "GET", "/v1/users", token, "", 200)
	// A request authenticated before logout cannot pass the transaction guard afterwards.
	r := httptest.NewRequest("PUT", "/v1/configs/public/g/k", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	a := api{store: s}
	rr, ok := a.authenticate(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("precheck")
	}
	accessCall(t, other, "POST", "/v1/logout", token, "{}", 204)
	if err := s.update(func(*writeTx) error { t.Fatal("stale write admitted"); return nil }, a.guard(rr)); !errors.Is(err, forbidden) {
		t.Fatal(err)
	}
	accessCall(t, h, "GET", "/v1/spaces", token, "", 401)
	token = testLogin(t, other, "admin", changed, false)
	_, e := s.pool.Exec(ctx, `UPDATE vela.sessions SET expires_at=now()-interval '1 second' WHERE hash=$1`, digest(token))
	mustOK(t, e)
	accessCall(t, h, "GET", "/v1/users", token, "", 401)
}
func TestUsersAndDesignatedReview(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	scope := []string{"public"}
	ctx := t.Context()
	for _, p := range []Principal{{"admin", "editor", scope}, {"another", "admin", scope}, {"bob", "app", scope}, {"bob", "viewer", []string{"missing"}}, {"bob", "editor", []string{"*"}}, {"bad name", "editor", scope}} {
		accessCall(t, h, "POST", "/v1/users", testAdmin, bodyJSON(p), 400)
	}
	accessCall(t, h, "PATCH", "/v1/users/admin", testAdmin, `{}`, 403)
	accessCall(t, h, "POST", "/v1/users/admin/reset", testAdmin, `{}`, 403)
	dev := testAccount(t, h, "developer", "editor", scope)
	review := testAccount(t, h, "reviewer", "publisher", scope)
	accessCall(t, h, "GET", "/v1/users", dev.Token, "", 403)
	accessCall(t, h, "GET", "/v1/users/reviewer/channels", dev.Token, "", 403)
	accessCall(t, h, "POST", "/v1/tokens", testAdmin, bodyJSON(review.Principal), 400)
	a := accessCall(t, h, "GET", "/v1/approvers?namespace=public", dev.Token, "", 200).Body.String()
	if strings.Contains(a, "developer") || !strings.Contains(a, "reviewer") || !strings.Contains(a, "admin") {
		t.Fatal("approver filter")
	}
	const target = "/v1/configs/public/g/id/proposals"
	propose := func(name string, want int) Proposal {
		t.Helper()
		w := accessCall(t, h, "POST", target, dev.Token, bodyJSON(map[string]any{"assignee": name, "operation": "publish", "content": "config-body", "format": "text", "expectedVersion": 0, "note": "draft"}), want)
		var v Proposal
		if want == 201 {
			mustOK(t, json.Unmarshal(w.Body.Bytes(), &v))
		}
		return v
	}
	propose("developer", 400)
	propose("missing", 400)
	v := propose("reviewer", 201)
	v2 := propose("reviewer", 201)
	var n int
	mustOK(t, s.pool.QueryRow(ctx, "SELECT count(*) FROM vela.outbox").Scan(&n))
	if n != 0 {
		t.Fatal("unbound recipient generated a job")
	}
	if v.Assignee != "reviewer" || v.Reviewer != "" {
		t.Fatal("assignment changed audit")
	}
	const inbox = "/v1/releases?namespace=public&mine=true"
	if strings.Contains(accessCall(t, h, "GET", inbox, testAdmin, "", 200).Body.String(), v.ID) || !strings.Contains(accessCall(t, h, "GET", inbox, review.Token, "", 200).Body.String(), v.ID) {
		t.Fatal("inbox scope")
	}
	path := "/v1/releases/" + v.ID
	accessCall(t, h, "POST", path+"/approve", testAdmin, "{}", 403)
	accessCall(t, h, "POST", path+"/reject", testAdmin, `{"reason":"stale"}`, 403)
	accessCall(t, h, "POST", path+"/approve", review.Token, "{}", 200)
	accessCall(t, h, "POST", "/v1/releases/"+v2.ID+"/approve", review.Token, "{}", 409)
	const edit = `{"version":2,"disabled":true,"role":"publisher","spaces":["public"]}`
	accessCall(t, h, "PATCH", "/v1/users/reviewer", testAdmin, edit, 200)
	accessCall(t, h, "PATCH", "/v1/users/reviewer", testAdmin, edit, 409)
	accessCall(t, h, "GET", inbox, review.Token, "", 401)
	if !strings.Contains(accessCall(t, h, "GET", "/v1/releases?namespace=public&status=withdrawn", dev.Token, "", 200).Body.String(), v2.ID) {
		t.Fatal("orphaned pending approval")
	}
	w := accessCall(t, h, "POST", "/v1/users/developer/reset", testAdmin, `{"version":2}`, 200)
	var reset newAccount
	mustOK(t, json.Unmarshal(w.Body.Bytes(), &reset))
	if !reset.User.MustChange {
		t.Fatal("reset")
	}
	accessCall(t, h, "GET", "/v1/spaces", dev.Token, "", 401)
	temp := testLogin(t, h, dev.Name, reset.TemporaryPassword, true)
	accessCall(t, h, "GET", "/v1/spaces", temp, "", 403)
	listing := accessCall(t, h, "GET", "/v1/users", testAdmin, "", 200).Body.String()
	if strings.Contains(listing, reset.TemporaryPassword) || strings.Contains(listing, "password_hash") || strings.Contains(listing, "argon2") {
		t.Fatal("sensitive user listing")
	}
	mustOK(t, s.verify())
}
func TestUpgradeFromSchemaOne(t *testing.T) {
	ctx := t.Context()
	pool := testPool(t)
	key := bytes.Repeat([]byte{47}, 32)
	s, e := newState(key)
	mustOK(t, e)
	_, e = pool.Exec(ctx, coreSQL)
	mustOK(t, e)
	_, e = pool.Exec(ctx, `INSERT INTO vela.control(schema_version,key_id,store_id) VALUES (1,$1,'pre-upgrade')`, s.mark)
	mustOK(t, e)
	legacy := tokenPrefix + strings.Repeat("a", 43)
	for _, role := range []string{"editor", "app"} {
		info := tokenInfo{Principal: Principal{role + "-old", role, []string{"public"}}, ID: role, CreatedAt: time.Now()}
		_, e = pool.Exec(ctx, `INSERT INTO vela.token_names(name) VALUES ($1)`, info.Name)
		mustOK(t, e)
		secret := legacy
		if role == "app" {
			secret = tokenPrefix + strings.Repeat("b", 43)
		}
		_, e = pool.Exec(ctx, `INSERT INTO vela.tokens(id,name,hash,info) VALUES ($1,$2,$3,$4)`, info.ID, info.Name, digest(secret), info)
		mustOK(t, e)
	}
	if !errors.Is(migrate(ctx, pool, bytes.Repeat([]byte{46}, 32)), wrongDB) {
		t.Fatal("wrong key upgrade")
	}
	mustOK(t, migrate(ctx, pool, key))
	mustOK(t, migrate(ctx, pool, key))
	s = openExistingFor(t, pool, key)
	h := handlerFor(s)
	accessCall(t, h, "GET", "/v1/spaces", legacy, "", 401)
	accessCall(t, h, "GET", "/v1/configs/public/g/k", tokenPrefix+strings.Repeat("b", 43), "", 404)
	accessCall(t, h, "POST", "/v1/users", testAdmin, `{"name":"editor-old","role":"editor","spaces":["public"]}`, 400)
	if s.storeID != "pre-upgrade" {
		t.Fatal("changed identity")
	}
	mustOK(t, s.verify())
}
func TestPasswordThrottleAndBackup(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	ctx := t.Context()
	p := testAccount(t, h, "author", "editor", []string{"public"})
	for range 8 {
		accessCall(t, h, "POST", "/v1/login", "", bodyJSON(map[string]string{"name": p.Name, "password": rand.Text()}), 401)
	}
	var locked bool
	mustOK(t, s.pool.QueryRow(ctx, `SELECT locked_until>now() FROM vela.users WHERE name=$1`, p.Name).Scan(&locked))
	if !locked {
		t.Fatal("no password throttle")
	}
	data := readTestBackup(t, s)
	dst := testPool(t)
	mustOK(t, restoreBackup(ctx, dst, s.dataKey, bytes.NewReader(data)))
	var users, sec int
	mustOK(t, dst.QueryRow(ctx, `SELECT (SELECT count(*) FROM vela.users),(SELECT count(*) FROM vela.sessions)`).Scan(&users, &sec))
	if users != 2 || sec != 0 {
		t.Fatalf("users/sessions: %d/%d", users, sec)
	}
	restored := openExistingFor(t, dst, s.dataKey)
	accessCall(t, handler(restored, options{}), "GET", "/v1/spaces", p.Token, "", 401)
}
