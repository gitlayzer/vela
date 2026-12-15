package main

import (
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

//go:embed VERSION
var versionFile string

var version = strings.TrimSpace(versionFile)

func dbCode(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	if errors.Is(err, wrongDB) {
		return wrongDB.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return fmt.Sprintf("%T", err)
}
func main() {
	if err := run(); err != nil {
		slog.Error("vela", "error", err)
		os.Exit(1)
	}
}
func postgresConfig(raw string) (*pgxpool.Config, error) {
	u, e := url.Parse(raw)
	if e != nil || u == nil || (u.Scheme != "postgresql" && u.Scheme != "postgres") || u.Hostname() == "" || u.User.Username() == "" || len(u.Path) < 2 || strings.Contains(u.Path[1:], "/") {
		return nil, errors.New("VELA_DATABASE_URL must specify a PostgreSQL host, role and explicit database name")
	}
	q, e := url.ParseQuery(u.RawQuery)
	if e != nil {
		return nil, errors.New("invalid database URL options")
	}
	for k, v := range q {
		switch k {
		case "sslmode", "sslrootcert", "sslcert", "sslkey", "pool_max_conns", "pool_min_conns":
		default:
			return nil, errors.New("unsupported database URL parameter")
		}
		if len(v) != 1 {
			return nil, errors.New("ambiguous database URL options")
		}
	}
	if q.Get("sslmode") == "" {
		q.Set("sslmode", "verify-full")
	}
	if q.Get("sslmode") != "verify-full" && !(q.Get("sslmode") == "disable" && net.ParseIP(u.Hostname()).IsLoopback()) {
		return nil, errors.New("require sslmode=verify-full for remote PostgreSQL")
	}
	if u.Fragment != "" || strings.Contains(u.Host, ",") || strings.TrimSpace(u.Path[1:]) == "" {
		return nil, errors.New("require one explicit PostgreSQL endpoint and database, without a URL fragment")
	}
	if !q.Has("pool_max_conns") {
		q.Set("pool_max_conns", "24")
	}
	q.Set("target_session_attrs", "read-write")
	u.RawQuery = q.Encode()
	cfg, e := pgxpool.ParseConfig(u.String())
	if e != nil || cfg.MaxConns < 1 || cfg.MaxConns > 256 || cfg.MinConns < 0 || cfg.MinConns > cfg.MaxConns {
		return nil, errors.New("invalid database pool or TLS configuration")
	}
	cfg.ConnConfig.RuntimeParams["client_encoding"] = "UTF8"
	cfg.AfterConnect = func(_ context.Context, c *pgx.Conn) error {
		if c.PgConn().ParameterStatus("server_encoding") != "UTF8" {
			return errors.New("PostgreSQL must use UTF8 server encoding")
		}
		return nil
	}
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.ConnConfig.RuntimeParams["application_name"] = "vela"
	cfg.ConnConfig.RuntimeParams["search_path"] = "pg_catalog"
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "60000"
	cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "60000"
	cfg.ConnConfig.RuntimeParams["synchronous_commit"] = "on"
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.MaxConnLifetime = 45 * time.Minute
	cfg.MaxConnLifetimeJitter = 5 * time.Minute
	cfg.HealthCheckPeriod = 15 * time.Second
	return cfg, nil
}
func run() error {
	addr := flag.String("listen", "127.0.0.1:8790", "HTTP(S) listen address")
	sdkAddr := flag.String("nacos-listen", "", "optional Nacos config HTTP address, e.g. 127.0.0.1:8848 (also opens gRPC at port + 1000)")
	sdkUsers := flag.Bool("nacos-users", false, "also accept Vela user logins on the Nacos ingress; default named read-only app credentials only")
	directAuth := flag.Bool("nacos-direct-auth", false, "allow legacy SDK credentials on each HTTP request (requires redacted proxy logs)")
	sdkWrites := flag.Bool("nacos-writes", false, "allow Nacos publish/delete by authorized publishers; requires -nacos-users")
	cert := flag.String("tls-cert", "", "HTTPS certificate chain")
	tlsKey := flag.String("tls-key", "", "HTTPS private key file")
	proxy := flag.Bool("behind-tls-proxy", false, "explicitly allow private HTTP behind a TLS reverse proxy")
	migrateOnly := flag.Bool("migrate", false, "install or check the PostgreSQL schema, then exit")
	check := flag.Bool("check", false, "verify PostgreSQL state and full history, then exit")
	restore := flag.String("restore", "", "restore encrypted archive into an empty database without schema vela, then exit")
	legacy := flag.String("import-v1", "", "import an encrypted v1 migration archive into a database without schema vela, then exit")
	var o options
	flag.Int64Var(&o.maxStreams, "max-streams", 10000, "maximum concurrent SSE streams and separate Nacos stream limit")
	flag.Parse()
	o.behindTLSProxy = *proxy
	actions := 0
	for _, v := range []bool{*check, *migrateOnly, *restore != "", *legacy != ""} {
		if v {
			actions++
		}
	}
	if flag.NArg() != 0 || o.maxStreams < 1 || (*cert == "") != (*tlsKey == "") || actions > 1 {
		return errors.New("invalid flags, see -help")
	}
	if ((*sdkUsers || *directAuth) && *sdkAddr == "") || (*sdkWrites && !*sdkUsers) {
		return errors.New("-nacos-writes requires -nacos-users, and -nacos-users / -nacos-direct-auth require -nacos-listen")
	}
	key, e := hex.DecodeString(os.Getenv("VELA_DATA_KEY"))
	if e != nil || len(key) != 32 {
		return errors.New("VELA_DATA_KEY must be 64 hex digits of random key material")
	}
	if _, e = newState(key); e != nil {
		return e
	}
	cfg, e := postgresConfig(os.Getenv("VELA_DATABASE_URL"))
	if e != nil {
		return e
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return errors.New("database pool setup failed")
	}
	defer pool.Close()
	timeout, stop := context.WithTimeout(ctx, 2*time.Minute)
	defer stop()
	if *migrateOnly {
		if e = migrate(timeout, pool, key); e != nil {
			return fmt.Errorf("migration failed (%s)", dbCode(e))
		}
		return nil
	}
	if *legacy != "" {
		f, err := os.Open(*legacy)
		if err != nil {
			return errors.New("cannot open v1 archive")
		}
		defer f.Close()
		if e = importLegacy(ctx, pool, key, f); e != nil {
			return fmt.Errorf("v1 migration failed (%s), check input, key and empty target", dbCode(e))
		}
		return nil
	}
	if *restore != "" {
		f, err := os.Open(*restore)
		if err != nil {
			return errors.New("cannot open backup")
		}
		defer f.Close()
		if e = restoreBackup(ctx, pool, key, f); e != nil {
			return fmt.Errorf("restore failed (%s), check backup, key and empty target", dbCode(e))
		}
		return nil
	}
	s, e := openPostgres(timeout, pool, key)
	if e != nil {
		return fmt.Errorf("cannot load PostgreSQL state (%s), check connection, TLS, migration and data key", dbCode(e))
	}
	defer s.Close()
	if *check {
		if e = s.readBackup(ctx, nil); e != nil {
			return fmt.Errorf("verification failed (%s)", dbCode(e))
		}
		return nil
	}
	o.reader = os.Getenv("VELA_READ_TOKEN")
	if o.reader != "" && (len(o.reader) < 24 || strings.HasPrefix(o.reader, sessionPrefix)) {
		return errors.New("optional VELA_READ_TOKEN must be at least 24 bytes and not start with vs1_")
	}
	publicURL := strings.TrimSuffix(os.Getenv("VELA_PUBLIC_URL"), "/")
	if publicURL != "" {
		u, err := url.Parse(publicURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || publicURL != "https://"+u.Host {
			return errors.New("VELA_PUBLIC_URL must be an HTTPS origin without credentials, path, query or fragment")
		}
	}
	if _, err := console.ReadFile("public/index.html"); err != nil {
		return errors.New("missing frontend build, run npm run build in frontend before compiling Go")
	}
	if *sdkAddr != "" {
		o.nacos = newNacosGateway(s, *sdkUsers, *sdkWrites, o.maxStreams)
		if *directAuth {
			o.nacos.direct = newDirectSessions()
		}
	}
	srv := &http.Server{Addr: *addr, Handler: handler(s, o), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 45 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}, BaseContext: func(net.Listener) context.Context { return ctx }}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	if *cert == "" && !*proxy && !ln.Addr().(*net.TCPAddr).IP.IsLoopback() {
		return errors.New("non-loopback HTTP requires TLS or explicit -behind-tls-proxy")
	}
	var sdk *nacosSockets
	if *sdkAddr != "" {
		sdk, err = bindNacos(*sdkAddr, *cert != "" || *proxy)
		if err != nil {
			return err
		}
		defer sdk.close()
	}
	if err := s.bootstrapAdmin(timeout, slog.Default()); err != nil {
		return fmt.Errorf("cannot initialize administrator (%s)", dbCode(err))
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	s.stopped.Go(func() { s.runNotifications(workerCtx, publicURL) })
	done := make(chan error, 3)
	if sdk != nil {
		stopSDK, e := o.nacos.serve(ctx, sdk, *cert, *tlsKey, done)
		if e != nil {
			return e
		}
		defer stopSDK()
		slog.Info("Nacos configuration ingress", "http", sdk.httpLn.Addr(), "grpc", sdk.rpcLn.Addr(), "users", *sdkUsers, "writes", *sdkWrites, "directAuth", *directAuth)
	}
	slog.Info("Vela "+version+" PostgreSQL", "listen", ln.Addr(), "tls", *cert != "")
	go func() {
		if *cert != "" {
			done <- srv.ServeTLS(ln, *cert, *tlsKey)
		} else {
			done <- srv.Serve(ln)
		}
	}()
	var serveErr error
	select {
	case serveErr = <-done:
		cancel()
	case <-ctx.Done():
	}
	deadline, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	shutdownErr := srv.Shutdown(deadline)
	if shutdownErr != nil {
		_ = srv.Close()
	}
	return errors.Join(serveErr, shutdownErr)
}
