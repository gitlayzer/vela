package main

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gitlayzer/vela/client"
)

const (
	nacosConfigs  = "/v1/cs/configs"
	nacosListener = nacosConfigs + "/listener"
)

func (g *nacosGateway) httpHandler() http.Handler {
	return http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if err := g.serveSDK(w, r); err != nil {
			code, message := nacosFailure(err)
			if errors.Is(err, conflict) {
				message = "false"
			}
			w.WriteHeader(code)
			_, _ = io.WriteString(w, message)
		}
	}))
}

// Legacy clients split form parameters across the URL and body, including
// username in the query. Do not log request targets or parser errors here.
func sdkForm(w http.ResponseWriter, r *http.Request, limit int64) (url.Values, error) {
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil || len(r.URL.RawQuery) > 64<<10 {
		return nil, nacosUnsupported
	}
	if r.Body != nil && r.ContentLength != 0 {
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if media != "application/x-www-form-urlencoded" && media != "" && media != "text/plain" {
			return nil, nacosUnsupported
		}
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if e != nil {
			return nil, nacosUnsupported
		}
		encoded := string(b)
		if strings.Count(encoded, "&") >= 80 {
			return nil, nacosUnsupported
		}
		body, e := url.ParseQuery(encoded)
		if e != nil {
			return nil, nacosUnsupported
		}
		for k, vs := range body {
			q[k] = append(q[k], vs...)
		}
	}
	if len(q) > 80 {
		return nil, nacosUnsupported
	}
	for _, vs := range q {
		if len(vs) != 1 || !utf8.ValidString(vs[0]) {
			return nil, nacosUnsupported
		}
	}
	return q, nil
}
func sdkHeaders(headers ...map[string]string) (string, error) {
	var value string
	for _, h := range headers {
		for k, v := range h {
			switch strings.ToLower(k) {
			case "accesstoken", "access-token":
			case "authorization":
				if !strings.HasPrefix(v, "Bearer ") {
					return "", forbidden
				}
				v = v[7:]
			default:
				continue
			}
			if value != "" && value != v {
				return "", forbidden
			}
			value = v
		}
	}
	return value, nil
}
func formToken(r *http.Request, q url.Values) (string, error) {
	h := map[string]string{}
	for _, key := range []string{"accessToken", "access-token", "Authorization"} {
		if len(r.Header.Values(key)) > 1 {
			return "", forbidden
		}
		if val := r.Header.Get(key); val != "" {
			h[key] = val
		}
	}
	if q.Has("accessToken") {
		return sdkHeaders(h, map[string]string{"accessToken": q.Get("accessToken")})
	}
	return sdkHeaders(h)
}
func (g *nacosGateway) serveSDK(w http.ResponseWriter, r *http.Request) error {
	if !g.s.ready() {
		return offline
	}
	if r.URL.RawPath != "" {
		return nacosUnsupported
	}
	r = r.WithContext(withLoginOrigin(r, "Nacos"))
	path := strings.TrimPrefix(r.URL.Path, "/nacos/")
	if path != r.URL.Path {
		path = "/" + path
	}
	switch path {
	case "/v1/auth/login", "/v1/auth/users/login", "/v3/auth/user/login", "/v3/auth/users/login":
		if r.Method != "POST" {
			return nacosUnsupported
		}
		q, e := sdkForm(w, r, 16<<10)
		if e != nil {
			return e
		}
		grant, e := g.login(r.Context(), q.Get("username"), q.Get("password"))
		if e != nil {
			return e
		}
		ttl := grant.expires - time.Now().Unix()
		if ttl <= 0 {
			return forbidden
		}
		respond(w, 200, map[string]any{"accessToken": g.ticket(grant), "tokenTtl": ttl, "globalAdmin": false, "username": q.Get("username")})
		return nil
	case "/v1/console/health/readiness", "/v1/console/health/liveness", "/v1/cs/health":
		if r.Method != "GET" {
			return nacosUnsupported
		}
		_, _ = io.WriteString(w, "ok")
		return nil
	case nacosConfigs, nacosListener, "/v2/cs/config", "/v3/client/cs/config":
	default:
		http.NotFound(w, r)
		return nil
	}
	q, e := sdkForm(w, r, 3*client.MaxContent+65536)
	if e != nil {
		return e
	}
	grant, v, e := g.httpIdentity(r, q)
	if e != nil {
		return e
	}
	if path == nacosListener {
		return g.listenHTTP(w, r, q, grant, v)
	}
	tenant := q.Get("tenant")
	if q.Has("namespaceId") {
		if tenant != "" && tenant != q.Get("namespaceId") {
			return nacosUnsupported
		}
		tenant = q.Get("namespaceId")
	}
	key := nacosKey{q.Get("dataId"), q.Get("group"), tenant}
	if e = g.authorize(v, key); e != nil {
		return e
	}
	for _, fields := range []map[string][]string{q, r.Header} {
		for name, values := range fields {
			if specialConfigParam(name) && strings.Join(values, "") != "" {
				return nacosUnsupported
			}
		}
	}
	if path == "/v3/client/cs/config" && r.Method != "GET" {
		return nacosUnsupported
	}
	var result any
	switch r.Method {
	case "GET":
		snap := g.s.get(key.key())
		if snap == nil || snap.Deleted {
			return missing
		}
		checksum := nacosMD5(snap)
		w.Header().Set("Content-MD5", checksum)
		w.Header().Set("configType", snap.Format)
		w.Header().Set("Last-Modified", snap.Updated.UTC().Format(http.TimeFormat))
		if path == nacosConfigs {
			_, _ = io.WriteString(w, snap.Content)
			return nil
		}
		result = map[string]any{"dataId": key.DataID, "group": key.key().Group, "namespaceId": tenant, "tenant": tenant, "content": snap.Content, "type": snap.Format, "md5": checksum, "lastModified": snap.Updated.UnixMilli()}
	case "POST", "DELETE":
		mut := nacosMutation{nacosKey: key, format: q.Get("type"), remove: r.Method == "DELETE", cas: q.Get("casMd5")}
		if len(r.Header.Values("Cas-Md5")) > 1 {
			return nacosUnsupported
		}
		if val := r.Header.Get("Cas-Md5"); val != "" {
			if mut.cas != "" && mut.cas != val {
				return nacosUnsupported
			}
			mut.cas = val
		}
		if q.Has("content") {
			body := q.Get("content")
			mut.content = &body
		}
		if e = g.mutate(r.Context(), v, mut); e != nil {
			return e
		}
		if path == nacosConfigs {
			_, _ = io.WriteString(w, "true")
			return nil
		}
		result = true
	default:
		return nacosUnsupported
	}
	respond(w, 200, map[string]any{"code": 0, "message": "success", "data": result})
	return nil
}

func parseProbes(s string) ([]nacosListen, error) {
	if s == "" || strings.Count(s, "\x01") > nacosBatchLimit {
		return nil, nacosUnsupported
	}
	var batch []nacosListen
	for item := range strings.SplitSeq(strings.TrimSuffix(s, "\x01"), "\x01") {
		fields := strings.SplitN(item, "\x02", 5)
		if len(fields) != 3 && len(fields) != 4 {
			return nil, nacosUnsupported
		}
		it := nacosListen{nacosKey: nacosKey{DataID: fields[0], Group: fields[1]}, MD5: fields[2]}
		if len(fields) == 4 {
			it.Tenant = fields[3]
		}
		batch = append(batch, it)
	}
	return batch, nil
}
func (g *nacosGateway) listenHTTP(w http.ResponseWriter, r *http.Request, q url.Values, grant nacosGrant, v identity) error {
	if r.Method != "POST" {
		return nacosUnsupported
	}
	batch, e := parseProbes(q.Get("Listening-Configs"))
	if e != nil {
		return e
	}
	var wait time.Duration
	if raw := r.Header.Get("Long-Pulling-Timeout"); raw != "" && !strings.EqualFold(r.Header.Get("Long-Pulling-Timeout-No-Hangup"), "true") {
		ms, e := strconv.ParseUint(raw, 10, 32)
		if e != nil {
			return nacosUnsupported
		}
		wait = time.Duration(min(ms, 30000)) * time.Millisecond
		if wait > time.Second {
			wait -= 500 * time.Millisecond
		}
	}
	changed, e := g.poll(r.Context(), grant, v, batch, wait)
	if e != nil {
		return e
	}
	var b strings.Builder
	for _, k := range changed {
		b.WriteString(k.DataID + "\x02" + k.Group)
		if k.Tenant != "" {
			b.WriteString("\x02" + k.Tenant)
		}
		b.WriteByte(1)
	}
	if _, err := io.WriteString(w, url.QueryEscape(b.String())); err == nil {
		g.notifications.Add(int64(len(changed)))
	}
	return nil
}
