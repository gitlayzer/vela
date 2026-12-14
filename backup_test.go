package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/sio"
)

func TestBackupSectionFraming(t *testing.T) {
	var buf bytes.Buffer
	w := backupBlocks{&buf}
	for _, block := range []string{"ab", "", "cdef", "gh"} {
		if _, err := w.Write([]byte(block)); err != nil {
			t.Fatal(err)
		}
	}
	if err := binary.Write(&buf, binary.BigEndian, uint32(0)); err != nil {
		t.Fatal(err)
	}
	buf.WriteString("remaining")
	r := &backupSection{r: iotest.OneByteReader(&buf)}
	if err := iotest.TestReader(r, []byte("abcdefgh")); err != nil {
		t.Fatal(err)
	}
	if !r.done || buf.String() != "remaining" {
		t.Fatal("section crossed its boundary")
	}
	for _, raw := range [][]byte{nil, {0, 0, 0}, {0, 0, 0, 1, 'x'}, {0xff, 0xff, 0xff, 0xff, 'x'}} {
		if _, err := io.Copy(io.Discard, &backupSection{r: bytes.NewReader(raw)}); !errors.Is(err, errInvalidBackup) {
			t.Fatal("unterminated or truncated section treated as complete")
		}
	}
}

func readTestBackup(t testing.TB, s *Store) []byte {
	t.Helper()
	r, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	path := r.(*backupFile).Name()
	data, err := io.ReadAll(r)
	closeErr := r.Close()
	if err != nil || closeErr != nil {
		t.Fatal("reading or closing snapshot failed")
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("snapshot left its temporary file behind")
	}
	return data
}

func requireNoBackupSchema(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	var absent bool
	if err := pool.QueryRow(t.Context(), `SELECT to_regnamespace('vela') IS NULL`).Scan(&absent); err != nil || !absent {
		t.Fatal("failed restore did not leave a clean destination")
	}
}

func TestBackupRejectsDamagedStreamsAtomically(t *testing.T) {
	s := storeFor(t)
	put(t, s, Key{Namespace: "public", Group: "backup", DataID: "multi-package"}, 0, strings.Repeat("a", 180<<10))
	data := readTestBackup(t, s)
	wrong := bytes.Clone(s.dataKey)
	wrong[0] ^= 1
	firstPackage, err := sio.EncryptedSize(64 << 10)
	if err != nil || uint64(len(data)) <= 2*firstPackage {
		t.Fatal("expected multiple authenticated packages")
	}
	flip := func(i int) []byte {
		b := bytes.Clone(data)
		b[i] ^= 1
		return b
	}
	var plain bytes.Buffer
	if _, err = sio.Decrypt(&plain, bytes.NewReader(data), backupCipher(s.dataKey)); err != nil {
		t.Fatal("could not authenticate test fixture")
	}
	reseal := func(raw []byte) []byte {
		var buf bytes.Buffer
		if _, err := sio.Encrypt(&buf, bytes.NewReader(raw), backupCipher(s.dataKey)); err != nil {
			t.Fatal("could not seal test fixture")
		}
		return buf.Bytes()
	}
	dst := testPool(t)
	for _, tc := range []struct {
		name      string
		key, data []byte
	}{
		{"empty", s.dataKey, nil},
		{"wrong-key", wrong, data},
		{"header", s.dataKey, flip(0)},
		{"body", s.dataKey, flip(len(data) / 2)},
		{"final-tag", s.dataKey, flip(len(data) - 1)},
		{"whole-package-cut", s.dataKey, data[:firstPackage]},
		{"last-byte-cut", s.dataKey, data[:len(data)-1]},
		{"appended", s.dataKey, append(bytes.Clone(data), 1)},
		{"concatenated", s.dataKey, append(bytes.Clone(data), data...)},
		{"authenticated-truncation", s.dataKey, reseal(plain.Bytes()[:plain.Len()-1])},
		{"authenticated-suffix", s.dataKey, reseal(append(plain.Bytes(), 'x'))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if restoreBackup(t.Context(), dst, tc.key, bytes.NewReader(tc.data)) == nil {
				t.Fatal("accepted invalid backup")
			}
			requireNoBackupSchema(t, dst)
		})
	}
	if err := restoreBackup(t.Context(), dst, s.dataKey, iotest.HalfReader(bytes.NewReader(data))); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRoundTripControlAndManagement(t *testing.T) {
	ctx := t.Context()
	s := storeFor(t)
	k := Key{Namespace: "public", Group: "backup", DataID: "proposal"}
	base := put(t, s, k, 0, "initial")
	content := "pending-body-marker"
	p := Principal{Name: "backup-user", Role: "editor", Spaces: []string{"public"}}
	if _, _, err := s.mintToken(Principal{p.Name, "app", p.Spaces}, nil); err != nil {
		t.Fatal("could not create test grant")
	}
	if _, err := s.submit(k, p, proposalInput{Operation: "publish", Change: Change{
		Expected: &base.Version, Content: &content, Format: "text", Note: "future release",
	}}); err != nil {
		t.Fatal("could not submit test proposal")
	}
	const title = "public marker 'select 1;'"
	if _, err := s.pool.Exec(ctx, `UPDATE vela.namespaces SET name=$1,version=version+1 WHERE id='public'`, title); err != nil {
		t.Fatal("could not customize public namespace")
	}
	var oldID string
	if err := s.pool.QueryRow(ctx, `SELECT store_id FROM vela.control`).Scan(&oldID); err != nil {
		t.Fatal("could not read source identity")
	}
	data := readTestBackup(t, s)
	if bytes.Equal(data, readTestBackup(t, s)) || bytes.Equal(backupCipher(s.dataKey).Key, s.dataKey) {
		t.Fatal("backup must use a separate key and fresh randomness")
	}
	for _, marker := range []string{title, content, p.Name, backupMagic} {
		if bytes.Contains(data, []byte(marker)) {
			t.Fatal("plaintext in encrypted backup")
		}
	}
	dst := testPool(t)
	if err := restoreBackup(ctx, dst, s.dataKey, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	var newID, name string
	var complete bool
	err := dst.QueryRow(ctx, `SELECT store_id, (SELECT name FROM vela.namespaces WHERE id='public'),
		proposal_seq=1 AND event_seq>0 AND audit_seq=1 AND generation>0
		AND EXISTS (SELECT FROM vela.changes WHERE generation=c.generation)
		AND EXISTS (SELECT FROM vela.proposals WHERE status='pending')
		AND EXISTS (SELECT FROM vela.tokens JOIN vela.token_names USING(name) WHERE name=$1)
		FROM vela.control c`, p.Name).Scan(&newID, &name, &complete)
	if err != nil || name != title || newID == "" || newID == oldID || !complete {
		t.Fatal("restored identity, public namespace or management data is incorrect")
	}
	if restoreBackup(ctx, dst, s.dataKey, bytes.NewReader(data)) == nil {
		t.Fatal("second restore replaced an existing schema")
	}
	var id string
	if err = dst.QueryRow(ctx, `SELECT store_id FROM vela.control`).Scan(&id); err != nil || id != newID {
		t.Fatal("rejected restore changed the destination")
	}
	empty := testPool(t)
	if _, err = empty.Exec(ctx, `CREATE SCHEMA vela`); err != nil {
		t.Fatal("could not create existing empty schema")
	}
	if restoreBackup(ctx, empty, s.dataKey, bytes.NewReader(data)) == nil {
		t.Fatal("restored into a pre-existing empty schema")
	}
}

func TestBackupVerifiesDataBeforeCommit(t *testing.T) {
	ctx := t.Context()
	s := storeFor(t)
	k := Key{Namespace: "public", Group: "backup", DataID: "history"}
	put(t, s, k, 0, "first")
	base := put(t, s, k, 1, "second")
	p := Principal{Name: "editor-1", Role: "editor", Spaces: []string{"public"}}
	if _, err := s.submit(k, p, proposalInput{Operation: "delete", Change: Change{Expected: &base.Version, Note: "remove"}}); err != nil {
		t.Fatal("could not submit test proposal")
	}
	if err := s.verify(); err != nil {
		t.Fatal(err)
	}
	dst := testPool(t)
	for _, tc := range []struct{ name, sql string }{
		{"old-body", `UPDATE vela.revisions SET body=set_byte(body,0,get_byte(body,0) # 1) WHERE version=1`},
		{"old-head", `UPDATE vela.heads SET version=1`},
		{"missing-head", `DELETE FROM vela.heads`},
		{"audit-gap", `UPDATE vela.control SET audit_seq=audit_seq+1`},
		{"proposal-payload", `UPDATE vela.proposals SET payload=set_byte(payload,0,get_byte(payload,0) # 1)`},
		{"proposal-status", `UPDATE vela.proposals SET status='rejected'`},
		{"event-id", `UPDATE vela.events SET detail='{}' WHERE id=1`},
		{"key-id", `UPDATE vela.control SET key_id=set_byte(key_id,0,get_byte(key_id,0) # 1)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := s.pool.Begin(t.Context())
			if err != nil {
				t.Fatal("cannot start fixture transaction")
			}
			defer tx.Rollback(context.Background())
			tag, err := tx.Exec(t.Context(), tc.sql)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatal("could not stage damaged data")
			}
			// Bypass the normal source verification to produce a correctly
			// authenticated stream containing logically inconsistent rows.
			var buf bytes.Buffer
			w, err := sio.EncryptWriter(&buf, backupCipher(s.dataKey))
			if err != nil || writeBackup(t.Context(), tx, w) != nil || w.Close() != nil {
				t.Fatal("could not build authenticated test stream")
			}
			if err = restoreBackup(ctx, dst, s.dataKey, &buf); err == nil || errors.Is(err, errInvalidBackup) {
				t.Fatal("expected a logical integrity failure after importing all tables")
			}
			requireNoBackupSchema(t, dst)
		})
	}
}

// Encode with only the exact schema-1 table list/format, not the new writer.
func TestRestorePreviousPostgresArchive(t *testing.T) {
	ctx := t.Context()
	src, dst := testPool(t), testPool(t)
	key := bytes.Repeat([]byte{91}, 32)
	s, err := newState(key)
	mustOK(t, err)
	_, err = src.Exec(ctx, coreSQL)
	mustOK(t, err)
	_, err = src.Exec(ctx, `INSERT INTO vela.control(schema_version,key_id,store_id) VALUES(1,$1,'old-id')`, s.mark)
	mustOK(t, err)
	_, err = src.Exec(ctx, `UPDATE vela.namespaces SET name='pre-upgrade' WHERE id='public'`)
	mustOK(t, err)
	var buf bytes.Buffer
	enc, err := sio.EncryptWriter(&buf, backupCipher(key))
	mustOK(t, err)
	_, err = io.WriteString(enc, previousBackupMagic)
	mustOK(t, err)
	tx, err := src.Begin(ctx)
	mustOK(t, err)
	defer tx.Rollback(ctx)
	for _, table := range previousBackupTables {
		tag, e := tx.Conn().PgConn().CopyTo(ctx, backupBlocks{enc}, "COPY "+table+" TO STDOUT (FORMAT binary)")
		mustOK(t, e)
		mustOK(t, binary.Write(enc, binary.BigEndian, uint32(0)))
		mustOK(t, binary.Write(enc, binary.BigEndian, tag.RowsAffected()))
	}
	mustOK(t, enc.Close())
	mustOK(t, restoreBackup(ctx, dst, key, &buf))
	restored := openExistingFor(t, dst, key)
	mustOK(t, restored.verify())
	if restored.storeID == "old-id" || mustSpace(t, restored, "public").Name != "pre-upgrade" {
		t.Fatal("incorrect upgrade")
	}
}
