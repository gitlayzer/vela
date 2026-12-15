package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/gitlayzer/vela/client"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/sio"
)

// The encrypted format is versioned together with this exact list, in foreign
// key order. No SQL, identifiers or options are ever taken from the input.
const previousBackupMagic = "vela/postgres/1\n"
const schema2BackupMagic = "vela/postgres/2\n"
const backupMagic = "vela/postgres/3\n"

var previousBackupTables = []string{
	"vela.control (singleton,schema_version,key_id,store_id,generation,audit_seq,proposal_seq,event_seq)",
	"vela.namespaces (id,name,version,require_approval,archived_at,affected)",
	"vela.revisions (namespace,group_name,data_id,version,seq,meta,body)",
	"vela.heads (namespace,group_name,data_id,version)",
	"vela.gray (namespace,group_name,data_id,payload)",
	"vela.proposals (id,namespace,status,payload)",
	"vela.events (id,detail)",
	"vela.token_names (name)",
	"vela.tokens (id,name,hash,info)",
	"vela.changes (generation,keys,grants_changed,committed_at)",
}

// Active sessions, failure counters and lockouts are transient and never restored.
var schema2BackupTables = func() []string {
	tables := append([]string(nil), previousBackupTables...)
	tables[5] = "vela.proposals (id,namespace,status,payload,assignee,author_name)"
	tables = append([]string{"vela.users (name,role,spaces,password_hash,must_change,disabled,version,created_at)"}, tables...)
	return append(tables, notificationBackupTables...)
}()

var backupTables = func() []string {
	tables := append([]string(nil), schema2BackupTables...)
	tables[len(tables)-2] = "vela.channels (id,owner,name,kind,created_at,fingerprint,payload,security_alerts)"
	return append(tables,
		"vela.login_history (id,account,occurred_at,source_ip,device,result)",
		"vela.login_alerts (event_id,channel_id,source_store,status,attempts,ready_at)",
		"vela.sensitive_keys (namespace,group_name,data_id)")
}()

var errInvalidBackup = errors.New("invalid or incomplete encrypted backup, or incorrect key")

func backupCipher(key []byte) sio.Config {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("vela/postgres/backup/v1"))
	return sio.Config{Key: mac.Sum(nil), MinVersion: sio.Version20, MaxVersion: sio.Version20, CipherSuites: []byte{sio.AES_GCM}}
}

// Each binary COPY stream consists of length-prefixed blocks, a zero length
// and the server's row count. This needs no seeking or per-table staging.
type backupBlocks struct{ io.Writer }

func (w backupBlocks) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := binary.Write(w.Writer, binary.BigEndian, uint32(len(p))); err != nil {
		return 0, err
	}
	return w.Writer.Write(p)
}

type backupSection struct {
	r    io.Reader
	left uint32
	done bool
}

// Only the explicit section terminator may signal EOF to COPY FROM. Never
// forward arbitrary reader error text to PostgreSQL via CopyFail.
func (s *backupSection) Read(p []byte) (int, error) {
	if s.done {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) {
		if s.left == 0 {
			if binary.Read(s.r, binary.BigEndian, &s.left) != nil {
				return 0, errInvalidBackup
			}
			if s.left == 0 {
				s.done = true
				return n, io.EOF
			}
		}
		size := min(uint32(len(p)-n), s.left)
		if _, err := io.ReadFull(s.r, p[n:n+int(size)]); err != nil {
			return 0, errInvalidBackup
		}
		s.left -= size
		n += int(size)
	}
	return n, nil
}

func writeBackup(ctx context.Context, tx pgx.Tx, w io.Writer) error {
	if _, err := io.WriteString(w, backupMagic); err != nil {
		return err
	}
	conn := tx.Conn().PgConn()
	for _, table := range backupTables {
		tag, err := conn.CopyTo(ctx, backupBlocks{w}, "COPY "+table+" TO STDOUT (FORMAT binary)")
		if err != nil {
			return errors.New("failed to export backup data")
		}
		if err = binary.Write(w, binary.BigEndian, uint32(0)); err != nil {
			return err
		}
		if err = binary.Write(w, binary.BigEndian, tag.RowsAffected()); err != nil {
			return err
		}
	}
	return nil
}

type backupFile struct{ *os.File }

func (f *backupFile) Close() error {
	return errors.Join(f.File.Close(), os.Remove(f.Name()))
}

// Snapshot finishes the repeatable-read transaction before handing the file
// to a potentially slow client. Only authenticated ciphertext reaches disk.
func (s *Store) Snapshot() (io.ReadCloser, error) {
	return s.snapshot(context.Background())
}

func (s *Store) snapshot(ctx context.Context) (io.ReadCloser, error) {
	if len(s.dataKey) != 32 || s.seal == nil {
		return nil, errors.New("backup requires an encrypted store")
	}
	file, err := os.CreateTemp("", "vela-backup-*")
	if err != nil {
		return nil, errors.New("cannot create temporary backup")
	}
	f := &backupFile{file}
	// Hide Close so sio can finalize its last package without closing the file.
	w, err := sio.EncryptWriter(struct{ io.Writer }{file}, backupCipher(s.dataKey))
	if err == nil {
		err = s.readBackup(ctx, w)
		if closeErr := w.Close(); err == nil {
			err = closeErr
		}
	}
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, errors.New("could not verify or write encrypted backup")
	}
	return f, nil
}

func (s *Store) verify() error { return s.readBackup(context.Background(), nil) }

func (s *Store) readBackup(ctx context.Context, w io.Writer) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return errors.New("cannot start database verification")
	}
	defer tx.Rollback(context.Background())
	if err = s.verifyTx(ctx, tx); err != nil {
		return err
	}
	if w != nil {
		return writeBackup(ctx, tx, w)
	}
	return nil
}

func restoreBackup(ctx context.Context, pool *pgxpool.Pool, key []byte, r io.Reader) error {
	s, err := newState(key)
	if err != nil || len(key) != 32 || s.seal == nil {
		return errInvalidBackup
	}
	plain, err := sio.DecryptReader(r, backupCipher(key))
	var magic [len(backupMagic)]byte
	if err != nil {
		return errInvalidBackup
	}
	if _, err = io.ReadFull(plain, magic[:]); err != nil || (string(magic[:]) != backupMagic && string(magic[:]) != schema2BackupMagic && string(magic[:]) != previousBackupMagic) {
		return errInvalidBackup
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return errors.New("cannot start restore transaction")
	}
	defer tx.Rollback(context.Background())
	// Serialize with migrate. The unconditional CREATE SCHEMA in 001 also
	// protects against creators that do not participate in the advisory lock.
	if _, err = tx.Exec(ctx, `SET LOCAL search_path = pg_catalog, pg_temp;
		SELECT pg_advisory_xact_lock(9406162435001)`); err != nil {
		return errors.New("cannot initialize restore transaction")
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT to_regnamespace('vela') IS NOT NULL`).Scan(&exists); err != nil || exists {
		return errors.New("restore requires a new database without schema vela")
	}
	if _, err = tx.Exec(ctx, schemaSQL); err != nil {
		return errors.New("cannot create restore schema")
	}
	// Replace only the seed created above, including any customized public row.
	if _, err = tx.Exec(ctx, "DELETE FROM vela.namespaces WHERE id='public'"); err != nil {
		return errors.New("cannot prepare new namespaces table")
	}
	conn := tx.Conn().PgConn()
	tables, version := backupTables, schemaVersion
	switch string(magic[:]) {
	case previousBackupMagic:
		tables, version = previousBackupTables, 1
	case schema2BackupMagic:
		tables, version = schema2BackupTables, 2
	}
	for _, table := range tables {
		section := &backupSection{r: plain}
		tag, err := conn.CopyFrom(ctx, section, "COPY "+table+" FROM STDIN (FORMAT binary)")
		var count int64
		if err != nil || !section.done || binary.Read(plain, binary.BigEndian, &count) != nil || count != tag.RowsAffected() {
			return errInvalidBackup
		}
	}
	// Force authentication through the final sio package and reject suffixes.
	var extra [1]byte
	if n, err := plain.Read(extra[:]); n != 0 || err != io.EOF {
		return errInvalidBackup
	}
	if version != schemaVersion {
		tag, err := tx.Exec(ctx, `UPDATE vela.control SET schema_version=$1 WHERE singleton AND schema_version=$2`, schemaVersion, version)
		if err != nil || tag.RowsAffected() != 1 {
			return errInvalidBackup
		}
	}
	if err = s.verifyTx(ctx, tx); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE vela.login_alerts SET status='cancelled' WHERE status IN ('pending','sending')`); err != nil {
		return errInvalidBackup
	}
	tag, err := tx.Exec(ctx, "UPDATE vela.control SET store_id=$1 WHERE singleton", rand.Text())
	if err != nil || tag.RowsAffected() != 1 {
		return errors.New("cannot assign restored store identity")
	}
	if err = tx.Commit(ctx); err != nil {
		return errors.New("cannot commit database restore")
	}
	return nil
}

// Stream rows and report only the category of a failure. Driver errors may
// include column values or server diagnostics containing sensitive data.
func checkBackupRows(ctx context.Context, tx pgx.Tx, sql string, dest []any, check func() bool) bool {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		if rows.Scan(dest...) != nil || !check() {
			return false
		}
	}
	return rows.Err() == nil
}

func (s *Store) verifyTx(ctx context.Context, tx pgx.Tx) error {
	var mark []byte
	var auditSeq, proposalSeq, headCount, grayCount uint64
	err := tx.QueryRow(ctx, `SELECT key_id,audit_seq,proposal_seq,
		(SELECT count(*) FROM vela.heads), (SELECT count(*) FROM vela.gray)
		FROM vela.control c WHERE singleton AND schema_version=$1 AND store_id<>''
		AND EXISTS (SELECT FROM vela.namespaces WHERE id='public' AND archived_at IS NULL)
		AND event_seq = (SELECT count(*) FROM vela.events)
		AND NOT EXISTS (SELECT FROM vela.events e WHERE e.id>c.event_seq OR e.detail->>'id' IS DISTINCT FROM e.id::text)
		AND NOT EXISTS (SELECT FROM vela.changes WHERE generation>c.generation)`, schemaVersion).Scan(&mark, &auditSeq, &proposalSeq, &headCount, &grayCount)
	if err != nil || !hmac.Equal(mark, s.mark) {
		return errors.New("invalid store control, namespace, event index or data key")
	}

	// The unique positive seq index plus count and upper bound imply a dense
	// audit history. Key order lets us check version chains in constant space.
	var k, previous Key
	var version, seq, head, lastVersion, lastSeq, revisions, heads, grays uint64
	var archived bool
	var meta, body, payload []byte
	ok := checkBackupRows(ctx, tx, `SELECT r.namespace,r.group_name,r.data_id,r.version,r.seq,r.meta,r.body,
		h.version,n.archived_at IS NOT NULL,g.payload
		FROM vela.revisions r
		JOIN vela.namespaces n ON n.id=r.namespace
		LEFT JOIN vela.heads h USING (namespace,group_name,data_id)
		LEFT JOIN vela.gray g ON g.namespace=r.namespace AND g.group_name=r.group_name
			AND g.data_id=r.data_id AND r.version=h.version
		ORDER BY r.namespace,r.group_name,r.data_id,r.version`,
		[]any{&k.Namespace, &k.Group, &k.DataID, &version, &seq, &meta, &body, &head, &archived, &payload}, func() bool {
			if k != previous {
				previous, lastVersion, lastSeq = k, 0, 0
			}
			if version != lastVersion+1 || version > head || seq <= lastSeq || seq > auditSeq {
				return false
			}
			v, err := s.decodeRevision(meta, body)
			if err != nil || v.Key != k || v.Version != version || v.Seq != seq {
				return false
			}
			revisions++
			lastVersion, lastSeq = version, seq
			if version == head {
				heads++
				if archived && !v.Deleted {
					return false
				}
			}
			if payload != nil {
				grays++
				raw, err := s.decode(grayBucket, []byte(k.String()), payload)
				var g Gray
				if err != nil || json.Unmarshal(raw, &g) != nil || v.Deleted || g.Revision == 0 {
					return false
				}
				c := &g.Candidate
				return c.Key == k && c.Version == head && !c.Deleted && c.Size == len(c.Content) && c.Hash == digest(c.Content)
			}
			return true
		})
	if !ok || revisions != auditSeq || heads != headCount || grays != grayCount {
		return errors.New("invalid history, audit index, current revision or gray release")
	}

	var id, namespace, status, assignee, author string
	var count uint64
	ok = checkBackupRows(ctx, tx, `SELECT id,namespace,status,payload,COALESCE(assignee,''),COALESCE(author_name,'') FROM vela.proposals`,
		[]any{&id, &namespace, &status, &payload, &assignee, &author}, func() bool {
			n, err := strconv.ParseUint(id, 16, 64)
			if err != nil || n == 0 || n > proposalSeq {
				return false
			}
			count++
			raw, err := s.decode(proposals, []byte(id), payload)
			var v Proposal
			return err == nil && json.Unmarshal(raw, &v) == nil && v.ID == id && v.Key.Valid() && v.Namespace == namespace && v.Status == status && v.Assignee == assignee && (author == "" || author == v.Author)
		})
	if !ok || count != proposalSeq {
		return errors.New("invalid proposal history")
	}

	var name string
	if !checkBackupRows(ctx, tx, `SELECT t.id,n.name,t.info FROM vela.tokens t LEFT JOIN vela.token_names n ON n.name=t.name`,
		[]any{&id, &name, &payload}, func() bool {
			var v tokenInfo
			return json.Unmarshal(payload, &v) == nil && v.ID == id && client.ValidName(id) && strings.ToLower(v.Name) == name && v.validGrant()
		}) {
		return errors.New("invalid token record")
	}
	if err := verifyAccounts(ctx, tx); err != nil {
		return err
	}
	return s.verifyChannels(ctx, tx)
}
