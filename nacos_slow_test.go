//go:build wasmqa && nacossoak

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	pb "github.com/nacos-group/nacos-sdk-go/v2/api/grpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// Use real HTTP/2 flow control and wall-clock deadlines. The hub signals below
// exercise notification delivery directly, without thousands of unrelated writes.
func TestNacosSlowConsumers(t *testing.T) {
	s := storeFor(t)
	g := newNacosGateway(s, false, false, 2)
	_, token := sdkApp(t, s, g)
	l := nacosTestSockets(t, "127.0.0.1:0")
	stop, err := g.serve(t.Context(), l, "", "", make(chan error, 2))
	mustOK(t, err)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	listen := func(keys []nacosListen) grpc.BidiStreamingClient[pb.Payload, pb.Payload] {
		c, err := grpc.NewClient("passthrough:///"+l.rpcLn.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithNoProxy(), grpc.WithStaticStreamWindowSize(65536))
		mustOK(t, err)
		t.Cleanup(func() { c.Close() })
		st, err := pb.NewBiRequestStreamClient(c).RequestBiStream(ctx)
		mustOK(t, err)
		mustOK(t, st.Send(sdkPayload("ConnectionSetupRequest", sdkJSON{})))
		sdkDo(t, ctx, c, "ConfigBatchListenRequest", token, sdkJSON{"listen": true, "configListenContexts": keys}, 0)
		return st
	}
	one := nacosListen{nacosKey: nacosKey{DataID: "no-ack"}}
	unacked := listen([]nacosListen{one})
	batch := make([]nacosListen, 1500)
	for i := range batch {
		batch[i].DataID = fmt.Sprintf("%s-%04d", strings.Repeat("s", 100), i)
	}
	stalled := listen(batch)
	if g.streams.Load() != 2 || g.subscriptions.Load() != int64(len(batch)+1) {
		t.Fatal("missing initial subscriptions")
	}
	start := time.Now()
	s.hub.signal(one.key())
	for _, k := range batch {
		s.hub.signal(k.key())
	}
	first, err := unacked.Recv()
	mustOK(t, err)
	if first.GetMetadata().GetType() != "ConfigChangeNotifyRequest" {
		t.Fatal("notification not received")
	}
	// Keep the connection open without reading any frames until the server
	// has discarded the slow subscription. Reading early would free the window.
	deadline := time.NewTimer(23 * time.Second)
	defer deadline.Stop()
	for g.streams.Load() != 1 {
		select {
		case <-deadline.C:
			t.Fatal("stalled stream not released before ACK deadline")
		case <-time.After(20 * time.Millisecond):
		}
	}
	elapsed := time.Since(start)
	if elapsed < 10*time.Second || g.subscriptions.Load() != 1 || g.notifications.Load() <= 1 || g.notifications.Load() >= int64(len(batch)+1) {
		t.Fatalf("unexpected stalled stream state after %v, subscriptions=%d notifications=%d", elapsed, g.subscriptions.Load(), g.notifications.Load())
	}
	for _, k := range batch {
		if s.hub.count(k.key()) != 0 {
			t.Fatal("stalled watch retained")
		}
	}
	t.Logf("unread stream reclaimed after %v, %d notifications accepted before stall", elapsed, g.notifications.Load()-1)
	// Keep the client stream live even if the compiler sees no further reads.
	if stalled.Context().Err() == context.DeadlineExceeded {
		t.Fatal("client deadline fired before server cleanup")
	}
	_, err = unacked.Recv()
	if status.Code(err) != codes.DeadlineExceeded || status.Convert(err).Message() != "notification not acknowledged" || time.Since(start) < 30*time.Second {
		t.Fatalf("missing server ACK deadline: %v", err)
	}
	if g.streams.Load() != 0 || g.subscriptions.Load() != 0 || s.hub.count(one.key()) != 0 {
		t.Fatal("unacknowledged watch retained")
	}
	t.Logf("unacknowledged stream reclaimed after %v", time.Since(start))
}
