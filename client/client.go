// Package client reads Vela configurations and watches their latest state.
package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const MaxContent = 1 << 20

var nameRE = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)

func ValidName(s string) bool { return nameRE.MatchString(s) }

type Key struct {
	Namespace string `json:"namespace"`
	Group     string `json:"group"`
	DataID    string `json:"dataId"`
}

func (k Key) Valid() bool    { return ValidName(k.Namespace) && ValidName(k.Group) && ValidName(k.DataID) }
func (k Key) String() string { return k.Namespace + "/" + k.Group + "/" + k.DataID }

type Client struct {
	BaseURL string
	Token   string
	// HTTP may customize TLS and connection pooling. Leave Timeout at zero for SSE.
	HTTP *http.Client
	// Instance is sent as X-Vela-Instance on both reads and subscriptions.
	Instance string
	// Snapshots opts Watch and WatchMany into encrypted last-good storage.
	// Get always consults the server and never reads or writes snapshots.
	Snapshots *SnapshotCache
}

type Value struct {
	Content []byte
	Version uint64 // 0 means never published; a deletion has a nonzero version
	ETag    string
	Deleted bool
	// CachedAt is nonzero only for a last-good value delivered during an outage.
	CachedAt time.Time
}

type StatusError int

func (e StatusError) Error() string { return fmt.Sprintf("vela: HTTP %d", int(e)) }

func (c Client) request(ctx context.Context, path, tag string, stream bool, minimum int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(c.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.Instance != "" {
		req.Header.Set("X-Vela-Instance", c.Instance)
	}
	if minimum > 0 {
		req.Header.Set("X-Vela-Min-Generation", strconv.FormatInt(minimum, 10))
	}
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if tag != "" {
		req.Header.Set("If-None-Match", tag)
	}
	h := c.HTTP
	if h == nil {
		h = http.DefaultClient
	}
	// A redirect can silently substitute a different key's content, or send
	// the instance and credentials outside the configured scope. Do not
	// follow it by default. A custom HTTP client may supply its own policy.
	if h.CheckRedirect == nil {
		local := *h
		local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		h = &local
	}
	return h.Do(req)
}

// Get returns changed=false on HTTP 304. A missing or deleted key is a state, not a network error.
func (c Client) Get(ctx context.Context, k Key, etag string) (Value, bool, error) {
	return c.get(ctx, k, etag, new(int64))
}
func (c Client) get(ctx context.Context, k Key, etag string, generation *int64) (Value, bool, error) {
	if !k.Valid() {
		return Value{}, false, errors.New("vela: invalid key")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := c.request(ctx, "/v1/configs/"+k.String(), etag, false, *generation)
	if err != nil {
		return Value{}, false, err
	}
	defer res.Body.Close()
	if raw := res.Header.Get("X-Vela-Generation"); raw != "" {
		n, e := strconv.ParseInt(raw, 10, 64)
		if e != nil || n < 0 {
			return Value{}, false, errMetadata
		}
		if n < *generation {
			return Value{}, false, StatusError(503)
		}
		*generation = n
	}
	switch res.StatusCode {
	case http.StatusNotModified:
		return Value{}, false, nil
	case 200, 404:
	default:
		return Value{}, false, StatusError(res.StatusCode)
	}
	v, err := strconv.ParseUint(res.Header.Get("X-Vela-Version"), 10, 64)
	tag := res.Header.Get("ETag")
	if err != nil || tag == "" || len(tag) > 1024 {
		return Value{}, false, errMetadata
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, MaxContent+1))
	if err != nil {
		return Value{}, false, err
	}
	if len(b) > MaxContent {
		return Value{}, false, errTooLarge
	}
	if res.StatusCode == 404 {
		b = nil
	}
	if tag == etag {
		return Value{}, false, nil
	}
	return Value{Content: b, Version: v, ETag: tag, Deleted: res.StatusCode == 404}, true, nil
}

var (
	errMetadata = errors.New("vela: missing version or ETag")
	errTooLarge = errors.New("vela: content too large")
)
