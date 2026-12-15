package main

import (
	"context"
	"crypto/md5" // Nacos wire checksum, never used for authentication or storage.
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gitlayzer/vela/client"
	"github.com/jackc/pgx/v5"
)

// Both SDK transports use the existing store, never a second configuration DB.
// Separate sockets and credential domains keep the console off the SDK ingress.
type nacosGateway struct {
	s                      *Store
	users, writes          bool
	streams, subscriptions atomic.Int64
	commits, notifications atomic.Int64
	limit                  int64
	writers                chan struct{}
	direct                 *directSessions // optional per-request username/password (Node)
}

func newNacosGateway(s *Store, users, writes bool, limit int64) *nacosGateway {
	return &nacosGateway{s: s, users: users, writes: writes, limit: limit, writers: make(chan struct{}, 32)}
}

const (
	nacosBatchLimit        = 3000
	nacosConnectionLimit   = 6000
	nacosSubscriptionLimit = 250000
	nacosPrefix            = "nc1_"
)

var (
	nacosBusy        = errors.New("Nacos gateway busy")
	nacosUnsupported = invalid("unsupported Nacos operation or parameter")
)

// Limit both open streams and the total number of keys across streams.
func reserve(n *atomic.Int64, amount, limit int64) bool {
	if n.Add(amount) <= limit {
		return true
	}
	n.Add(-amount)
	return false
}

type nacosGrant struct {
	kind    byte
	hash    string
	expires int64
}

// The encrypted ticket contains only a reference, not the original app token or
// the browser bearer. All replicas re-evaluate the grant on every operation.
func (g *nacosGateway) ticket(grant nacosGrant) string {
	plain := binary.BigEndian.AppendUint64([]byte{grant.kind}, uint64(grant.expires))
	plain = append(plain, grant.hash...)
	sealed := g.s.encode([]byte("nacos-ticket-v1/"), []byte(g.s.storeID), plain)
	return nacosPrefix + base64.RawURLEncoding.EncodeToString(sealed)
}
func (g *nacosGateway) openTicket(raw string) (nacosGrant, error) {
	var grant nacosGrant
	enc, ok := strings.CutPrefix(raw, nacosPrefix)
	if !ok || len(enc) > 180 {
		return grant, forbidden
	}
	b, e := base64.RawURLEncoding.Strict().DecodeString(enc)
	if e != nil {
		return grant, forbidden
	}
	plain, e := g.s.decode([]byte("nacos-ticket-v1/"), []byte(g.s.storeID), b)
	if e != nil || len(plain) != 73 {
		return grant, forbidden
	}
	grant = nacosGrant{kind: plain[0], expires: int64(binary.BigEndian.Uint64(plain[1:9])), hash: string(plain[9:])}
	return grant, nil
}
func (g *nacosGateway) resolve(ctx context.Context, grant nacosGrant) (identity, error) {
	if !g.s.ready() {
		return identity{}, offline
	}
	if time.Now().Unix() >= grant.expires {
		return identity{}, forbidden
	}
	switch grant.kind {
	case 'a':
		if info, ok := (tokenKey{g.s, grant.hash}).lookup(); ok {
			return identity{Principal: info.Principal}, nil
		}
	case 'u':
		if !g.users {
			return identity{}, forbidden
		}
		v, e := g.s.session(ctx, g.s.pool, grant.hash)
		if e == nil && !v.mustChange && v.Role != "auditor" {
			g.s.touchSession(ctx, v)
			return v, nil
		}
		if e != nil && !errors.Is(e, pgx.ErrNoRows) {
			return identity{}, offline
		}
	}
	return identity{}, forbidden
}
func (g *nacosGateway) login(ctx context.Context, name, password string) (nacosGrant, error) {
	var grant nacosGrant
	if name == "" || len(name) > 256 || password == "" || len(password) > 512 {
		return grant, forbidden
	}
	if strings.HasPrefix(password, tokenPrefix) {
		h := digest(password)
		if info, ok := (tokenKey{g.s, h}).lookup(); ok && info.Name == name {
			expires := time.Now().Add(8 * time.Hour).Unix()
			if info.ExpiresAt != nil {
				expires = min(expires, info.ExpiresAt.Unix())
			}
			return nacosGrant{'a', h, expires}, nil
		}
	}
	if !g.users || !accountName.MatchString(name) {
		return grant, forbidden
	}
	select {
	case hashSlots <- struct{}{}:
		defer releaseHash()
	default:
		return grant, nacosBusy
	}
	session, e := g.s.signInFor(ctx, name, password, false)
	if e != nil {
		return grant, e
	}
	return nacosGrant{'u', digest(session.Token), session.ExpiresAt.Unix()}, nil
}

// Preserve the original tenant on replies: SDK caches distinguish empty tenant
// from explicit public, while both map to the Vela public namespace.
type nacosKey struct {
	DataID string `json:"dataId"`
	Group  string `json:"group"`
	Tenant string `json:"tenant"`
}

func (key nacosKey) key() Key {
	ns, group := key.Tenant, key.Group
	if ns == "" {
		ns = "public"
	}
	if group == "" {
		group = "DEFAULT_GROUP"
	}
	return Key{Namespace: ns, Group: group, DataID: key.DataID}
}
func (g *nacosGateway) authorize(v identity, key nacosKey) error {
	k := key.key()
	if !k.Valid() {
		return invalid("invalid namespace, group or dataId")
	}
	if !v.Allows(k.Namespace) {
		return forbidden
	}
	n, e := g.s.spaceInfo(k.Namespace)
	if e != nil || n.Archived {
		return forbidden
	}
	return g.s.allowSDKRead(v, k)
}

type wireDigest struct {
	once sync.Once
	md5  string
}

func nacosMD5(v *Snapshot) string {
	if v == nil || v.Deleted {
		return ""
	}
	d := v.wireDigest
	if d == nil {
		d = new(wireDigest)
	}
	d.once.Do(func() {
		sum := md5.Sum([]byte(v.Content))
		d.md5 = hex.EncodeToString(sum[:])
	})
	return d.md5
}
func nacosFormat(format string) (string, error) {
	switch strings.ToLower(format) {
	case "", "text", "txt":
		return "text", nil
	case "yaml", "yml":
		return "yaml", nil
	case "json", "properties", "toml":
		return strings.ToLower(format), nil
	case "html", "xml":
		return "text", nil
	default:
		return "", nacosUnsupported
	}
}

// Reject targeted operations rather than applying them to the full release.
func specialConfigParam(name string) bool {
	switch strings.ToLower(name) {
	case "tag", "betaips", "beta-ips", "encrypteddatakey", "encrypted-data-key", "grayname", "gray-name", "grayrule", "gray-rule", "search", "config_tags", "configtags":
		return true
	}
	return false
}

type nacosMutation struct {
	nacosKey
	content     *string
	format, cas string
	remove      bool
}

func (g *nacosGateway) mutate(ctx context.Context, v identity, in nacosMutation) error {
	if !g.writes || !v.CanPublish() || v.hash == "" || v.mustChange {
		return forbidden
	}
	if err := g.authorize(v, in.nacosKey); err != nil {
		return err
	}
	select {
	case g.writers <- struct{}{}:
		defer func() { <-g.writers }()
	default:
		return nacosBusy
	}
	k := in.key()
	var version uint64
	old := g.s.get(k)
	if old != nil {
		version = old.Version
	}
	// Pin the version too: a concurrent Vela update, including an ABA change,
	// cannot slip between the legacy MD5 comparison and the transactional CAS.
	if in.cas != "" && !strings.EqualFold(in.cas, nacosMD5(old)) {
		return conflict
	}
	c := Change{Expected: &version, Note: "Nacos SDK"}
	op := "publish"
	if in.remove {
		op = "delete"
	} else {
		if in.content == nil || len(*in.content) > client.MaxContent {
			return invalid("invalid content")
		}
		format, e := nacosFormat(in.format)
		if e != nil {
			return e
		}
		if in.format == "" && old != nil {
			format = old.Format
		}
		c.Format, c.Content = format, in.content
	}
	_, e := g.s.change(k, op, v.Name, c, g.s.sessionGuard(ctx, v))
	if e == nil {
		g.commits.Add(1)
	}
	return e
}
func nacosFailure(e error) (int, string) {
	var bad invalid
	switch {
	case errors.Is(e, forbidden), errors.Is(e, badCredentials):
		return 403, "invalid credential or insufficient permission"
	case errors.Is(e, approvalNeeded):
		return 403, "approval required; submit in Vela"
	case errors.Is(e, missing):
		return 404, "config data not exist"
	case errors.Is(e, conflict), errors.Is(e, grayActive):
		return 409, "configuration conflict"
	case errors.Is(e, nacosBusy):
		return 429, "busy"
	case errors.As(e, &bad):
		return 400, "invalid or unsupported configuration request"
	default:
		return 503, "service unavailable"
	}
}
