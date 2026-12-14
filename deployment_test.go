package main

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Explicitly verify the transactional notification on a different native
// backend, independently of the fallback poller. No production connection.
func TestNativeNotification(t *testing.T) {
	if isolatedPool != nil {
		t.Skip("requires independent native PostgreSQL sessions")
	}
	s := storeFor(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	listener, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(dbCode(err))
	}
	defer listener.Close(context.Background())
	if _, err = listener.Exec(ctx, "LISTEN vela_changes"); err != nil {
		t.Fatal(dbCode(err))
	}
	put(t, s, testKey, 0, "first")
	n, err := listener.WaitForNotification(ctx)
	if err != nil {
		t.Fatal(dbCode(err))
	}
	if n.Channel != "vela_changes" || n.Payload != "1" || n.PID == listener.PgConn().PID() {
		t.Fatal("missing independent commit notification")
	}
	var nChanges int
	if err = listener.QueryRow(ctx, "SELECT count(*) FROM vela.changes WHERE generation=1").Scan(&nChanges); err != nil || nChanges != 1 {
		t.Fatal("journal must be visible before notification")
	}
}

func TestBackupAdmissionAndCancellation(t *testing.T) {
	a := &api{store: storeFor(t)}
	req := httptest.NewRequest("GET", "/v1/backup", nil)
	a.backingUp.Store(true)
	w := httptest.NewRecorder()
	a.backup(w, req)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatal("parallel snapshots must be limited")
	}
	a.backingUp.Store(false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w = httptest.NewRecorder()
	a.backup(w, req.WithContext(ctx))
	if w.Code != 503 || a.backingUp.Load() {
		t.Fatal("canceled snapshot retained a slot or returned a file")
	}
	w = httptest.NewRecorder()
	a.backup(w, req)
	if w.Code != 200 || w.Body.Len() == 0 || a.backingUp.Load() {
		t.Fatal("snapshot failed to recover")
	}
}
