package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type consoleClient struct {
	t      *testing.T
	h      http.Handler
	origin string
	cookie *http.Cookie
	grant  consoleGrant
}

func (c *consoleClient) call(method, path, binding, body string, want int, alter ...func(*http.Request)) *httptest.ResponseRecorder {
	c.t.Helper()
	r := httptest.NewRequest(method, c.origin+path, strings.NewReader(body))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if method != "GET" {
		r.Header.Set("Origin", c.origin)
		r.Header.Set("Content-Type", "application/json")
	}
	if binding != "" {
		r.Header.Set(consoleHeader, binding)
	}
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	for _, change := range alter {
		change(r)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if w.Code != want {
		c.t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, want)
	}
	if method == "GET" && w.Header().Get("Set-Cookie") != "" {
		c.t.Fatal("read changed the cookie")
	}
	return w
}

func (c *consoleClient) login(name, password string, restricted, secure bool) {
	c.t.Helper()
	w := c.call("POST", "/v1/login", "1", bodyJSON(map[string]string{"name": name, "password": password}), 200)
	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		c.t.Fatal("missing session cookie")
	}
	c.cookie = cookies[len(cookies)-1]
	v := c.cookie
	if !v.HttpOnly || v.Secure != secure || v.Domain != "" || v.Path != "/v1/" || v.SameSite != http.SameSiteStrictMode || v.Value == "" || strings.HasPrefix(v.Value, sessionPrefix) {
		c.t.Fatal("incorrect cookie scope")
	}
	if json.Unmarshal(w.Body.Bytes(), &c.grant) != nil || c.grant.Name != name || c.grant.MustChange != restricted || len(c.grant.SessionID) != 32 || strings.Contains(w.Body.String(), v.Value) || strings.Contains(w.Body.String(), `"token"`) || w.Header().Get("Cache-Control") != "no-store" {
		c.t.Fatal("invalid console metadata")
	}
	ttl := 8 * time.Hour
	if restricted {
		ttl = 10 * time.Minute
	}
	if c.grant.ExpiresAt.Unix() != v.Expires.Unix() || time.Until(v.Expires) < ttl-time.Minute || time.Until(v.Expires) > ttl+time.Minute {
		c.t.Fatal("cookie did not use original expiry")
	}
}

func TestConsoleSessionLifecycle(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	c := consoleClient{t: t, h: h, origin: "https://console.test"}
	c.call("GET", "/v1/session", "1", "", 204)
	w := accessCall(t, h, "POST", "/v1/users", testAdmin, bodyJSON(Principal{"tester", "editor", []string{"public"}}), 201)
	var account newAccount
	mustOK(t, json.Unmarshal(w.Body.Bytes(), &account))
	c.login("tester", account.TemporaryPassword, true, true)
	checkRestore := func() {
		for range 2 {
			w := c.call("GET", "/v1/session", "1", "", 200)
			if !bytes.Equal(bytes.TrimSpace(w.Body.Bytes()), []byte(bodyJSON(c.grant))) || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("restore changed session metadata")
			}
		}
		var count int
		mustOK(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM vela.sessions WHERE name='tester'`).Scan(&count))
		if count != 1 {
			t.Fatal("restore issued another session")
		}
	}
	checkRestore()
	c.call("GET", "/v1/spaces", c.grant.SessionID, "", 403)
	password := rand.Text()
	changed := c.call("POST", "/v1/password", c.grant.SessionID, bodyJSON(map[string]string{"currentPassword": account.TemporaryPassword, "newPassword": password}), 204)
	if cookies := changed.Result().Cookies(); len(cookies) != 1 || cookies[0].Name != c.cookie.Name || cookies[0].MaxAge >= 0 {
		t.Fatal("password change did not expire its cookie")
	}
	c.call("GET", "/v1/session", "1", "", 204)
	c.login("tester", password, false, true)
	checkRestore()
	c.call("GET", "/v1/spaces", c.grant.SessionID, "", 200)
	old := c
	c.login("tester", password, false, true)
	if old.cookie.Name == c.cookie.Name {
		t.Fatal("a late deletion would erase a new cookie")
	}
	old.call("GET", "/v1/session", "1", "", 204)
	c.call("POST", "/v1/logout", old.grant.SessionID, "{}", 401)
	c.call("GET", "/v1/spaces", c.grant.SessionID, "", 200)
	loggedOut := c.call("POST", "/v1/logout", c.grant.SessionID, "{}", 204)
	if cookies := loggedOut.Result().Cookies(); len(cookies) != 1 || cookies[0].Name != c.cookie.Name || cookies[0].MaxAge >= 0 {
		t.Fatal("logout did not expire its cookie")
	}
	c.call("GET", "/v1/session", "1", "", 204)
	c.login("tester", password, false, true)
	_, err := s.pool.Exec(t.Context(), `UPDATE vela.sessions SET expires_at=clock_timestamp()-interval '1 second' WHERE name='tester'`)
	mustOK(t, err)
	c.call("GET", "/v1/session", "1", "", 204)
	c.call("GET", "/v1/spaces", c.grant.SessionID, "", 401)
	c.login("tester", password, false, true)
	_, err = s.pool.Exec(t.Context(), `UPDATE vela.users SET version=version+1,role='viewer' WHERE name='tester'`)
	mustOK(t, err)
	c.call("GET", "/v1/session", "1", "", 204)
	c.call("GET", "/v1/spaces", c.grant.SessionID, "", 401)
}

func TestConsoleOriginAndBinding(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	password := rand.Text()
	_, err := s.pool.Exec(t.Context(), `UPDATE vela.users SET password_hash=$1 WHERE name='admin'`, passwordHash(password))
	mustOK(t, err)
	c := consoleClient{t: t, h: h, origin: "http://127.0.0.1:8793"}
	c.login("admin", password, false, false)
	c.call("GET", "/v1/session", "1", "", 200)
	c.call("GET", "/v1/spaces", "", "", 401)
	c.call("GET", "/v1/spaces", "1", "", 401)
	c.call("GET", "/v1/spaces", c.grant.SessionID, "", 200)
	c.call("GET", "/v1/spaces", c.grant.SessionID, "", 401, func(r *http.Request) { r.AddCookie(c.cookie) })
	c.call("GET", "/v1/spaces", c.grant.SessionID, "", 403, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testAdmin) })
	c.call("GET", "/v1/session", "1", "", 403, func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") })
	c.call("GET", "/v1/session", "1", "", 403, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") })
	c.call("GET", "/v1/session", "1", "", 403, func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:8794") })
	c.call("POST", "/v1/logout", c.grant.SessionID, "{}", 403, func(r *http.Request) { r.Header.Set("Origin", "null") })
	c.call("POST", "/v1/login", "1", "{}", 403, func(r *http.Request) { r.Header.Set("Origin", "https://console.test") })
	accessCall(t, h, "GET", "/v1/spaces", sessionPrefix+c.cookie.Value, "", 401)
	accessCall(t, h, "GET", "/v1/spaces", testAdmin, "", 200)
	c.origin = "http://127.0.0.1:8794"
	c.call("GET", "/v1/session", "1", "", 204)
	c.call("POST", "/v1/logout", c.grant.SessionID, "{}", 401)
	c.origin = "http://console.test"
	c.call("GET", "/v1/session", "1", "", 403, func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") })
	c.h = handler(s, options{behindTLSProxy: true})
	c.origin = "https://console.test"
	body := bodyJSON(map[string]string{"name": "admin", "password": password})
	w := c.call("POST", "/v1/login", "1", body, 200, func(r *http.Request) { r.TLS = nil })
	if cookies := w.Result().Cookies(); len(cookies) != 1 || !cookies[0].Secure {
		t.Fatal("proxy must issue Secure cookies")
	}
	c.cookie = w.Result().Cookies()[0]
	c.call("GET", "/v1/session", "1", "", 200, func(r *http.Request) { r.TLS = nil })
	s.Close()
	s.healthyAt.Store(0)
	c.call("GET", "/v1/session", "1", "", 503)
}
