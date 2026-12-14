package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/nacos-group/nacos-sdk-go/v2/api/grpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func sdkRPCPacket(kind, token string, msg sdkJSON) *pb.Payload {
	p := sdkPayload(kind, msg)
	p.Metadata.Headers = map[string]string{"accessToken": token}
	return p
}
func sdkDo(t *testing.T, ctx context.Context, c *grpc.ClientConn, kind, token string, msg sdkJSON, code int) sdkJSON {
	t.Helper()
	msg["requestId"] = "test-request"
	res, e := pb.NewRequestClient(c).Request(ctx, sdkRPCPacket(kind, token, msg))
	mustOK(t, e)
	var reply sdkJSON
	mustOK(t, json.Unmarshal(res.Body.Value, &reply))
	if reply["requestId"] != "test-request" || reply["errorCode"] != float64(code) || (code == 0) != (reply["resultCode"] == float64(200)) {
		t.Fatalf("%s: expected code %d, got %v", kind, code, reply["errorCode"])
	}
	return reply
}
func sdkConn(t *testing.T, addr string, cred credentials.TransportCredentials) *grpc.ClientConn {
	t.Helper()
	c, e := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(cred), grpc.WithNoProxy())
	mustOK(t, e)
	t.Cleanup(func() { c.Close() })
	return c
}
func TestNacosTLS(t *testing.T) {
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	pair := fixture.TLS.Certificates[0]
	key, e := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	mustOK(t, e)
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	mustOK(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), 0600))
	mustOK(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600))
	s := storeFor(t)
	g := newNacosGateway(s, false, false, 5)
	_, token := sdkApp(t, s, g)
	l := nacosTestSockets(t, "127.0.0.1:0")
	done := make(chan error, 2)
	if _, e = g.serve(t.Context(), l, certFile, certFile, done); e == nil {
		t.Fatal("invalid TLS key admitted")
	}
	stop, e := g.serve(t.Context(), l, certFile, keyFile, done)
	mustOK(t, e)
	defer stop()
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	c := sdkConn(t, l.rpcLn.Addr().String(), credentials.NewTLS(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if sdkDo(t, ctx, c, "ServerCheckRequest", "", sdkJSON{}, 0)["connectionId"] == "" {
		t.Fatal("no connection id")
	}
	sdkDo(t, ctx, c, "HealthCheckRequest", "", sdkJSON{}, 0)
	sdkDo(t, ctx, c, "InstanceRequest", token, sdkJSON{}, 400)
	query := sdkJSON{"dataId": "current"}
	sdkDo(t, ctx, c, "ConfigQueryRequest", token, query, 300)
	sdkDo(t, ctx, c, "ConfigQueryRequest", testAdmin, query, 403)
	sdkDo(t, ctx, c, "ConfigPublishRequest", token, sdkJSON{"dataId": "current", "content": "x"}, 403)
	sdkDo(t, ctx, c, "ConfigPublishRequest", token, sdkJSON{"dataId": "current", "grayName": "preview", "content": "x"}, 400)
	sdkDo(t, ctx, c, "ConfigRemoveRequest", token, sdkJSON{"dataId": "current", "additionMap": sdkJSON{"betaIps": "localhost"}}, 400)
	snap := put(t, s, nacosKey{DataID: "current"}.key(), 0, "风帆\n")
	if sdkDo(t, ctx, c, "ConfigQueryRequest", token, query, 0)["content"] != snap.Content {
		t.Fatal("grpc query")
	}
	query["localMd5"] = nacosMD5(snap)
	if _, ok := sdkDo(t, ctx, c, "ConfigQueryRequest", token, query, 304)["content"]; ok {
		t.Fatal("sent unchanged body")
	}
	r, e := http.NewRequestWithContext(ctx, "GET", "https://"+l.httpLn.Addr().String()+"/nacos/v1/cs/configs?dataId=current", nil)
	mustOK(t, e)
	r.Header.Set("Authorization", "Bearer "+token)
	resp, e := fixture.Client().Do(r)
	mustOK(t, e)
	defer resp.Body.Close()
	b, e := io.ReadAll(resp.Body)
	mustOK(t, e)
	if resp.StatusCode != 200 || resp.TLS == nil || string(b) != snap.Content {
		t.Fatal("HTTPS query")
	}
}
func TestNacosStreamIsolation(t *testing.T) {
	s := storeFor(t)
	g := newNacosGateway(s, false, false, 3)
	app, token := sdkApp(t, s, g)
	l := nacosTestSockets(t, "127.0.0.1:0")
	stop, e := g.serve(t.Context(), l, "", "", make(chan error, 2))
	mustOK(t, e)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	type stream = grpc.BidiStreamingClient[pb.Payload, pb.Payload]
	open := func(k nacosKey) (*grpc.ClientConn, stream, sdkJSON) {
		c := sdkConn(t, l.rpcLn.Addr().String(), insecure.NewCredentials())
		st, e := pb.NewBiRequestStreamClient(c).RequestBiStream(ctx)
		mustOK(t, e)
		mustOK(t, st.Send(sdkPayload("ConnectionSetupRequest", sdkJSON{})))
		m := sdkJSON{"listen": true, "configListenContexts": []nacosListen{{k, ""}}}
		for range 2 {
			sdkDo(t, ctx, c, "ConfigBatchListenRequest", token, m, 0)
		}
		return c, st, m
	}
	a := nacosKey{DataID: "left"}
	b := nacosKey{DataID: "right"}
	ca, sa, ma := open(a)
	cb, sb, _ := open(b)
	if g.subscriptions.Load() != 2 {
		t.Fatal("duplicate registration")
	}
	sdkDo(t, ctx, ca, "ConfigBatchListenRequest", token, sdkJSON{"configListenContexts": []nacosListen{{nacosKey{DataID: "partial"}, ""}, {nacosKey{Tenant: "denied", DataID: "denied"}, ""}}}, 403)
	if g.subscriptions.Load() != 2 {
		t.Fatal("partial registration")
	}
	recv := func(st stream, k nacosKey, kind string) {
		p, e := st.Recv()
		mustOK(t, e)
		var m sdkJSON
		mustOK(t, json.Unmarshal(p.Body.Value, &m))
		if p.Metadata.Type != "ConfigChangeNotifyRequest" || m["dataId"] != k.DataID || m["content"] != nil || m["requestId"] == nil {
			t.Fatal("crossed streams or disclosed body")
		}
		mustOK(t, st.Send(sdkPayload(kind, sdkJSON{"requestId": m["requestId"], "resultCode": 200})))
	}
	leave := s.hub.join(a.key())
	wake := s.hub.next(a.key())
	defer leave()
	put(t, s, a.key(), 0, "one")
	put(t, s, b.key(), 0, "two")
	put(t, s, a.key(), 1, "three")
	select {
	case <-wake:
	default:
		t.Fatal("native listener missed update")
	}
	recv(sa, a, "NotifySubscriberResponse")
	recv(sb, b, "ConfigChangeNotifyResponse")
	put(t, s, a.key(), 2, "four")
	recv(sa, a, "ConfigChangeNotifyResponse")
	ma["listen"] = false
	sdkDo(t, ctx, ca, "ConfigBatchListenRequest", token, ma, 0)
	if g.subscriptions.Load() != 1 || s.hub.count(a.key()) != 1 {
		t.Fatal("unsubscribe left state")
	}
	mustOK(t, s.revokeToken(app.ID))
	put(t, s, b.key(), 1, "private")
	if _, e = sb.Recv(); status.Code(e) != codes.PermissionDenied {
		t.Fatalf("revoked stream: %v", e)
	}
	ca.Close()
	cb.Close()
	waitSDK(t, func() bool { return g.streams.Load() == 0 && g.subscriptions.Load() == 0 && s.hub.count(b.key()) == 0 })
}

// Test both protocols concurrently over loopback. The larger run is opt-in.
func TestNacosFanout(t *testing.T) {
	count := 8
	burst := os.Getenv("VELA_NACOS_LOAD") == "burst"
	if burst || os.Getenv("VELA_NACOS_LOAD") == "1" {
		count = 500
	}
	s := storeFor(t)
	g := newNacosGateway(s, false, false, int64(2*count))
	_, token := sdkApp(t, s, g)
	l := nacosTestSockets(t, "127.0.0.1:0")
	stop, e := g.serve(t.Context(), l, "", "", make(chan error, 2))
	mustOK(t, e)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	key := nacosKey{DataID: "burst", Group: "g"}
	k := key.key()
	// Simultaneous reconnects can saturate the OS accept queue. Retry only
	// TCP connection establishment in burst mode, never an SDK operation.
	var retries atomic.Int64
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		for attempt := 0; ; attempt++ {
			c, err := new(net.Dialer).DialContext(ctx, network, addr)
			if err == nil || !burst || attempt >= 3 || ctx.Err() != nil {
				return c, err
			}
			retries.Add(1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After((50 << attempt) * time.Millisecond):
			}
		}
	}
	tr := &http.Transport{DisableKeepAlives: true, DialContext: dial}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr}
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	for i := range count {
		if !burst && i > 0 && i%20 == 0 {
			waitSDK(t, func() bool { return s.hub.count(k) == 2*i })
		}
		wg.Go(func() {
			r, err := http.NewRequestWithContext(ctx, "POST", "http://"+l.httpLn.Addr().String()+"/nacos"+nacosListener, strings.NewReader("Listening-Configs="+url.QueryEscape("burst\x02g\x02\x01")))
			if err != nil {
				t.Error(err)
				return
			}
			r.Header.Set("accessToken", token)
			r.Header.Set("Long-Pulling-Timeout", "30000")
			resp, err := hc.Do(r)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != 200 || string(b) != "burst%02g%01" {
				t.Errorf("poll status %d", resp.StatusCode)
			}
		})
		wg.Go(func() {
			c, err := grpc.NewClient("passthrough:///"+l.rpcLn.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) { return dial(ctx, "tcp", addr) }), grpc.WithNoProxy())
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			st, err := pb.NewBiRequestStreamClient(c).RequestBiStream(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			if err = st.Send(sdkPayload("ConnectionSetupRequest", sdkJSON{})); err != nil {
				t.Error(err)
				return
			}
			res, err := pb.NewRequestClient(c).Request(ctx, sdkRPCPacket("ConfigBatchListenRequest", token, sdkJSON{"listen": true, "configListenContexts": []nacosListen{{key, ""}}}))
			var batch struct {
				ResultCode     int
				ChangedConfigs []nacosKey
			}
			if err != nil || json.Unmarshal(res.Body.Value, &batch) != nil || batch.ResultCode != 200 {
				t.Error("subscribe failed", err)
				return
			}
			p, err := st.Recv()
			if err != nil {
				t.Error(err)
				return
			}
			var m sdkJSON
			if json.Unmarshal(p.Body.Value, &m) != nil || m["dataId"] != "burst" {
				t.Error("wrong key")
				return
			}
			if err = st.Send(sdkPayload("ConfigChangeNotifyResponse", sdkJSON{"requestId": m["requestId"], "resultCode": 200})); err != nil {
				t.Error(err)
			}
		})
	}

	waitSDK(t, func() bool { return s.hub.count(k) == 2*count })
	start := time.Now()
	put(t, s, k, 0, "new value")
	wg.Wait()
	t.Logf("HTTP %d + gRPC %d, TCP retries %d, publish through final client close %v", count, count, retries.Load(), time.Since(start))
	waitSDK(t, func() bool { return g.streams.Load() == 0 && s.hub.count(k) == 0 && g.subscriptions.Load() == 0 })
	if g.notifications.Load() != int64(count*2) {
		t.Fatal("incomplete notification count")
	}
}
