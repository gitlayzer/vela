package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Only the test runner can provision databases. Never use the service URL here.
var isolatedPool func(testing.TB) *pgxpool.Pool

func testPool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	if isolatedPool != nil {
		return isolatedPool(t)
	}
	raw := os.Getenv("VELA_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("requires VELA_TEST_DATABASE_URL for disposable PostgreSQL integration databases")
	}
	cfg, e := postgresConfig(raw)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	admin, e := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if e != nil {
		t.Fatal(dbCode(e))
	}
	t.Cleanup(func() { admin.Close(ctx) })
	name := "vela_test_" + strings.ToLower(rand.Text())
	ident := pgx.Identifier{name}.Sanitize()
	if _, e = admin.Exec(ctx, "CREATE DATABASE "+ident+" TEMPLATE template0"); e != nil {
		t.Fatal(dbCode(e))
	}
	t.Cleanup(func() {
		if _, e := admin.Exec(ctx, "DROP DATABASE "+ident+" WITH (FORCE)"); e != nil {
			t.Errorf("clean up %s: %s", name, dbCode(e))
		}
	})
	cfg.ConnConfig.Database = name
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(dbCode(e))
	}
	t.Cleanup(pool.Close)
	return pool
}
func testStore(t testing.TB, key []byte) *Store {
	t.Helper()
	p := testPool(t)
	ctx := context.Background()
	if err := migrate(ctx, p, key); err != nil {
		t.Fatal(err)
	}
	s, e := openPostgres(ctx, p, key)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(s.Close)
	return s
}
func TestDatabaseURL(t *testing.T) {
	for _, u := range []string{"", "postgresql://user@db:5432", "postgresql://user@db/db?sslmode=disable", "postgresql://user@db/db?sslmode=require", "postgresql://user@db/db?host=localhost", "postgresql://user@db/db?password=secret", "postgresql://user@db/db?sslmode=prefer&sslmode=verify-full", "postgresql://user@db/db#discarded", "postgresql://user@db/%20", "postgresql://user@db/db?pool_min_conns=-1", "postgresql://user@db/db?pool_max_conns=257", "postgresql://user@db/db?pool_max_conns=1&pool_min_conns=2", "postgresql://user@db/db?target_session_attrs=any"} {
		if _, e := postgresConfig(u); e == nil || strings.Contains(e.Error(), "secret") {
			t.Error("unsafe connection accepted or leaked")
		}
	}
	for _, u := range []string{"postgresql://user@127.0.0.1/db?sslmode=disable", "postgresql://user@db/db"} {
		if _, e := postgresConfig(u); e != nil {
			t.Fatal(e)
		}
	}
}
func TestPGCleanInstall(t *testing.T) {
	s := storeFor(t)
	ctx := context.Background()
	mustOK(t, migrate(ctx, s.pool, s.dataKey))
	if err := migrate(ctx, s.pool, bytes.Repeat([]byte{64}, 32)); !errors.Is(err, wrongDB) {
		t.Fatal(err)
	}
	if len(s.namespaces) != 1 || len(s.current) != 0 || len(s.tokens) != 0 || s.namespaces["public"].Version != 1 {
		t.Fatal("unexpected initial state")
	}
	h := handlerFor(s)
	for _, path := range []string{"/v1/spaces", "/v1/tokens", "/v1/configs/public/g/k", "/v1/backup"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 401 {
			t.Fatal(path, w.Code)
		}
	}
}
func TestPostgresReplicas(t *testing.T) {
	a := storeFor(t)
	ctx := context.Background()
	b, err := openPostgres(ctx, a.pool, a.dataKey)
	mustOK(t, err)
	defer b.Close()
	v := put(t, a, testKey, 0, "A")
	deadline := time.Now().Add(5 * time.Second)
	for b.get(testKey) == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if b.get(testKey) == nil {
		t.Fatal("replica failed to refresh")
	}
	var wg sync.WaitGroup
	results := make(chan error, 24)
	for i := range 24 {
		s := []*Store{a, b}[i%2]
		wg.Go(func() {
			_, e := s.change(testKey, "publish", "admin", Change{Expected: &v.Version, Content: ptr(fmt.Sprint(i)), Format: "text"})
			results <- e
		})
	}
	wg.Wait()
	close(results)
	wins := 0
	for e := range results {
		if e == nil {
			wins++
		} else if !errors.Is(e, conflict) {
			t.Fatal(e)
		}
	}
	if wins != 1 {
		t.Fatalf("expected 1 CAS winner got %d", wins)
	}
	mustOK(t, b.syncFromDB(ctx))
	if b.get(testKey).Version != 2 {
		t.Fatal("commits missing")
	}
	// Stop consuming notifications, then remove all journal entries. A full rescan
	// must recover the latest head, gray selection and grant revocation together.
	info, secret, e := a.mintToken(Principal{"scoped", "app", []string{"public"}}, nil)
	mustOK(t, e)
	mustOK(t, b.syncFromDB(ctx))
	k := tokenKey{b, digest(secret)}
	if _, ok := k.lookup(); !ok {
		t.Fatal("missing grant")
	}
	b.cancel()
	b.stopped.Wait()
	mustOK(t, a.revokeToken(info.ID))
	put(t, a, testKey, 2, "C")
	_, e = a.rollout(testKey, "gray", "admin", grayInput{Change: Change{Expected: ptr(uint64(3)), Format: "text", Content: ptr("D")}, GrayRevision: ptr(uint64(0)), Percent: 100})
	mustOK(t, e)
	if _, e = a.pool.Exec(ctx, "DELETE FROM vela.changes"); e != nil {
		t.Fatal(e)
	}
	_, e = b.change(testKey, "delete", "scoped", Change{Expected: ptr(uint64(3))}, writeGuard{ctx: ctx, check: func(context.Context, pgx.Tx) error {
		if _, ok := k.lookup(); !ok {
			return forbidden
		}
		return nil
	}})
	if !errors.Is(e, forbidden) {
		t.Fatal("revoked in-flight write", e)
	}
	if b.effective(testKey, "x").Content != "D" || b.get(testKey).Content != "C" {
		t.Fatal("gap recovery failed")
	}
	if _, ok := k.lookup(); ok {
		t.Fatal("grant resurrected")
	}
	mustOK(t, b.verify())
}
