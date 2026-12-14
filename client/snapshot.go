package client

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SnapshotCache enables offline startup for Watch and WatchMany. All fields
// are required. Only successfully applied remote states are saved, including
// deletions. Cached values pass through the same application callback.
// Use a private directory and a separate scope per application and principal,
// particularly when HTTP supplies credentials outside Client.Token.
type SnapshotCache struct {
	Dir    string
	Scope  string
	Key    []byte // 32 random bytes supplied by the application, kept outside Dir
	MaxAge time.Duration
}

type snapshotStore struct {
	dir    string
	maxAge time.Duration
	aead   cipher.AEAD
	scope  []byte
}

func newSnapshotStore(c Client) (*snapshotStore, error) {
	s := c.Snapshots
	if strings.TrimSpace(s.Dir) == "" || strings.TrimSpace(s.Scope) == "" || len(s.Key) != 32 || s.MaxAge <= 0 {
		return nil, errors.New("vela: snapshots require a private directory, scope, 32-byte key and positive max age")
	}
	// Length-prefix the identity components. Neither the token nor a reusable
	// unkeyed fingerprint of it belongs in a filename or a snapshot.
	mac := hmac.New(sha256.New, s.Key)
	mac.Write([]byte("vela-snapshots-v1"))
	for _, field := range []string{s.Scope, strings.TrimRight(c.BaseURL, "/"), c.Token, c.Instance} {
		fmt.Fprintf(mac, "%d:%s", len(field), field)
	}
	scope := mac.Sum(nil)
	mac.Reset()
	mac.Write([]byte("vela-encryption-v1"))
	mac.Write(scope)
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &snapshotStore{dir: s.Dir, maxAge: s.MaxAge, aead: aead, scope: scope}, nil
}

func (s *snapshotStore) location(k Key) (string, []byte) {
	mac := hmac.New(sha256.New, s.scope)
	mac.Write([]byte(k.String()))
	id := mac.Sum(nil)
	return filepath.Join(s.dir, hex.EncodeToString(id)+".vela"), id
}

// JSON encodes byte slices as base64. Bound reads even if a file is replaced.
const maxSnapshotSize = 2 * MaxContent

func (s *snapshotStore) load(k Key) (Value, bool) {
	path, id := s.location(k)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSnapshotSize {
		return Value{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return Value{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSnapshotSize+1))
	if err != nil || len(data) > maxSnapshotSize {
		return Value{}, false
	}
	plain, err := s.aead.Open(nil, nil, data, id)
	var v Value
	if err != nil || json.Unmarshal(plain, &v) != nil || v.ETag == "" || len(v.Content) > MaxContent {
		return Value{}, false
	}
	age := time.Since(v.CachedAt)
	if v.CachedAt.IsZero() || age < 0 || age > s.maxAge {
		return Value{}, false
	}
	return v, true
}

func (s *snapshotStore) save(k Key, v Value) error {
	path, id := s.location(k)
	plain, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(plain)+s.aead.Overhead() > maxSnapshotSize {
		return errors.New("vela: snapshot too large")
	}
	data := s.aead.Seal(nil, nil, plain, id)
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".vela-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
