package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gitlayzer/vela/client"
)

func sdkCall(t *testing.T, h http.Handler, method, path, token, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, "/nacos"+path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("accessToken", token)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	if rr.Code != want || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("SDK %s: got %d, want %d with no-store", method, rr.Code, want)
	}
	return rr
}
func sdkLogin(t *testing.T, h http.Handler, name, password string) string {
	t.Helper()
	r := sdkCall(t, h, "POST", "/v1/auth/users/login?username="+url.QueryEscape(name), "", "password="+url.QueryEscape(password), 200)
	var result struct {
		AccessToken string
		TokenTTL    int
		GlobalAdmin bool
	}
	mustOK(t, json.Unmarshal(r.Body.Bytes(), &result))
	if !strings.HasPrefix(result.AccessToken, nacosPrefix) || result.TokenTTL < 1 || result.GlobalAdmin || strings.Contains(r.Body.String(), password) {
		t.Fatal("unsafe SDK login response")
	}
	return result.AccessToken
}
func sdkApp(t *testing.T, s *Store, g *nacosGateway) (testGrant, string) {
	t.Helper()
	app := accessMint(t, handlerFor(s), "sdk-app", "app", []string{"public"}, nil)
	return app, sdkLogin(t, g.httpHandler(), app.Name, app.Token)
}
func TestNacosHTTPAuthorization(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	g := newNacosGateway(s, false, false, 10)
	sdk := g.httpHandler()
	app, token := sdkApp(t, s, g)
	key := nacosKey{DataID: "test.properties"}
	k := key.key()
	put(t, s, k, 0, "配置=海风\r\n")
	mustOK(t, s.addSpace(Space{ID: "private", Name: "private"}))
	path := nacosConfigs + "?dataId=" + key.DataID
	for _, secret := range []string{"", testAdmin, app.Token, token + "a", testReader, "nc1_X"} {
		sdkCall(t, sdk, "GET", path, secret, "", 403)
	}
	accessCall(t, h, "GET", "/v1/spaces", token, "", 401)
	sdkCall(t, sdk, "GET", "/v1/users", token, "", 404)
	sdkCall(t, sdk, "POST", "/v1/auth/login", "", "username=wrong&password="+app.Token, 403)
	raw := "&username=" + app.Name + "&password=" + app.Token
	sdkCall(t, sdk, "GET", path+raw, "", "", 403)
	direct := newNacosGateway(s, false, false, 10)
	direct.direct = newDirectSessions()
	sdkCall(t, direct.httpHandler(), "GET", path+raw, "", "", 200)
	sdkCall(t, direct.httpHandler(), "GET", path+raw, token, "", 403)
	sdkCall(t, sdk, "GET", path+"&accessToken="+token, "", "", 200)
	sdkCall(t, sdk, "GET", path+"&accessToken=invalid", token, "", 403)
	for _, bad := range []string{"&tag=a", "&grayName=blue", "&betaIps=127.0.0.1", "&encryptedDataKey=abc", "&dataId=x", "&group=x%2Fy", "&group=%ff", "&tenant=public&namespaceId=private"} {
		sdkCall(t, sdk, "GET", path+bad, token, "", 400)
	}
	sdkCall(t, sdk, "GET", path+"&tenant=private", token, "", 403)
	sdkCall(t, sdk, "DELETE", path, token, "", 403)
	sdkCall(t, sdk, "POST", path, token, "content=invalid", 403)
	rr := sdkCall(t, sdk, "GET", path+"&tenant=public&group=DEFAULT_GROUP", token, "", 200)
	if rr.Body.String() != "配置=海风\r\n" || rr.Header().Get("Content-MD5") != nacosMD5(s.get(k)) || rr.Header().Get("configType") != "text" {
		t.Fatal("payload mismatch")
	}
	grant, e := g.openTicket(token)
	mustOK(t, e)
	expired := grant
	expired.expires = time.Now().Unix() - 1
	sdkCall(t, sdk, "GET", path, g.ticket(expired), "", 403)
	other, e := newState(s.dataKey)
	mustOK(t, e)
	other.storeID = "another-database"
	if _, e = newNacosGateway(other, false, false, 1).openTicket(token); !errors.Is(e, forbidden) {
		t.Fatal("ticket replayed on different database")
	}
	second := openExistingFor(t, s.pool, s.dataKey)
	replica := newNacosGateway(second, false, false, 1)
	sdkCall(t, replica.httpHandler(), "GET", path, token, "", 200)
	mustOK(t, s.revokeToken(app.ID))
	mustOK(t, second.syncFromDB(t.Context()))
	for _, handler := range []http.Handler{sdk, replica.httpHandler(), direct.httpHandler()} {
		sdkCall(t, handler, "GET", path, token, "", 403)
	}
}

func TestNacosGovernance(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	g := newNacosGateway(s, true, true, 10)
	sdk := g.httpHandler()
	const path = nacosConfigs + "?dataId=app.json"
	var u newAccount
	mustOK(t, json.Unmarshal(accessCall(t, h, "POST", "/v1/users", testAdmin, `{"name":"sdk-writer","role":"publisher","spaces":["public"]}`, 201).Body.Bytes(), &u))
	restricted := testLogin(t, h, u.User.Name, u.TemporaryPassword, true)
	sdkCall(t, sdk, "POST", "/v1/auth/login", "", "username=sdk-writer&password="+u.TemporaryPassword, 403)
	password := rand.Text()
	changeSecret(t, h, restricted, u.TemporaryPassword, password, 204)
	token := sdkLogin(t, sdk, "sdk-writer", password)
	sdkCall(t, newNacosGateway(s, false, false, 10).httpHandler(), "GET", path, token, "", 403)
	sdkCall(t, newNacosGateway(s, true, false, 10).httpHandler(), "POST", path, token, "content=x", 403)
	_, readOnly := sdkApp(t, s, g)
	sdkCall(t, sdk, "POST", path, readOnly, "content=x", 403)
	for _, role := range []string{"viewer", "editor"} {
		account := testAccount(t, h, "sdk-"+role, role, []string{"public"})
		ticket := g.ticket(nacosGrant{'u', digest(account.Token), time.Now().Add(time.Minute).Unix()})
		sdkCall(t, sdk, "POST", path, ticket, "content=bad", 403)
		sdkCall(t, sdk, "DELETE", path, ticket, "", 403)
		accessCall(t, h, "POST", "/v1/users/"+account.Name+"/reset", testAdmin, `{"version":2}`, 200)
		sdkCall(t, sdk, "GET", path, ticket, "", 403)
	}
	for _, body := range []string{"content=x&type=json", "content=1&tag=red", "content=1&beta-ips=all", "content=1&grayRule=x", "content=1&encryptedDataKey=foo", "type=json", "content=" + strings.Repeat("x", client.MaxContent+1)} {
		sdkCall(t, sdk, "POST", path, token, body, 400)
	}
	sdkCall(t, sdk, "POST", path, token, "content=1&type=json", 200)
	key := nacosKey{DataID: "app.json"}
	k := key.key()
	if accessCall(t, h, "GET", "/v1/configs/"+k.String(), testAdmin, "", 200).Body.String() != "1" {
		t.Fatal("native read failed")
	}
	old := s.get(k)
	if old.Version != 1 || old.Author != "sdk-writer" || old.Hash != digest("1") || nacosMD5(old) != "c4ca4238a0b923820dcc509a6f75849b" {
		t.Fatal("native history or checksums")
	}
	grant, e := g.openTicket(token)
	mustOK(t, e)
	v, e := g.resolve(t.Context(), grant)
	mustOK(t, e)
	var winners atomic.Int64
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			text := "2"
			err := g.mutate(t.Context(), v, nacosMutation{nacosKey: key, cas: nacosMD5(old), content: &text})
			if err == nil {
				winners.Add(1)
			} else if !errors.Is(err, conflict) {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if winners.Load() != 1 || s.get(k).Version != 2 {
		t.Fatal("CAS had multiple winners")
	}
	sdkCall(t, sdk, "POST", path, token, "content=3&casMd5="+nacosMD5(old), 409)
	zero, version := uint64(0), uint64(2)
	candidate := "3"
	_, e = s.rollout(k, "gray", "admin", grayInput{Change: Change{Expected: &version, Content: &candidate, Format: "json"}, GrayRevision: &zero, Percent: 100})
	mustOK(t, e)
	sdkCall(t, sdk, "DELETE", path, token, "", 409)
	if sdkCall(t, sdk, "GET", path, token, "", 200).Body.String() != "2" {
		t.Fatal("unexpected gray exposure")
	}
	rev := s.grayFor(k).Revision
	_, e = s.rollout(k, "cancel", "admin", grayInput{Change: Change{Expected: &version}, GrayRevision: &rev})
	mustOK(t, e)
	n, e := s.spaceInfo("public")
	mustOK(t, e)
	yes := true
	_, e = s.editSpace("public", "edit", "admin", spaceEdit{Expected: &n.Version, Approval: &yes})
	mustOK(t, e)
	sdkCall(t, sdk, "POST", path, token, "content=4", 403)
	sdkCall(t, sdk, "DELETE", path, token, "", 403)
	accessCall(t, h, "PATCH", "/v1/users/sdk-writer", testAdmin, `{"version":2,"disabled":true,"role":"publisher","spaces":["public"]}`, 200)
	sdkCall(t, sdk, "GET", path, token, "", 403)
	if err := g.mutate(t.Context(), v, nacosMutation{nacosKey: key, remove: true}); !errors.Is(err, forbidden) {
		t.Fatal("stale request passed transaction guard", err)
	}
	rows, e := s.history(&k, "", 0)
	mustOK(t, e)
	if len(rows) != 2 || rows[0].Note != "Nacos SDK" {
		t.Fatal("unexpected write")
	}
}
func waitSDK(t *testing.T, condition func() bool) {
	t.Helper()
	end := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(end) {
			t.Fatal("SDK state not reached")
		}
		time.Sleep(time.Millisecond)
	}
}
func TestNacosLongPolling(t *testing.T) {
	s := storeFor(t)
	g := newNacosGateway(s, false, false, 1)
	app, token := sdkApp(t, s, g)
	grant, e := g.openTicket(token)
	mustOK(t, e)
	v, e := g.resolve(t.Context(), grant)
	mustOK(t, e)
	key := nacosKey{DataID: "test", Group: "group"}
	k := key.key()
	snap := put(t, s, k, 0, "")
	if nacosMD5(snap) != "d41d8cd98f00b204e9800998ecf8427e" {
		t.Fatal("empty checksum")
	}
	ch := make(chan error, 1)
	batch := []nacosListen{{key, nacosMD5(snap)}}
	wait := func(ctx context.Context) {
		go func() { _, err := g.poll(ctx, grant, v, batch, 30*time.Second); ch <- err }()
		waitSDK(t, func() bool { return s.hub.count(k) == 1 })
	}
	ctx, cancel := context.WithCancel(t.Context())
	wait(ctx)
	if _, e := g.poll(ctx, grant, v, batch, time.Second); !errors.Is(e, nacosBusy) {
		t.Fatal("missing capacity gate")
	}
	cancel()
	if !errors.Is(<-ch, context.Canceled) {
		t.Fatal("cancellation")
	}
	if out, e := g.poll(t.Context(), grant, v, batch, 10*time.Millisecond); e != nil || len(out) != 0 {
		t.Fatal("poll timeout")
	}
	mixed := "test\x02group\x02\x01other\x02group\x02\x02private\x01"
	probe := func(raw string, want int) string {
		return sdkCall(t, g.httpHandler(), "POST", nacosListener, token, "Listening-Configs="+url.QueryEscape(raw), want).Body.String()
	}
	probe(mixed, 403)
	probe("a\x02b", 400)
	probe(strings.Repeat("test\x02group\x02\x01", 2), 400)
	if probe("test\x02group\x02\x02public\x01", 200) != "test%02group%02public%01" {
		t.Fatal("tenant roundtrip")
	}
	wait(t.Context())
	mustOK(t, s.revokeToken(app.ID))
	put(t, s, k, 1, "updated")
	if !errors.Is(<-ch, forbidden) || g.subscriptions.Load() != 0 || g.streams.Load() != 0 || s.hub.count(k) != 0 {
		t.Fatal("revoked poll leaked")
	}
}
