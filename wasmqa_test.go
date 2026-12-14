//go:build wasmqa

package main

import (
	"context"
	"crypto/rand"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func init()                                   { isolatedPool = wasmTestPool }
func wasmTestPool(t testing.TB) *pgxpool.Pool { return openWasmPool(t, "") }

// The browser can abort a request and pgx can retire a connection at any time.
// Reconnect to the same per-test database and serialize child lifetimes, since
// PGlite only supports a single backend. Short unit tests can stay in memory.
func browserPool(t testing.TB) *pgxpool.Pool { return openWasmPool(t, t.TempDir()) }
func openWasmPool(t testing.TB, directory string) *pgxpool.Pool {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg, e := postgresConfig("postgresql://postgres@127.0.0.1/postgres?sslmode=disable&pool_max_conns=1")
	if e != nil {
		t.Fatal(e)
	}
	slot := make(chan struct{}, 1)
	var children sync.WaitGroup
	t.Cleanup(func() { cancel(); children.Wait() })
	cfg.ConnConfig.DialFunc = func(dial context.Context, _, _ string) (net.Conn, error) {
		select {
		case slot <- struct{}{}:
		case <-dial.Done():
			return nil, dial.Err()
		}
		client, engine := net.Pipe()
		cmd := exec.CommandContext(ctx, "node", "e2e/engine.cjs", directory)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot")}
		cmd.Stderr = os.Stderr
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		if e := cmd.Start(); e != nil {
			<-slot
			client.Close()
			engine.Close()
			return nil, e
		}
		children.Add(1)
		go func() {
			defer children.Done()
			defer func() { <-slot }()
			defer engine.Close()
			defer cmd.Wait()
			defer in.Close()
			backend := pgproto3.NewBackend(engine, engine)
			if _, e := backend.ReceiveStartupMessage(); e != nil {
				return
			}
			backend.Send(&pgproto3.AuthenticationOk{})
			backend.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
			backend.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
			backend.Send(&pgproto3.ParameterStatus{Name: "server_encoding", Value: "UTF8"})
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if backend.Flush() != nil {
				return
			}
			go func() { io.Copy(in, engine); in.Close() }()
			io.Copy(engine, out)
			// Drain any response to a canceled request so the engine can close cleanly.
			engine.Close()
			in.Close()
			io.Copy(io.Discard, out)
		}()
		return client, nil
	}
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(pool.Close)
	return pool
}
func TestBrowserPoolReconnect(t *testing.T) {
	pool := browserPool(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `CREATE TABLE reconnect_probe AS SELECT 42 AS value`); err != nil {
		t.Fatal(err)
	}
	pool.Reset()
	var value int
	if err := pool.QueryRow(ctx, `SELECT value FROM reconnect_probe`).Scan(&value); err != nil || value != 42 {
		t.Fatalf("lost test database after reconnect: value=%d err=%v", value, err)
	}
}

func TestConsoleAcceptance(t *testing.T) {
	if os.Getenv("VELA_QA_BROWSER") != "1" {
		t.Skip("browser test only")
	}
	pool := browserPool(t)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), pool, key); err != nil {
		t.Fatal(err)
	}
	s := openExistingFor(t, pool, key)
	port := os.Getenv("VELA_QA_PORT")
	if port == "" {
		port = "8793"
	}
	if port != "8793" && port != "8795" && port != "8796" && port != "8797" && port != "8798" {
		t.Fatal("unsupported QA port")
	}
	var logOut io.Writer = os.Stderr
	if path := os.Getenv("VELA_QA_LOG"); path != "" {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		mustOK(t, err)
		defer f.Close()
		logOut = f
	}
	mustOK(t, s.bootstrapAdmin(t.Context(), slog.New(slog.NewJSONHandler(logOut, nil))))
	// QA never uses a network transport, even when a valid robot URL was bound.
	workerCtx, stop := context.WithCancel(t.Context())
	defer stop()
	s.stopped.Go(func() { s.runNotificationWorker(workerCtx, "https://console.example.invalid", qaTransport{}) })
	opts := options{maxStreams: 2048}
	if os.Getenv("VELA_QA_NACOS") == "1" && port == "8795" {
		l, e := bindNacos("127.0.0.1:8848", false)
		mustOK(t, e)
		defer l.close()
		opts.nacos = newNacosGateway(s, true, true, opts.maxStreams)
		opts.nacos.direct = newDirectSessions()
		stop, e := opts.nacos.serve(t.Context(), l, "", "", make(chan error, 2))
		mustOK(t, e)
		defer stop()
		t.Log("Nacos QA on loopback only, HTTP 8848, gRPC 9848")
	}
	srv := http.Server{Addr: "127.0.0.1:" + port, Handler: handler(s, opts), ReadHeaderTimeout: 5 * time.Second}
	t.Fatal(srv.ListenAndServe())
}

type qaTransport struct{}

func (qaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0}`)), Request: req}, nil
}
