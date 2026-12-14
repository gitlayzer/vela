package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/gitlayzer/vela/client"
)

// Reject the entire subscription on a bad query. URL.Query silently drops
// malformed parameters, which could otherwise leave a partial subscription.
func watchKeys(raw string) ([]Key, bool) {
	if len(raw) > 64<<10 || strings.Count(raw, "&") >= client.MaxWatchKeys {
		return nil, false
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q) != 1 || len(q["key"]) == 0 {
		return nil, false
	}
	keys := make([]Key, 0, len(q["key"]))
	seen := make(map[Key]bool, cap(keys))
	for _, name := range q["key"] {
		ns, rest, _ := strings.Cut(name, "/")
		group, id, _ := strings.Cut(rest, "/")
		k := Key{Namespace: ns, Group: group, DataID: id}
		if !k.Valid() || seen[k] {
			return nil, false
		}
		seen[k] = true
		keys = append(keys, k)
	}
	return keys, true
}

func (a *api) watchMany(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	keys, ok := watchKeys(r.URL.RawQuery)
	if !ok {
		fail(w, http.StatusBadRequest, "请提供 1 至 128 个不重复的 key，格式为 namespace/group/dataId")
		return
	}
	n := a.active.Add(1)
	defer a.active.Add(-1)
	if n > a.opts.maxStreams {
		a.busy(w)
		return
	}

	ctx := r.Context()
	instance := r.Header.Get("X-Vela-Instance")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	send := func(frame string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(w, frame); err != nil || rc.Flush() != nil {
			return false
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return true
	}

	// One select per stream. A slow socket retains at most one generation
	// per key, without a queue of changes or a goroutine per subscription.
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	cases := make([]reflect.SelectCase, 2+len(keys))
	cases[0] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(ctx.Done())}
	cases[1] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(ping.C)}
	last := make([]*Snapshot, len(keys))
	sample := func(i int, initial bool) string {
		k := keys[i]
		// Arm the next wake before sampling so a concurrent change cannot be lost.
		cases[i+2] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(a.store.hub.next(k))}
		s, generation := a.store.effectiveAt(k, instance)
		if !initial && s == last[i] {
			return ""
		}
		last[i] = s
		var version uint64
		if s != nil {
			version = s.Version
		}
		return fmt.Sprintf("data: {\"key\":%q,\"version\":%d,\"deleted\":%t,\"generation\":%d}\n\n", k.String(), version, s == nil || s.Deleted, generation)
	}
	var initial strings.Builder
	for i, k := range keys {
		leave := a.store.hub.join(k)
		defer leave()
		initial.WriteString(sample(i, true))
	}
	if !send(initial.String()) {
		return
	}
	for ctx.Err() == nil {
		chosen, _, _ := reflect.Select(cases)
		switch chosen {
		case 0:
			return
		case 1:
			if !a.store.ready() || !send(": ping\n\n") {
				return
			}
		default:
			if frame := sample(chosen-2, false); frame != "" && !send(frame) {
				return
			}
		}
	}
}
