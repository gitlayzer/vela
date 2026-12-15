package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The console opts in explicitly. Cookies alone never authenticate the API.
const consoleHeader = "X-Vela-Console"

type browserKey struct{}
type browserSession struct {
	prefix string // includes scheme and authority (cookies alone do not isolate ports)
	secure bool
	hash   string
}

type consoleGrant struct {
	Name       string    `json:"name"`
	SessionID  string    `json:"sessionId"`
	MustChange bool      `json:"mustChange"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

func consoleSession(r *http.Request) browserSession {
	v, _ := r.Context().Value(browserKey{}).(browserSession)
	return v
}

func (b browserSession) sessionHash(secret string) string { return digest(b.prefix + secret) }

// An opaque public binding, not the credential or its stored digest. A stale tab
// cannot silently submit as the user who most recently logged in on another tab.
func (b browserSession) id() string { return digest("console-id:" + b.hash)[:32] }

func (b browserSession) cookie(name string) *http.Cookie {
	return &http.Cookie{Name: name, Path: "/v1/", HttpOnly: true, Secure: b.secure, SameSite: http.SameSiteStrictMode}
}

func (b browserSession) remove(w http.ResponseWriter, name string) {
	c := b.cookie(name)
	c.MaxAge = -1
	http.SetCookie(w, c)
}

func (b browserSession) clear(w http.ResponseWriter) {
	if b.hash != "" {
		// A delayed logout or password-change response can expire only its own cookie.
		b.remove(w, b.prefix+b.id())
	}
}

func (b browserSession) login(w http.ResponseWriter, r *http.Request, name string, result loginResponse) {
	for _, c := range r.Cookies() {
		if strings.HasPrefix(c.Name, b.prefix) && len(c.Name) == len(b.prefix)+32 {
			b.remove(w, c.Name)
		}
	}
	b.hash = b.sessionHash(result.Token)
	c := b.cookie(b.prefix + b.id())
	c.Value, c.Expires = result.Token, result.ExpiresAt
	http.SetCookie(w, c)
	respond(w, 200, consoleGrant{name, b.id(), result.MustChange, result.ExpiresAt})
}

func (a *api) consoleRequest(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	secure := r.TLS != nil || a.opts.behindTLSProxy
	scheme := "http"
	if secure {
		scheme = "https"
	}
	origin := scheme + "://" + strings.ToLower(r.Host)
	host := (&url.URL{Host: r.Host}).Hostname()
	origins, sites := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	if r.Host == "" || !secure && !net.ParseIP(host).IsLoopback() && !strings.EqualFold(host, "localhost") ||
		len(origins)+len(sites) == 0 || len(origins) > 1 || len(sites) > 1 ||
		len(origins) == 1 && origins[0] != origin || len(sites) == 1 && sites[0] != "same-origin" ||
		len(r.Header.Values(consoleHeader)) != 1 || len(r.Header.Values("Authorization")) != 0 {
		fail(w, http.StatusForbidden, "控制台请求必须来自同一安全来源")
		return nil, false
	}
	b := browserSession{prefix: "vela-" + digest(origin)[:24] + "-", secure: secure}
	if secure {
		b.prefix = "__Secure-" + b.prefix
	}
	for _, c := range r.Cookies() {
		if !strings.HasPrefix(c.Name, b.prefix) || len(c.Name) != len(b.prefix)+32 {
			continue
		}
		if b.hash != "" { // conflicting credentials: require a fresh login
			b.hash = ""
			break
		}
		b.hash = b.sessionHash(c.Value)
		if c.Name != b.prefix+b.id() {
			b.hash = ""
			break
		}
	}
	header := r.Header.Get(consoleHeader)
	if r.Method == "GET" && r.URL.Path == "/v1/session" && r.URL.RawPath == "" && r.URL.RawQuery == "" && header == "1" {
		a.restoreConsole(w, r, b)
		return nil, false
	}
	if r.Method == "POST" && r.URL.Path == "/v1/login" && r.URL.RawPath == "" {
		if header != "1" {
			fail(w, http.StatusBadRequest, "登录请求无效")
			return nil, false
		}
	} else if b.hash == "" || header != b.id() {
		fail(w, http.StatusUnauthorized, "控制台会话已变更，请重新登录")
		return nil, false
	}
	return r.WithContext(context.WithValue(r.Context(), browserKey{}, b)), true
}

// Read the original session on the primary without issuing or extending it.
// Never set cookies on a read: its response may arrive after another login.
func (a *api) restoreConsole(w http.ResponseWriter, r *http.Request, b browserSession) {
	if b.hash == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !a.store.ready() {
		report(w, offline)
		return
	}
	v, err := a.store.session(r.Context(), a.store.pool, b.hash)
	if errors.Is(err, pgx.ErrNoRows) {
		w.WriteHeader(http.StatusNoContent)
	} else if err != nil {
		report(w, offline)
	} else {
		respond(w, 200, consoleGrant{v.Name, b.id(), v.mustChange, v.expires})
	}
}
