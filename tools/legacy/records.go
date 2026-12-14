package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)
var tokenHash = regexp.MustCompile(`^[a-f0-9]{64}$`)
var tokenName = regexp.MustCompile(`^[\pL\p{Nd}_.@-]{1,64}$`)

func num(n uint64) []byte { return binary.BigEndian.AppendUint64(nil, n) }

func (s source) open(bucket string, id, raw []byte) ([]byte, error) {
	n := s.seal.NonceSize()
	if len(raw) < n || len(raw) > 8<<20 {
		return nil, errSource
	}
	return s.seal.Open(nil, raw[:n], raw[n:], append([]byte(bucket), id...))
}

func (s source) spaces() error {
	active, details := s.bucket("spaces"), s.bucket("space-details")
	if active.Get([]byte("public")) == nil {
		return errSource
	}
	if err := active.ForEach(func(id, name []byte) error {
		if !identifier.Match(id) || !utf8.Valid(name) || strings.TrimSpace(string(name)) == "" {
			return errSource
		}
		if details.Get(id) == nil {
			// v1 creates public without a detail row and upgrades it lazily.
			return s.row('s', id, name)
		}
		return nil
	}); err != nil {
		return err
	}
	return details.ForEach(func(id, raw []byte) error {
		var n struct {
			ID, Name   string
			Version    uint64
			Archived   bool
			ArchivedAt *time.Time
		}
		name := active.Get(id)
		if !utf8.Valid(raw) || json.Unmarshal(raw, &n) != nil || n.ID != string(id) || !identifier.Match(id) || n.Version == 0 ||
			n.Archived != (n.ArchivedAt != nil) || n.Archived != (name == nil) || !n.Archived && n.Name != string(name) {
			return errSource
		}
		return s.row('S', id, raw)
	})
}

// These projections only check the v1 indexes. Keep the original JSON and
// authenticated ciphertext, including fields not needed by the exporter.
type revision struct {
	Namespace, Group, DataID string
	Version, Seq             uint64
	Deleted                  bool
	Size                     int
	Hash                     string
}

func (r revision) key() string { return r.Namespace + "/" + r.Group + "/" + r.DataID }
func (r revision) ref() []byte { return binary.BigEndian.AppendUint64([]byte(r.key()+"/"), r.Version) }
func (r revision) matches(body []byte) bool {
	return len(body) <= 1<<20 && len(body) == r.Size && utf8.Valid(body) && fmt.Sprintf("%x", sha256.Sum256(body)) == r.Hash
}

func (s source) history() error {
	audit, bodies, heads := s.bucket("audit"), s.bucket("bodies"), s.bucket("heads")
	total := audit.Sequence()
	if uint64(audit.Stats().KeyN) != total || uint64(bodies.Stats().KeyN) != total {
		return errSource
	}
	// The binary version suffix sorts numerically within each key. A key
	// transition must immediately follow its one and only indexed head.
	var prev string
	var count, version, seq uint64
	var headCount int
	atHead := true
	err := s.bucket("revisions").ForEach(func(id, meta []byte) error {
		var m revision
		if !utf8.Valid(meta) || json.Unmarshal(meta, &m) != nil || !bytes.Equal(m.ref(), id) ||
			!identifier.MatchString(m.Namespace) || !identifier.MatchString(m.Group) || !identifier.MatchString(m.DataID) {
			return errSource
		}
		k := m.key()
		newKey := prev != k
		if newKey != atHead {
			return errSource
		}
		if newKey {
			prev, version, seq = k, 0, 0
		}
		if m.Version != version+1 || m.Seq <= seq || m.Seq > total || !bytes.Equal(audit.Get(num(m.Seq)), id) {
			return errSource
		}
		version, seq = m.Version, m.Seq
		raw := bodies.Get(id)
		plain, err := s.open("bodies", id, raw)
		if err != nil || !m.matches(plain) || m.Deleted && len(plain) != 0 {
			return errSource
		}
		count++
		atHead = bytes.Equal(heads.Get([]byte(k)), id)
		if atHead {
			headCount++
			ns := []byte(m.Namespace)
			if s.bucket("spaces").Get(ns) == nil && (!m.Deleted || s.bucket("space-details").Get(ns) == nil) {
				return errSource
			}
			if m.Deleted && s.bucket("gray").Get([]byte(k)) != nil {
				return errSource
			}
			return s.row('R', meta, raw)
		}
		return s.row('r', meta, raw)
	})
	if err != nil {
		return err
	}
	if !atHead || count != total || heads.Stats().KeyN != headCount {
		return errSource
	}
	return nil
}

func (s source) releases() error {
	if err := s.bucket("gray").ForEach(func(k, raw []byte) error {
		var g struct {
			Candidate struct {
				revision
				Content string
			}
			Revision uint64
		}
		plain, err := s.open("gray", k, raw)
		c := &g.Candidate
		if err != nil || json.Unmarshal(plain, &g) != nil || g.Revision == 0 || c.Deleted || !c.matches([]byte(c.Content)) || c.key() != string(k) || !bytes.Equal(s.bucket("heads").Get(k), c.ref()) {
			return errSource
		}
		return s.row('G', k, raw)
	}); err != nil {
		return err
	}
	b := s.bucket("proposals")
	if uint64(b.Stats().KeyN) != b.Sequence() {
		return errSource
	}
	var seq uint64
	return b.ForEach(func(id, raw []byte) error {
		seq++
		var p struct{ ID string }
		plain, err := s.open("proposals", id, raw)
		if err != nil || json.Unmarshal(plain, &p) != nil || p.ID != string(id) || p.ID != fmt.Sprintf("%016x", seq) {
			return errSource
		}
		return s.row('P', id, raw)
	})
}

func (s source) events() error {
	b := s.bucket("events")
	if uint64(b.Stats().KeyN) != b.Sequence() {
		return errSource
	}
	var seq uint64
	return b.ForEach(func(id, raw []byte) error {
		seq++
		var e struct{ ID uint64 }
		if !utf8.Valid(raw) || json.Unmarshal(raw, &e) != nil || e.ID != seq || !bytes.Equal(id, num(seq)) {
			return errSource
		}
		return s.row('E', id, raw)
	})
}

func (s source) access() error {
	b := s.bucket("access")
	return b.ForEach(func(k, v []byte) error {
		prefix, value, _ := strings.Cut(string(k), "/")
		switch prefix {
		case "name": // Reserved forever, even after the token was revoked.
			if !bytes.Equal(v, []byte{1}) || !tokenName.MatchString(value) || strings.ToLower(value) != value {
				return errSource
			}
			return s.row('N', []byte(value), nil)
		case "id":
			var token struct{ ID string }
			if !identifier.MatchString(value) || !bytes.HasPrefix(v, []byte("token/")) || json.Unmarshal(b.Get(v), &token) != nil || token.ID != value {
				return errSource
			}
			return nil
		case "token":
			var token struct {
				ID, Name string
				Spaces   []string
			}
			if !tokenHash.MatchString(value) || !utf8.Valid(v) || json.Unmarshal(v, &token) != nil ||
				!bytes.Equal(b.Get([]byte("id/"+token.ID)), k) || b.Get([]byte("name/"+strings.ToLower(token.Name))) == nil {
				return errSource
			}
			// Archived grants remain dormant. A missing namespace could turn
			// into a new grant if someone creates that ID after migration.
			for _, ns := range token.Spaces {
				if s.bucket("spaces").Get([]byte(ns)) == nil && s.bucket("space-details").Get([]byte(ns)) == nil {
					return errSource
				}
			}
			return s.row('T', []byte(value), v)
		default:
			return errSource
		}
	})
}
