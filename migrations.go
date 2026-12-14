package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/sio"
)

// The optional tools/legacy module authenticates a secure v1 database and
// exports application rows in foreign-key order. Never accept SQL from it.
const legacyMagic = "vela/legacy/secure/v1\n"

var errInvalidLegacy = errors.New("invalid or incomplete encrypted v1 archive, or incorrect key")

func legacyCipher(key []byte) sio.Config {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(legacyMagic))
	return sio.Config{Key: mac.Sum(nil), MinVersion: sio.Version20, MaxVersion: sio.Version20, CipherSuites: []byte{sio.AES_GCM}}
}

func importLegacy(ctx context.Context, pool *pgxpool.Pool, key []byte, r io.Reader) error {
	s, err := newState(key)
	if err != nil || r == nil {
		return errInvalidLegacy
	}
	plain, err := sio.DecryptReader(r, legacyCipher(key))
	var magic [len(legacyMagic)]byte
	var seq struct{ Generation, Audit, Proposal, Event int64 }
	if err != nil || binary.Read(plain, binary.BigEndian, &magic) != nil || string(magic[:]) != legacyMagic ||
		binary.Read(plain, binary.BigEndian, &seq) != nil || seq.Generation < 0 || seq.Audit < 0 || seq.Proposal < 0 || seq.Event < 0 {
		return errInvalidLegacy
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return errors.New("cannot start v1 import transaction")
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SET LOCAL search_path = pg_catalog, pg_temp;
		SELECT pg_advisory_xact_lock(9406162435001)`); err != nil {
		return errors.New("cannot initialize v1 import transaction")
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT to_regnamespace('vela') IS NOT NULL`).Scan(&exists); err != nil || exists {
		return errors.New("v1 import requires a new database without schema vela")
	}
	// Unconditional CREATE SCHEMA also prevents races with non-cooperating
	// writers. Replace only the default row just created by schemaSQL.
	if _, err = tx.Exec(ctx, schemaSQL); err != nil {
		return errors.New("cannot create v1 import schema")
	}
	if _, err = tx.Exec(ctx, `DELETE FROM vela.namespaces WHERE id='public'`); err != nil {
		return errors.New("cannot prepare v1 namespaces")
	}
	if _, err = tx.Exec(ctx, `INSERT INTO vela.control(schema_version,key_id,store_id,generation,audit_seq,proposal_seq,event_seq)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, schemaVersion, s.mark, rand.Text(), seq.Generation, seq.Audit, seq.Proposal, seq.Event); err != nil {
		return errors.New("cannot initialize v1 import counters")
	}
	if err = s.loadLegacy(ctx, tx, plain); err != nil {
		return err
	}
	if err = s.verifyTx(ctx, tx); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return errors.New("cannot commit v1 import")
	}
	return nil
}

// Bound both row allocation and queued data. A complete import requires the
// explicit end record and EOF through sio's final authenticated package.
func (s *Store) loadLegacy(ctx context.Context, tx pgx.Tx, r io.Reader) error {
	var batch pgx.Batch
	var size int
	for {
		var h struct {
			Kind byte
			A, B uint32
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if binary.Read(r, binary.BigEndian, &h) != nil || uint64(h.A)+uint64(h.B) > 8<<20 {
			return errInvalidLegacy
		}
		done := h.Kind == '!'
		if done {
			var extra [1]byte
			if n, err := r.Read(extra[:]); h.A != 0 || h.B != 0 || n != 0 || err != io.EOF {
				return errInvalidLegacy
			}
		} else {
			buf := make([]byte, h.A+h.B)
			if _, err := io.ReadFull(r, buf); err != nil || h.A == 0 || !s.queueLegacy(&batch, h.Kind, buf[:h.A], buf[h.A:]) {
				return errInvalidLegacy
			}
			size += len(buf)
		}
		if batch.Len() > 0 && (done || batch.Len() >= 256 || size >= 4<<20) {
			if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
				return errInvalidLegacy // PostgreSQL diagnostics may contain row values.
			}
			batch, size = pgx.Batch{}, 0
		}
		if done {
			return nil
		}
	}
}

func (s *Store) queueLegacy(batch *pgx.Batch, kind byte, a, b []byte) bool {
	switch kind {
	case 's', 'S':
		var n SpaceInfo
		if kind == 's' { // v1's lazy id -> name representation
			n.ID, n.Name, n.Version = string(a), string(b), 1
		} else if json.Unmarshal(b, &n) != nil || n.ID != string(a) || n.Archived != (n.ArchivedAt != nil) {
			return false
		}
		if !utf8.Valid(b) || !validSpace(n.Space) {
			return false
		}
		batch.Queue(`INSERT INTO vela.namespaces(id,name,version,require_approval,archived_at,affected) VALUES($1,$2,$3,$4,$5,$6)`, n.ID, n.Name, n.Version, n.RequireApproval, n.ArchivedAt, n.Affected)
	case 'r', 'R':
		var m Meta
		if json.Unmarshal(a, &m) != nil || !m.Key.Valid() || m.Deleted && m.Size != 0 {
			return false
		}
		batch.Queue(`INSERT INTO vela.revisions(namespace,group_name,data_id,version,seq,meta,body) VALUES($1,$2,$3,$4,$5,$6,$7)`, m.Namespace, m.Group, m.DataID, m.Version, m.Seq, json.RawMessage(a), b)
		if kind == 'R' { // Includes tombstones. verifyTx checks this is the last revision.
			batch.Queue(`INSERT INTO vela.heads(namespace,group_name,data_id,version) VALUES($1,$2,$3,$4)`, m.Namespace, m.Group, m.DataID, m.Version)
		}
	case 'G':
		parts := strings.SplitN(string(a), "/", 3)
		if len(parts) != 3 {
			return false
		}
		batch.Queue(`INSERT INTO vela.gray(namespace,group_name,data_id,payload) VALUES($1,$2,$3,$4)`, parts[0], parts[1], parts[2], b)
	case 'P':
		raw, err := s.decode(proposals, a, b)
		var p Proposal
		if err != nil || json.Unmarshal(raw, &p) != nil || p.ID != string(a) {
			return false
		}
		batch.Queue(`INSERT INTO vela.proposals(id,namespace,status,payload) VALUES($1,$2,$3,$4)`, p.ID, p.Namespace, p.Status, b)
	case 'E':
		var e Event
		if json.Unmarshal(b, &e) != nil || !bytes.Equal(a, num(e.ID)) {
			return false
		}
		batch.Queue(`INSERT INTO vela.events(id,detail) VALUES($1,$2)`, e.ID, json.RawMessage(b))
	case 'N':
		name := string(a)
		if len(b) != 0 || strings.ToLower(name) != name || !(Principal{Name: name, Role: "app", Spaces: []string{"public"}}).validGrant() {
			return false
		}
		batch.Queue(`INSERT INTO vela.token_names(name) VALUES($1)`, name)
	case 'T':
		var t tokenInfo
		if json.Unmarshal(b, &t) != nil {
			return false
		}
		batch.Queue(`INSERT INTO vela.tokens(id,name,hash,info) VALUES($1,$2,$3,$4)`, t.ID, strings.ToLower(t.Name), string(a), json.RawMessage(b))
	default:
		return false
	}
	return true
}
