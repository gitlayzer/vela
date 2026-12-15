package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/001_core.sql
var coreSQL string

//go:embed migrations/002_accounts.sql
var accountsSQL string

//go:embed migrations/003_notifications.sql
var notificationsSQL string

//go:embed migrations/004_security.sql
var securitySQL string

var schemaSQL = coreSQL + "\n" + accountsSQL + "\n" + notificationsSQL + "\n" + securitySQL

var offline = errors.New("PostgreSQL 未就绪，暂时无法提供一致的服务")
var wrongDB = errors.New("数据库身份、版本或数据密钥不匹配，请核对目标库与密钥")

const schemaVersion = 3

// Recheck existing pooled sessions after a switchover. A read-only replica
// must never keep an instance healthy with a stale generation and stale grants.
const controlSelect = `SELECT schema_version,key_id,store_id,generation,audit_seq,proposal_seq,event_seq,
	NOT pg_is_in_recovery() AND current_setting('default_transaction_read_only')='off'
	AND current_setting('server_encoding')='UTF8' FROM vela.control WHERE singleton`

type Store struct {
	pool          *pgxpool.Pool
	writer        sync.Mutex // serializes catch-up and publication within one process
	visibility    sync.RWMutex
	current       map[Key]*Snapshot
	gray          map[Key]*Gray
	namespaces    map[string]SpaceInfo
	tokens        map[string]tokenInfo
	hub           hub
	dataKey, mark []byte
	seal          cipher.AEAD
	storeID       string
	generation    int64
	healthyAt     atomic.Int64
	cancel        context.CancelFunc
	stopped       sync.WaitGroup
}

func newState(key []byte) (*Store, error) {
	if len(key) != 32 || bytes.Equal(key, make([]byte, 32)) {
		return nil, errors.New("VELA_DATA_KEY must be a nonzero 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	seal, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(append([]byte("vela/key-check/v1/"), key...))
	return &Store{dataKey: bytes.Clone(key), mark: hash[:], seal: seal, generation: -1}, nil
}
func (s *Store) encode(bucket, id, plain []byte) []byte {
	n := make([]byte, s.seal.NonceSize())
	rand.Read(n)
	return s.seal.Seal(n, n, plain, append(bytes.Clone(bucket), id...))
}
func (s *Store) decode(bucket, id, raw []byte) ([]byte, error) {
	n := s.seal.NonceSize()
	if len(raw) < n {
		return nil, errors.New("truncated ciphertext")
	}
	return s.seal.Open(nil, raw[:n], raw[n:], append(bytes.Clone(bucket), id...))
}
func migrate(ctx context.Context, pool *pgxpool.Pool, key []byte) error {
	s, e := newState(key)
	if e != nil {
		return e
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(9406162435001)`); e != nil {
			return e
		}
		var exists bool
		if e := tx.QueryRow(ctx, `SELECT to_regnamespace('vela') IS NOT NULL`).Scan(&exists); e != nil {
			return e
		}
		if exists {
			var ver int
			var id []byte
			if e := tx.QueryRow(ctx, `SELECT schema_version,key_id FROM vela.control WHERE singleton FOR UPDATE`).Scan(&ver, &id); e != nil {
				return e
			}
			if !bytes.Equal(id, s.mark) {
				return wrongDB
			}
			if ver == 1 || ver == 2 {
				upgrade := securitySQL
				if ver == 1 {
					upgrade = accountsSQL + "\n" + notificationsSQL + "\n" + upgrade
				}
				if _, err := tx.Exec(ctx, upgrade); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE vela.control SET schema_version=$1 WHERE singleton`, schemaVersion)
				return err
			}
			if ver != schemaVersion {
				return wrongDB
			}
			return nil
		}
		if _, e := tx.Exec(ctx, schemaSQL); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, `INSERT INTO vela.control(schema_version,key_id,store_id) VALUES($1,$2,$3)`, schemaVersion, s.mark, rand.Text())
		return e
	})
}
func openPostgres(ctx context.Context, pool *pgxpool.Pool, key []byte) (*Store, error) {
	s, e := newState(key)
	if e != nil {
		return nil, e
	}
	s.pool = pool
	if e = s.syncFromDB(ctx); e != nil {
		return nil, e
	}
	bg, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	wake := make(chan struct{}, 1)
	if pool.Config().MaxConns > 1 {
		s.stopped.Go(func() { s.listen(bg, wake) })
	}
	s.stopped.Go(func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-bg.Done():
				return
			case <-ticker.C:
			case <-wake:
			}
			ctx, cancel := context.WithTimeout(bg, 2500*time.Millisecond)
			err := s.syncFromDB(ctx)
			cancel()
			if err != nil && bg.Err() == nil && s.healthyAt.Swap(0) != 0 {
				slog.Error("PostgreSQL refresh failed", "code", dbCode(err))
			}
		}
	})
	return s, nil
}
func (s *Store) Close() {
	if s.cancel != nil {
		s.cancel()
		s.stopped.Wait()
	}
	s.healthyAt.Store(0)
}
func (s *Store) ready() bool {
	return s.pool == nil || time.Since(time.Unix(0, s.healthyAt.Load())) < 3*time.Second
}

// A dedicated connection keeps LISTEN session-local. Notifications never carry content.
// Polling also covers lost notifications, pooler session churn and reconnect gaps.
func (s *Store) listen(ctx context.Context, wake chan<- struct{}) {
	for ctx.Err() == nil {
		c, e := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
		if e == nil {
			_, e = c.Exec(ctx, `LISTEN vela_changes`)
			for e == nil {
				select {
				case wake <- struct{}{}:
				default:
				}
				_, e = c.WaitForNotification(ctx)
			}
			_ = c.Close(context.Background())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

type controlRow struct {
	generation             int64
	audit, proposal, event uint64
}

func (s *Store) cursor(ctx context.Context, tx pgx.Tx, lock bool) (controlRow, error) {
	q := controlSelect
	if lock {
		q += " FOR UPDATE"
	}
	var c controlRow
	var ver int
	var mark []byte
	var id string
	var writable bool
	if err := tx.QueryRow(ctx, q).Scan(&ver, &mark, &id, &c.generation, &c.audit, &c.proposal, &c.event, &writable); err != nil {
		return c, err
	}
	if !writable {
		s.healthyAt.Store(0)
		return c, offline
	}
	if ver != schemaVersion || !bytes.Equal(mark, s.mark) || id == "" || s.storeID != "" && s.storeID != id || c.generation < s.generation {
		s.healthyAt.Store(0)
		return c, wrongDB
	}
	if s.storeID == "" {
		s.storeID = id
	}
	return c, nil
}
func (s *Store) atLeast(n int64) bool {
	if n <= 0 {
		return true
	}
	s.visibility.RLock()
	defer s.visibility.RUnlock()
	return s.generation >= n
}
func (s *Store) syncFromDB(ctx context.Context) error { return s.refresh(ctx, 0, true) }
func (s *Store) refresh(ctx context.Context, minimum int64, strong bool) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	if !strong && s.generation >= minimum {
		return nil
	}
	e := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		c, e := s.cursor(ctx, tx, false)
		if e != nil {
			return e
		}
		return s.catchUp(ctx, tx, c.generation)
	})
	if e == nil {
		s.healthyAt.Store(time.Now().UnixNano())
	}
	return e
}

type cacheChange struct {
	full   bool
	heads  map[Key]*Snapshot
	gray   map[Key]*Gray
	spaces map[string]SpaceInfo
	grants map[string]tokenInfo
}

func newDelta() cacheChange {
	return cacheChange{heads: make(map[Key]*Snapshot), gray: make(map[Key]*Gray), spaces: make(map[string]SpaceInfo)}
}
func (s *Store) publish(d cacheChange, generation int64) {
	// New heads are still private. Never modify a published snapshot or retain old bodies in a secondary cache.
	for _, snap := range d.heads {
		if !snap.Deleted {
			snap.wireDigest = new(wireDigest)
		}
	}
	s.visibility.Lock()
	grantsChanged := d.grants != nil
	for id, n := range d.spaces {
		if old, ok := s.namespaces[id]; ok && old.Archived != n.Archived {
			grantsChanged = true
			break
		}
	}
	if d.full {
		s.current = d.heads
		s.gray = d.gray
		s.namespaces = d.spaces
	} else {
		maps.Copy(s.current, d.heads)
		maps.Copy(s.namespaces, d.spaces)
		for k, v := range d.gray {
			if v == nil {
				delete(s.gray, k)
			} else {
				s.gray[k] = v
			}
		}
	}
	if d.grants != nil {
		s.tokens = d.grants
	}
	s.generation = generation
	s.visibility.Unlock()
	if grantsChanged {
		s.disconnectInvalid()
	}
	for k := range d.heads {
		s.hub.signal(k)
	}
	for k := range d.gray {
		if d.heads[k] == nil {
			s.hub.signal(k)
		}
	}
}
func (s *Store) catchUp(ctx context.Context, tx pgx.Tx, target int64) error {
	if target == s.generation {
		return nil
	}
	d := newDelta()
	d.full = s.generation < 0 || target-s.generation > 4096
	changed := map[string]bool{}
	grants := false
	if !d.full {
		rows, e := tx.Query(ctx, `SELECT generation,keys,grants_changed FROM vela.changes WHERE generation>$1 AND generation<=$2 ORDER BY generation`, s.generation, target)
		if e != nil {
			return e
		}
		next := s.generation
		var generation int64
		var keys []string
		var reload bool
		_, e = pgx.ForEachRow(rows, []any{&generation, &keys, &reload}, func() error {
			next++
			if generation != next {
				d.full = true
			}
			grants = grants || reload
			for _, k := range keys {
				changed[k] = true
			}
			return nil
		})
		if e != nil {
			return e
		}
		if next != target {
			d.full = true
		}
	}
	if d.full || grants {
		var e error
		d.grants, e = loadGrants(ctx, tx)
		if e != nil {
			return e
		}
	}
	rows, e := tx.Query(ctx, `SELECT id,name,version,require_approval,archived_at,affected FROM vela.namespaces`)
	if e != nil {
		return e
	}
	for rows.Next() {
		var n SpaceInfo
		if e := rows.Scan(&n.ID, &n.Name, &n.Version, &n.RequireApproval, &n.ArchivedAt, &n.Affected); e != nil {
			rows.Close()
			return e
		}
		n.Archived = n.ArchivedAt != nil
		d.spaces[n.ID] = n
	}
	if e = rows.Err(); e != nil {
		return e
	}
	if n, ok := d.spaces["public"]; !ok || n.Archived {
		return errors.New("default namespace unavailable")
	}
	if d.full || len(changed) > 0 {
		query := `SELECT h.namespace,h.group_name,h.data_id,h.version,r.meta,r.body,g.payload FROM vela.heads h JOIN vela.revisions r USING(namespace,group_name,data_id,version) LEFT JOIN vela.gray g USING(namespace,group_name,data_id)`
		var args []any
		if !d.full {
			ns, groups, ids := []string{}, []string{}, []string{}
			for name := range changed {
				parts := strings.Split(name, "/")
				if len(parts) != 3 {
					return wrongDB
				}
				ns = append(ns, parts[0])
				groups = append(groups, parts[1])
				ids = append(ids, parts[2])
			}
			query += ` JOIN unnest($1::text[],$2::text[],$3::text[]) AS wanted(namespace,group_name,data_id) USING(namespace,group_name,data_id)`
			args = []any{ns, groups, ids}
		}
		rows, e = tx.Query(ctx, query, args...)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var meta, body, payload []byte
			var k Key
			var ver uint64
			if e := rows.Scan(&k.Namespace, &k.Group, &k.DataID, &ver, &meta, &body, &payload); e != nil {
				return e
			}
			v, e := s.decodeRevision(meta, body)
			if e != nil {
				return e
			}
			if v.Key != k || v.Version != ver || d.spaces[k.Namespace].Archived && !v.Deleted {
				return wrongDB
			}
			d.heads[k] = v
			if payload != nil {
				var g Gray
				raw, e := s.decode(grayBucket, []byte(k.String()), payload)
				if e != nil {
					return e
				}
				if json.Unmarshal(raw, &g) != nil || g.Candidate.Key != k || g.Candidate.Version != ver || v.Deleted || digest(g.Candidate.Content) != g.Candidate.Hash {
					return wrongDB
				}
				d.gray[k] = &g
			} else if !d.full {
				d.gray[k] = nil
			}
		}
		if e = rows.Err(); e != nil {
			return e
		}
		if !d.full && len(d.heads) != len(changed) {
			return wrongDB
		}
	}
	s.publish(d, target)
	return nil
}

// Writes are ordered by the single control row. Never use a sequence as a
// commit cursor: concurrent transactions could commit out of sequence.
type writeTx struct {
	store *Store
	pgx.Tx
	ctx context.Context
	controlRow
	cacheChange
	batch pgx.Batch
}
type writeGuard struct {
	ctx   context.Context
	check func(context.Context, pgx.Tx) error
}

func (s *Store) update(fn func(*writeTx) error, guards ...writeGuard) error {
	parent := context.Background()
	if len(guards) > 0 {
		parent = guards[0].ctx
	}
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if e != nil {
		return offline
	}
	defer tx.Rollback(context.Background())
	c, e := s.cursor(ctx, tx, true)
	if e != nil {
		return e
	}
	if e = s.catchUp(ctx, tx, c.generation); e != nil {
		return e
	}
	if len(guards) > 0 && guards[0].check != nil {
		if err := guards[0].check(ctx, tx); err != nil {
			return err
		}
	}
	w := &writeTx{store: s, Tx: tx, ctx: ctx, controlRow: c, cacheChange: newDelta()}
	if e = fn(w); e != nil {
		return e
	}
	w.generation++
	keys := make([]string, 0, len(w.heads)+len(w.gray))
	for k := range w.heads {
		keys = append(keys, k.String())
	}
	for k := range w.gray {
		if w.heads[k] == nil {
			keys = append(keys, k.String())
		}
	}
	w.batch.Queue(`UPDATE vela.control SET generation=$1,audit_seq=$2,proposal_seq=$3,event_seq=$4 WHERE singleton`, w.generation, w.audit, w.proposal, w.event)
	w.batch.Queue(`INSERT INTO vela.changes(generation,keys,grants_changed) VALUES($1,$2,$3)`, w.generation, keys, w.grants != nil)
	if w.generation%512 == 0 {
		w.batch.Queue(`DELETE FROM vela.changes WHERE generation<=$1`, w.generation-8192)
	}
	w.batch.Queue(`SELECT pg_notify('vela_changes',$1)`, fmt.Sprint(w.generation))
	if e = tx.SendBatch(ctx, &w.batch).Close(); e != nil {
		return e
	}
	if e = tx.Commit(ctx); e != nil {
		return offline
	}
	s.publish(w.cacheChange, w.generation)
	s.healthyAt.Store(time.Now().UnixNano())
	return nil
}
