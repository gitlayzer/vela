package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/minio/sio"
)

// Exercise the actual bbolt reader as a separate process and Go module.
func TestLegacyMigration(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "fixture.sio")
	cmd := exec.CommandContext(ctx, "go", "test", "-mod=readonly", "-run=^TestExportSecure$", "-count=1", "-args", "-fixture-out", path)
	cmd.Dir = "tools/legacy"
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("synthetic v1 export failed: %v\n%s", err, out)
	}
	data, err := os.ReadFile(path)
	mustOK(t, err)
	key := bytes.Repeat([]byte{0x42}, 32)
	wrong := bytes.Clone(key)
	wrong[0] ^= 1
	corrupt := bytes.Clone(data)
	corrupt[len(corrupt)-1] ^= 1
	var plain bytes.Buffer
	_, err = sio.Decrypt(&plain, bytes.NewReader(data), legacyCipher(key))
	mustOK(t, err)
	seal := func(p []byte) []byte {
		var buf bytes.Buffer
		_, err := sio.Encrypt(&buf, bytes.NewReader(p), legacyCipher(key))
		mustOK(t, err)
		return buf.Bytes()
	}
	// Valid outer authentication but an inconsistent historical record.
	// This must fail verification after the rows have been inserted.
	badHash := bytes.Replace(plain.Bytes(), []byte(digest("before deletion")), bytes.Repeat([]byte{'0'}, 64), 1)
	for _, tc := range []struct {
		name         string
		key, archive []byte
	}{
		{"wrong-key", wrong, data},
		{"bad-tag", key, corrupt},
		{"truncated", key, data[:len(data)-1]},
		{"suffix", key, append(bytes.Clone(data), 0)},
		{"missing-end", key, seal(plain.Bytes()[:plain.Len()-9])},
		{"invalid-history", key, seal(badHash)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if importLegacy(ctx, pool, tc.key, bytes.NewReader(tc.archive)) == nil {
				t.Fatal("accepted damaged migration")
			}
			requireNoBackupSchema(t, pool)
		})
	}
	mustOK(t, importLegacy(ctx, pool, key, iotest.HalfReader(bytes.NewReader(data))))
	if importLegacy(ctx, pool, key, bytes.NewReader(data)) == nil {
		t.Fatal("overwrote an existing schema")
	}
	var intact bool
	mustOK(t, pool.QueryRow(ctx, `SELECT generation=31 AND audit_seq=7 AND proposal_seq=2 AND event_seq=1
		AND EXISTS(SELECT FROM vela.events WHERE id=1 AND detail->>'action'='提交审批')
		AND EXISTS(SELECT FROM vela.tokens WHERE name='rolloutbot' AND hash=$1)
		AND EXISTS(SELECT FROM vela.token_names WHERE name='retired')
		FROM vela.control`, digest("synthetic-token")).Scan(&intact))
	if !intact {
		t.Fatal("missing counters, events or reserved identities")
	}
	s, err := openPostgres(ctx, pool, key)
	mustOK(t, err)
	defer s.Close()
	if n := s.namespaces["public"]; n.Name != "Custom public" || n.Version != 10 || s.namespaces["fresh"].Version != 1 || !s.namespaces["prod"].RequireApproval {
		t.Fatal("namespace state changed")
	}
	if n := s.namespaces["gone"]; !n.Archived || n.ArchivedAt == nil || n.Affected != 1 || n.Version != 3 {
		t.Fatal("lost archived namespace")
	}
	live := Key{Namespace: "public", Group: "G", DataID: "live"}
	old, err := s.revision(live, 1)
	mustOK(t, err)
	if v := s.get(live); v == nil || v.Content != "stable" || v.Version != 2 || v.Seq != 3 || old.Seq != 1 || old.Content != strings.Repeat("old", 30000) {
		t.Fatal("lost live or historical revision")
	}
	if v := s.get(Key{Namespace: "public", Group: "G", DataID: "removed"}); v == nil || !v.Deleted || v.Version != 2 || v.Seq != 4 {
		t.Fatal("lost delete marker")
	}
	if g := s.grayFor(live); g == nil || g.Revision != 9 || g.Percent != 12 || s.effective(live, "test-node").Content != "canary" {
		t.Fatal("lost gray release")
	}
	grant := tokenKey{s, digest("synthetic-token")}
	if _, ok := grant.lookup(); ok {
		t.Fatal("legacy human access token still authenticates")
	}
	if info, ok := s.tokens[grant.hash]; !ok || info.Name != "RolloutBot" || info.ID != "tokenID" || info.Role != "editor" {
		t.Fatal("legacy grant metadata lost")
	}
	var p Proposal
	mustOK(t, s.readProposal(pool.QueryRow(ctx, `SELECT id,namespace,status,payload FROM vela.proposals WHERE id='0000000000000001'`), &p))
	if p.Status != "approved" || p.Published != 1 || p.Reviewer != "admin" {
		t.Fatal("lost approval history")
	}
	p, err = s.decide("0000000000000002", "approve", "", Principal{Name: "admin", Role: "admin"})
	mustOK(t, err)
	if v := s.get(p.Key); p.Published != 2 || v == nil || v.Content != "future" || v.Seq != 8 {
		t.Fatal("could not continue pending approval or audit sequence")
	}
	_, err = s.editSpace("gone", "restore", "admin", spaceEdit{Expected: ptr(uint64(3)), Confirm: "gone"})
	mustOK(t, err)
	_, active := grant.lookup()
	if v := s.get(Key{Namespace: "gone", Group: "G", DataID: "old"}); v == nil || v.Content != "before archival" || v.Version != 3 || active || !s.tokens[grant.hash].Allows("gone") {
		t.Fatal("restore must preserve the configuration and historical scope without reactivating a human token")
	}
	mustOK(t, s.verify())
}
