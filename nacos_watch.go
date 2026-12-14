package main

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Fan many keys into one wake per listener, never queue configuration bodies.
// signal is called with hub.mu held: no IO, no wait on a consumer or key lock.
type changeSet struct {
	mu      sync.Mutex
	pending map[Key]struct{}
	wake    chan struct{}
}

func newChangeSet() *changeSet { return &changeSet{wake: make(chan struct{}, 1)} }
func (c *changeSet) signal(k Key) {
	c.mu.Lock()
	if c.pending == nil {
		c.pending = make(map[Key]struct{})
	}
	c.pending[k] = struct{}{}
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}
func (c *changeSet) drain() map[Key]struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := c.pending
	c.pending = nil
	return keys
}
func (c *changeSet) forget(k Key) { c.mu.Lock(); delete(c.pending, k); c.mu.Unlock() }

type nacosListen struct {
	nacosKey
	MD5 string `json:"md5"`
}

func (g *nacosGateway) checkBatch(v identity, batch []nacosListen) error {
	if len(batch) == 0 || len(batch) > nacosBatchLimit {
		return invalid("invalid listen batch size")
	}
	seen := make(map[Key]bool, len(batch))
	for _, item := range batch {
		if e := g.authorize(v, item.nacosKey); e != nil {
			return e
		}
		k := item.key()
		if seen[k] || len(item.MD5) > 64 {
			return invalid("invalid listen batch")
		}
		seen[k] = true
	}
	return nil
}
func (g *nacosGateway) changed(batch []nacosListen) []nacosKey {
	out := make([]nacosKey, 0)
	for _, item := range batch {
		if !strings.EqualFold(item.MD5, nacosMD5(g.s.get(item.key()))) {
			out = append(out, item.nacosKey)
		}
	}
	return out
}
func (g *nacosGateway) poll(ctx context.Context, grant nacosGrant, v identity, batch []nacosListen, wait time.Duration) ([]nacosKey, error) {
	if e := g.checkBatch(v, batch); e != nil {
		return nil, e
	}
	if wait <= 0 {
		return g.changed(batch), nil
	}
	if !reserve(&g.streams, 1, g.limit) {
		return nil, nacosBusy
	}
	defer g.streams.Add(-1)
	n := int64(len(batch))
	if !reserve(&g.subscriptions, n, nacosSubscriptionLimit) {
		return nil, nacosBusy
	}
	defer g.subscriptions.Add(-n)
	// Subscribe before comparing. A publish between comparison and sleep must wake us.
	c := newChangeSet()
	for _, item := range batch {
		leave := g.s.hub.observe(item.key(), c)
		defer leave()
	}
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	for {
		changed := g.changed(batch)
		if len(changed) != 0 {
			return changed, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout.C:
			_, err := g.resolve(ctx, grant)
			return nil, err
		case <-c.wake:
			c.drain()
			current, e := g.resolve(ctx, grant)
			if e != nil {
				return nil, e
			}
			if e = g.checkBatch(current, batch); e != nil {
				return nil, e
			}
		}
	}
}
