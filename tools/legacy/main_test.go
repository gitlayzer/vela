package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minio/sio"
	bolt "go.etcd.io/bbolt"
)

// The PostgreSQL integration test can consume this real export without
// importing bbolt or checking in an opaque binary fixture.
var fixtureOut = flag.String("fixture-out", "", "new path for the synthetic encrypted test archive")
var testKey = bytes.Repeat([]byte{0x42}, 32)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T, modify func(*bolt.Tx) error) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic.db")
	db, err := bolt.Open(path, 0600, nil)
	must(t, err)
	block, err := aes.NewCipher(testKey)
	must(t, err)
	seal, err := cipher.NewGCM(block)
	must(t, err)
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range strings.Fields("mode:secure system spaces space-details revisions bodies heads audit gray proposals events access") {
			_, err := tx.CreateBucket([]byte(b))
			must(t, err)
		}
		put := func(b, k, v string) { must(t, tx.Bucket([]byte(b)).Put([]byte(k), []byte(v))) }
		private := func(b, k, v string) {
			nonce := make([]byte, seal.NonceSize())
			rand.Read(nonce)
			put(b, k, string(seal.Seal(nonce, nonce, []byte(v), []byte(b+k))))
		}
		next := func(b string) uint64 {
			seq, err := tx.Bucket([]byte(b)).NextSequence()
			must(t, err)
			return seq
		}
		index := func(n uint64) string { return string(binary.BigEndian.AppendUint64(nil, n)) }
		mark := sha256.Sum256(append([]byte("vela/key-check/v1/"), testKey...))
		put("system", "body-key", string(mark[:]))
		must(t, tx.Bucket([]byte("system")).SetSequence(31))
		put("spaces", "public", "Custom public")
		put("spaces", "fresh", "Fresh")
		put("spaces", "prod", "Production")
		put("space-details", "public", `{"id":"public","name":"Custom public","version":10,"archived":false}`)
		put("space-details", "prod", `{"id":"prod","name":"Production","version":7,"requireApproval":true,"archived":false}`)
		put("space-details", "gone", `{"id":"gone","name":"Retired","version":3,"archived":true,"archivedAt":"2025-01-01T00:00:00Z","affected":1}`)
		rev := func(ns, id string, version uint64, body, action string) {
			k := ns + "/G/" + id
			ref := k + "/" + index(version)
			seq := next("audit")
			put("revisions", ref, fmt.Sprintf(`{"namespace":%q,"group":"G","dataId":%q,"version":%d,"seq":%d,"format":"text","note":"history","author":"RolloutBot","action":%q,"updated":"2025-01-01T00:00:00Z","size":%d,"hash":"%x","deleted":%t}`, ns, id, version, seq, action, len(body), sha256.Sum256([]byte(body)), action == "delete" || action == "archive"))
			private("bodies", ref, body)
			put("heads", k, ref)
			put("audit", index(seq), ref)
		}
		rev("public", "live", 1, strings.Repeat("old", 30000), "publish")
		rev("public", "removed", 1, "before deletion", "publish")
		rev("public", "live", 2, "stable", "publish")
		rev("public", "removed", 2, "", "delete")
		rev("gone", "old", 1, "before archival", "publish")
		rev("gone", "old", 2, "", "archive")
		rev("prod", "config", 1, "initial", "publish")
		private("gray", "public/G/live", fmt.Sprintf(`{"candidate":{"namespace":"public","group":"G","dataId":"live","version":2,"format":"text","action":"gray","size":6,"content":"canary","hash":"%x"},"revision":9,"percent":12,"instances":["test-node"]}`, sha256.Sum256([]byte("canary"))))
		for i, status := range []string{"approved", "pending"} {
			id := fmt.Sprintf("%016x", next("proposals"))
			decision := `,"reviewer":"admin","decided":"2025-01-01T00:00:00Z","published":1`
			if i == 1 {
				decision = ""
			}
			private("proposals", id, fmt.Sprintf(`{"id":%q,"namespace":"prod","group":"G","dataId":"config","operation":"publish","submitted":"2025-01-01T00:00:00Z","author":"RolloutBot","status":%q,"request":{"format":"text","expectedVersion":%d,"content":%q,"note":"approval"}%s}`, id, status, i, []string{"initial", "future"}[i], decision))
		}
		put("events", index(next("events")), `{"id":1,"namespace":"prod","actor":"RolloutBot","action":"提交审批","detail":"prod/G/config / 0000000000000002","updated":"2025-01-01T00:00:00Z"}`)
		hash := fmt.Sprintf("token/%x", sha256.Sum256([]byte("synthetic-token")))
		put("access", "name/retired", "\x01")
		put("access", "name/rolloutbot", "\x01")
		put("access", "id/tokenID", hash)
		put("access", hash, `{"name":"RolloutBot","role":"editor","spaces":["gone","prod","public"],"id":"tokenID","createdAt":"2024-12-01T00:00:00Z"}`)
		if modify != nil {
			return modify(tx)
		}
		return nil
	})
	must(t, db.Close())
	must(t, err)
	return path
}

func TestExportSecure(t *testing.T) {
	src := fixture(t, nil)
	before, err := os.ReadFile(src)
	must(t, err)
	out := *fixtureOut
	if out == "" {
		out = filepath.Join(t.TempDir(), "v1.sio")
	}
	must(t, exportFile(src, out, testKey))
	data, err := os.ReadFile(out)
	must(t, err)
	var plain bytes.Buffer
	_, err = sio.Decrypt(&plain, bytes.NewReader(data), archiveCipher(testKey))
	must(t, err)
	for _, marker := range []string{magic, "Custom public", "RolloutBot", "retired", "提交审批"} {
		if bytes.Contains(data, []byte(marker)) || !bytes.Contains(plain.Bytes(), []byte(marker)) {
			t.Fatal("missing or exposed metadata")
		}
	}
	if bytes.Contains(plain.Bytes(), []byte("canary")) || bytes.Contains(plain.Bytes(), []byte("before deletion")) {
		t.Fatal("inner ciphertext lost")
	}
	if exportFile(src, out, testKey) == nil || exportFile(src, src, testKey) == nil {
		t.Fatal("overwrote an existing file")
	}
	after, err := os.ReadFile(src)
	must(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("source modified")
	}
}

func TestRejectInvalidSource(t *testing.T) {
	for name, modify := range map[string]func(*bolt.Tx) error{
		"demo":           func(tx *bolt.Tx) error { _, err := tx.CreateBucket([]byte("mode:demo")); return err },
		"no-marker":      func(tx *bolt.Tx) error { return tx.Bucket([]byte("system")).Delete([]byte("body-key")) },
		"wrong-key":      nil,
		"missing-bucket": func(tx *bolt.Tx) error { return tx.DeleteBucket([]byte("access")) },
		"audit":          func(tx *bolt.Tx) error { return tx.Bucket([]byte("audit")).Put(num(1), []byte("wrong")) },
		"head": func(tx *bolt.Tx) error {
			return tx.Bucket([]byte("heads")).Put([]byte("public/G/live"), tx.Bucket([]byte("audit")).Get(num(1)))
		},
		"historical-ciphertext": func(tx *bolt.Tx) error {
			return tx.Bucket([]byte("bodies")).Put(tx.Bucket([]byte("audit")).Get(num(1)), make([]byte, 40))
		},
		"gray": func(tx *bolt.Tx) error { return tx.Bucket([]byte("gray")).Put([]byte("public/G/live"), []byte("bad")) },
		"approval": func(tx *bolt.Tx) error {
			return tx.Bucket([]byte("proposals")).Put([]byte("0000000000000001"), []byte("bad"))
		},
		"events": func(tx *bolt.Tx) error { return tx.Bucket([]byte("events")).SetSequence(2) },
		"token-scope": func(tx *bolt.Tx) error {
			b := tx.Bucket([]byte("access"))
			k := b.Get([]byte("id/tokenID"))
			return b.Put(k, bytes.Replace(b.Get(k), []byte("gone"), []byte("unknown"), 1))
		},
		"token-index": func(tx *bolt.Tx) error { return tx.Bucket([]byte("access")).Delete([]byte("id/tokenID")) },
		"token-name":  func(tx *bolt.Tx) error { return tx.Bucket([]byte("access")).Delete([]byte("name/rolloutbot")) },
	} {
		t.Run(name, func(t *testing.T) {
			src := fixture(t, modify)
			out := filepath.Join(t.TempDir(), "failed.sio")
			key := bytes.Clone(testKey)
			if name == "wrong-key" {
				key[0] ^= 1
			}
			if exportFile(src, out, key) == nil {
				t.Fatal("accepted bad source")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatal("published failed export")
			}
		})
	}
}
