package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// MaxWatchKeys is the maximum number of distinct keys on one WatchMany stream.
const MaxWatchKeys = 128

// Watch delivers the initial state, then updates, serially. Intermediate versions can
// coalesce. Transport failures retry with jitter. Callback errors and auth failures stop.
func (c Client) Watch(ctx context.Context, k Key, apply func(Value) error) error {
	if !k.Valid() || apply == nil {
		return errors.New("vela: invalid watch")
	}
	w := watcher{client: c, keys: []Key{k}, path: "/v1/configs/" + k.String() + "/watch",
		apply: func(_ Key, v Value) error { return apply(v) }}
	return w.run(ctx)
}

// WatchMany watches 1..MaxWatchKeys distinct keys on a single SSE stream.
// Callbacks are serial across keys. Each key has its own ETag and initial state.
// Cancel ctx or return an error from apply to stop the whole subscription.
func (c Client) WatchMany(ctx context.Context, keys []Key, apply func(Key, Value) error) error {
	if len(keys) == 0 || len(keys) > MaxWatchKeys || apply == nil {
		return errors.New("vela: invalid watch")
	}
	names := make(map[string]Key, len(keys))
	q := url.Values{}
	for _, k := range keys {
		if !k.Valid() {
			return errors.New("vela: invalid key")
		}
		name := k.String()
		if _, found := names[name]; found {
			return errors.New("vela: duplicate key")
		}
		names[name] = k
		q.Add("key", name)
	}
	w := watcher{client: c, keys: slices.Clone(keys), names: names, path: "/v1/watch?" + q.Encode(), apply: apply}
	return w.run(ctx)
}

// A burst of SSE hints must not create one fresh TCP dial per watcher. Share
// a short-lived start/fetch budget per origin. Established streams, user
// callbacks and unrelated origins never hold or compete for these slots.
type originBudget struct {
	slots chan struct{}
	refs  int
}

var budgets = struct {
	sync.Mutex
	byOrigin map[string]*originBudget
}{byOrigin: make(map[string]*originBudget)}

func borrowBudget(origin string) (*originBudget, func()) {
	budgets.Lock()
	defer budgets.Unlock()
	b := budgets.byOrigin[origin]
	if b == nil {
		b = &originBudget{slots: make(chan struct{}, 64)}
		budgets.byOrigin[origin] = b
	}
	b.refs++
	return b, func() {
		budgets.Lock()
		defer budgets.Unlock()
		b.refs--
		if b.refs == 0 {
			delete(budgets.byOrigin, origin)
		}
	}
}
func (b *originBudget) acquire(ctx context.Context) error {
	select {
	case b.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (b *originBudget) release() { <-b.slots }

type watcher struct {
	client     Client
	budget     *originBudget
	keys       []Key
	names      map[string]Key // nil for the original single-key endpoint
	path       string
	apply      func(Key, Value) error
	tags       map[Key]string
	cache      *snapshotStore
	generation int64
}

func (w *watcher) run(ctx context.Context) error {
	base, err := url.Parse(w.client.BaseURL)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") || base.RawQuery != "" || base.Fragment != "" {
		return errors.New("vela: invalid base URL")
	}
	if w.client.Snapshots != nil {
		w.cache, err = newSnapshotStore(w.client)
		if err != nil {
			return err
		}
	}
	budget, leave := borrowBudget(strings.ToLower(base.Scheme + "://" + base.Host))
	defer leave()
	w.budget = budget
	w.tags = make(map[Key]string, len(w.keys))
	const initial = 250 * time.Millisecond
	delay := initial
	for ctx.Err() == nil {
		start := time.Now()
		if err := w.stream(ctx); err != nil {
			return err
		}
		// An upstream repeatedly closing after the initial frames must still
		// back off. Only a sustained connection resets the delay.
		if time.Since(start) >= 15*time.Second {
			delay = initial
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay/2 + rand.N(delay)):
		}
		delay = min(10*time.Second, delay*2)
	}
	return ctx.Err()
}

// stream returns nil to reconnect. Keep callback errors separate from transport
// errors, even when the callback itself returns a retryable HTTP status.
func (w *watcher) stream(ctx context.Context) error {
	sub, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := w.budget.acquire(ctx); err != nil {
		return err
	}
	const timeout = 45 * time.Second
	idle := time.AfterFunc(timeout, cancel)
	defer idle.Stop()
	res, err := w.client.request(sub, w.path, "", true, w.generation)
	w.budget.release()
	if err != nil {
		return w.unavailable(ctx, w.keys, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return w.unavailable(ctx, w.keys, StatusError(res.StatusCode))
	}
	scan := bufio.NewScanner(res.Body)
	scan.Buffer(make([]byte, 4096), 4096)
	// A disconnect may split a JSON hint. Discard the unterminated line and
	// recover it from the next subscription's complete initial frames.
	scan.Split(func(data []byte, _ bool) (int, []byte, error) { return bufio.ScanLines(data, false) })
	for scan.Scan() {
		line := scan.Text()
		keys := w.keys
		switch {
		case strings.HasPrefix(line, ": ping"):
			// A missed hint is repaired by the next conditional sweep.
		case strings.HasPrefix(line, "data:"):
			var hint struct {
				Key        string `json:"key"`
				Generation int64  `json:"generation"`
			}
			if json.Unmarshal([]byte(line[5:]), &hint) != nil || hint.Generation < 0 {
				return errors.New("vela: invalid watch event")
			}
			if w.names != nil {
				if hint.Key == "" {
					return errors.New("vela: invalid watch event")
				}
				k, ok := w.names[hint.Key]
				if !ok {
					continue // Never use a server-supplied key as a request path.
				}
				keys = []Key{k}
			}
			w.generation = max(w.generation, hint.Generation)
		default:
			continue
		}
		// Each GET has its own deadline. Don't count time spent applying
		// updates or sweeping a large subscription as a silent connection.
		if !idle.Stop() {
			break
		}
		for _, k := range keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := w.budget.acquire(ctx); err != nil {
				return err
			}
			v, changed, err := w.client.get(sub, k, w.tags[k], &w.generation)
			w.budget.release()
			if err != nil {
				if err := w.unavailable(ctx, []Key{k}, err); err != nil {
					return err
				}
				if w.names == nil {
					return nil
				}
				continue // Retry this key on the next hint or ping without starving peers.
			}
			if !changed && w.tags[k] == "" {
				return errors.New("vela: unexpected 304 without an ETag")
			}
			if changed {
				if err := w.deliver(k, v); err != nil {
					return err
				}
			}
		}
		idle.Reset(timeout)
	}
	if errors.Is(scan.Err(), bufio.ErrTooLong) {
		return errors.New("vela: watch line too large")
	}
	return w.unavailable(ctx, w.keys, scan.Err())
}

func (w *watcher) unavailable(ctx context.Context, keys []Key, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var status StatusError
	if errors.As(err, &status) && status < 500 && status != 429 || err == errMetadata || err == errTooLarge {
		return err
	}
	if w.cache == nil {
		return nil
	}
	for _, k := range keys {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if w.tags[k] != "" {
			continue // Never roll back an already delivered state during reconnect.
		}
		if v, ok := w.cache.load(k); ok {
			if err := w.deliver(k, v); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *watcher) deliver(k Key, v Value) error {
	persist := w.cache != nil && v.CachedAt.IsZero()
	accepted := v
	if persist {
		accepted.Content = bytes.Clone(v.Content) // apply owns its slice
		accepted.CachedAt = time.Now().UTC()
	}
	if err := w.apply(k, v); err != nil {
		return err
	}
	w.tags[k] = v.ETag
	if persist {
		return w.cache.save(k, accepted)
	}
	return nil
}
