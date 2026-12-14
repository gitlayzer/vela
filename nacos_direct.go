package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Some clients send credentials on every poll instead of logging in. Reusing
// the session avoids an Argon2 operation and a new database row per request.
// A cache hit is never an authorization decision. resolve checks the current
// session in PostgreSQL, including its version, permissions and expiration.
type directSessions struct {
	key    [32]byte
	mu     sync.Mutex
	grants map[string]nacosGrant
}

func newDirectSessions() *directSessions {
	d := &directSessions{grants: make(map[string]nacosGrant)}
	rand.Read(d.key[:])
	return d
}
func (g *nacosGateway) httpIdentity(r *http.Request, q url.Values) (nacosGrant, identity, error) {
	raw, e := formToken(r, q)
	if e != nil {
		return nacosGrant{}, identity{}, e
	}
	if raw != "" || q.Has("accessToken") {
		if q.Get("password") != "" {
			return nacosGrant{}, identity{}, forbidden
		}
		grant, err := g.openTicket(raw)
		if err != nil {
			return nacosGrant{}, identity{}, err
		}
		v, err := g.resolve(r.Context(), grant)
		return grant, v, err
	}
	if g.direct == nil {
		return nacosGrant{}, identity{}, forbidden
	}
	return g.directIdentity(r.Context(), q.Get("username"), q.Get("password"))
}
func (g *nacosGateway) directIdentity(ctx context.Context, name, password string) (nacosGrant, identity, error) {
	if name == "" || len(name) > 256 || password == "" || len(password) > 512 || strings.ContainsRune(name, 0) {
		return nacosGrant{}, identity{}, forbidden
	}
	d := g.direct
	mac := hmac.New(sha256.New, d.key[:])
	mac.Write([]byte(name + "\x00" + password))
	id := string(mac.Sum(nil))
	d.mu.Lock()
	cached, ok := d.grants[id]
	d.mu.Unlock()
	if ok {
		v, err := g.resolve(ctx, cached)
		if !errors.Is(err, forbidden) {
			return cached, v, err
		}
		d.mu.Lock()
		if d.grants[id] == cached {
			delete(d.grants, id)
		}
		d.mu.Unlock()
		// Do not convert a revoked session into a fresh session in the same request.
		if cached.expires > time.Now().Unix() {
			return nacosGrant{}, identity{}, forbidden
		}
	}
	grant, e := g.login(ctx, name, password)
	if e != nil {
		return nacosGrant{}, identity{}, e
	}
	v, e := g.resolve(ctx, grant)
	if e == nil && grant.kind == 'u' {
		d.mu.Lock()
		if len(d.grants) >= 1024 {
			for k := range d.grants {
				delete(d.grants, k)
				break
			}
		}
		d.grants[id] = grant
		d.mu.Unlock()
	}
	return grant, v, e
}
