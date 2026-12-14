package main

import (
	"context"
	"crypto/md5"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// The SDK expects HTTP at server-addr and gRPC at the same host, port + 1000.
// Binding both before serving prevents a deceptive HTTP-only partial startup.
type nacosSockets struct{ httpLn, rpcLn net.Listener }

func bindNacos(addr string, secure bool) (*nacosSockets, error) {
	if _, err := md5.New().Write(nil); err != nil {
		return nil, errors.New("Nacos SDK requires MD5 checksums, disabled in this runtime")
	}
	host, port, e := net.SplitHostPort(addr)
	if e != nil {
		return nil, errors.New("invalid -nacos-listen address")
	}
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 64535 {
		return nil, errors.New("invalid Nacos SDK port")
	}
	if !secure && host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("non-loopback Nacos endpoints require TLS or -behind-tls-proxy")
	}
	ln, e := net.Listen("tcp", net.JoinHostPort(host, port))
	if e != nil {
		return nil, e
	}
	local := ln.Addr().(*net.TCPAddr)
	if !secure && !local.IP.IsLoopback() {
		ln.Close()
		return nil, errors.New("non-loopback Nacos endpoints require TLS or -behind-tls-proxy")
	}
	rpc, e := net.ListenTCP("tcp", &net.TCPAddr{IP: local.IP, Port: local.Port + 1000, Zone: local.Zone})
	if e != nil {
		ln.Close()
		return nil, fmt.Errorf("Nacos gRPC bind: %w", e)
	}
	return &nacosSockets{ln, rpc}, nil
}
func (l *nacosSockets) close() { l.httpLn.Close(); l.rpcLn.Close() }
func (g *nacosGateway) serve(ctx context.Context, l *nacosSockets, cert, key string, done chan<- error) (func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	var opts []grpc.ServerOption
	web := &http.Server{Handler: g.httpHandler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 55 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	if cert != "" {
		pair, e := tls.LoadX509KeyPair(cert, key)
		if e != nil {
			cancel()
			return nil, errors.New("invalid Nacos TLS credentials")
		}
		web.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
		opts = append(opts, grpc.Creds(credentials.NewTLS(web.TLSConfig.Clone())))
	}
	rpc := g.rpcServer(opts...)
	go func() {
		if cert != "" {
			done <- web.ServeTLS(l.httpLn, "", "")
		} else {
			done <- web.Serve(l.httpLn)
		}
	}()
	go func() { done <- rpc.Serve(l.rpcLn) }()
	return func() {
		cancel()
		rpc.Stop()
		wait, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if web.Shutdown(wait) != nil {
			web.Close()
		}
	}, nil
}
