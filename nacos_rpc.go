package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gitlayzer/vela/client"
	pb "github.com/nacos-group/nacos-sdk-go/v2/api/grpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	grpcstats "google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/anypb"
)

// The transport identity comes from the HTTP/2 connection, never a caller's
// IP, request header or claimed connectionId. NAT clients must not share pushes.
type nacosRPC struct {
	pb.UnimplementedRequestServer
	pb.UnimplementedBiRequestStreamServer
	*nacosGateway
}
type peerKey struct{}
type sdkPeer struct {
	id     string
	mu     sync.Mutex
	stream *sdkStream
	ready  chan struct{} // closed when the setup frame has bound this transport
}

func (*nacosRPC) TagConn(ctx context.Context, _ *grpcstats.ConnTagInfo) context.Context {
	return context.WithValue(ctx, peerKey{}, &sdkPeer{id: rand.Text(), ready: make(chan struct{})})
}
func (*nacosRPC) HandleConn(context.Context, grpcstats.ConnStats)                     {}
func (*nacosRPC) TagRPC(ctx context.Context, _ *grpcstats.RPCTagInfo) context.Context { return ctx }
func (*nacosRPC) HandleRPC(context.Context, grpcstats.RPCStats)                       {}

const sdkMaxMessage = 6*client.MaxContent + 128<<10

func (g *nacosGateway) rpcServer(options ...grpc.ServerOption) *grpc.Server {
	server := &nacosRPC{nacosGateway: g}
	opts := []grpc.ServerOption{
		grpc.StatsHandler(server), grpc.WaitForHandlers(true),
		grpc.MaxRecvMsgSize(sdkMaxMessage), grpc.MaxSendMsgSize(sdkMaxMessage),
		grpc.MaxConcurrentStreams(128), grpc.MaxHeaderListSize(64 << 10),
		grpc.ConnectionTimeout(10 * time.Second),
		grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionIdle: 2 * time.Minute, Time: 60 * time.Second, Timeout: 15 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
	}
	srv := grpc.NewServer(append(opts, options...)...)
	pb.RegisterRequestServer(srv, server)
	pb.RegisterBiRequestStreamServer(srv, server)
	return srv
}

type sdkRequest struct {
	nacosKey
	RequestID        string            `json:"requestId"`
	Headers          map[string]string `json:"headers"`
	Content          *string           `json:"content"`
	CasMD5           string            `json:"casMd5"`
	LocalMD5         string            `json:"localMd5"`
	Addition         map[string]string `json:"additionMap"`
	Tag              string            `json:"tag"`
	GrayName         string            `json:"grayName"`
	GrayRule         string            `json:"grayRule"`
	NamespaceID      string            `json:"namespaceId"`
	BetaIPs          string            `json:"betaIps"`
	EncryptedDataKey string            `json:"encryptedDataKey"`
	Listen           *bool             `json:"listen"`
	Contexts         []nacosListen     `json:"configListenContexts"`
}
type sdkJSON map[string]any

func sdkPayload(kind string, body sdkJSON) *pb.Payload {
	// Only string, integer, bool and []nacosKey values are used here.
	b, _ := json.Marshal(body)
	return &pb.Payload{Metadata: &pb.Metadata{Type: kind}, Body: &anypb.Any{Value: b}}
}
func (a *nacosRPC) Request(ctx context.Context, p *pb.Payload) (*pb.Payload, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	kind := p.GetMetadata().GetType()
	response := "ErrorResponse"
	switch kind {
	case "ServerCheckRequest", "HealthCheckRequest", "ConfigQueryRequest", "ConfigPublishRequest", "ConfigRemoveRequest":
		response = strings.TrimSuffix(kind, "Request") + "Response"
	case "ConfigBatchListenRequest":
		response = "ConfigChangeBatchListenResponse"
	}
	req := sdkRequest{}
	var e error
	b := p.GetBody().GetValue()
	out := sdkJSON{"resultCode": 200, "errorCode": 0, "message": "success"}
	if !utf8.Valid(b) || json.Unmarshal(b, &req) != nil || len(req.RequestID) > 256 {
		e = nacosUnsupported
		req.RequestID = ""
	} else if !a.s.ready() {
		e = offline
	} else if response == "ErrorResponse" {
		e = nacosUnsupported
	} else {
		e = a.dispatch(ctx, p.GetMetadata(), req, out)
	}
	if e != nil {
		code, msg := nacosFailure(e)
		if kind == "ConfigQueryRequest" && errors.Is(e, missing) {
			code = 300
		}
		out["resultCode"], out["errorCode"], out["message"] = 500, code, msg
	}
	if req.RequestID != "" {
		out["requestId"] = req.RequestID
	}
	return sdkPayload(response, out), nil
}
func (a *nacosRPC) dispatch(ctx context.Context, meta *pb.Metadata, req sdkRequest, out sdkJSON) error {
	peer := ctx.Value(peerKey{}).(*sdkPeer)
	switch meta.Type {
	case "ServerCheckRequest":
		out["connectionId"] = peer.id
		out["supportAbilityNegotiation"] = false
		return nil
	case "HealthCheckRequest":
		return nil
	}
	raw, e := sdkHeaders(meta.Headers, req.Headers)
	if e != nil {
		return e
	}
	grant, e := a.openTicket(raw)
	if e != nil {
		return e
	}
	v, e := a.resolve(ctx, grant)
	if e != nil {
		return e
	}
	if req.Tag != "" || req.BetaIPs != "" || req.EncryptedDataKey != "" || req.GrayName != "" || req.GrayRule != "" {
		return nacosUnsupported
	}
	if req.NamespaceID != "" && req.NamespaceID != req.key().Namespace {
		return nacosUnsupported
	}
	for _, fields := range []map[string]string{meta.Headers, req.Headers, req.Addition} {
		for name, value := range fields {
			if value != "" && specialConfigParam(name) {
				return nacosUnsupported
			}
		}
	}
	if meta.Type == "ConfigBatchListenRequest" {
		if e = a.checkBatch(v, req.Contexts); e != nil {
			return e
		}
		listen := req.Listen == nil || *req.Listen
		// Setup and the first unary call are different HTTP/2 streams and
		// may be scheduled in either order even if the client sent setup first.
		peer.mu.Lock()
		ready := peer.ready
		peer.mu.Unlock()
		select {
		case <-ready:
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
			return offline
		}
		if e = a.updateSubscription(peer, grant, req.Contexts, listen); e != nil {
			return e
		}
		if listen {
			out["changedConfigs"] = a.changed(req.Contexts)
		} else {
			out["changedConfigs"] = []nacosKey{}
		}
		return nil
	}
	if e = a.authorize(v, req.nacosKey); e != nil {
		return e
	}
	switch meta.Type {
	case "ConfigQueryRequest":
		snap := a.s.get(req.key())
		if snap == nil || snap.Deleted {
			return missing
		}
		out["md5"], out["lastModified"], out["contentType"] = nacosMD5(snap), snap.Updated.UnixMilli(), snap.Format
		out["encryptedDataKey"] = ""
		if req.LocalMD5 != "" && req.LocalMD5 == out["md5"] {
			out["resultCode"], out["errorCode"] = 500, 304
		} else {
			out["content"] = snap.Content
		}
		return nil
	case "ConfigPublishRequest", "ConfigRemoveRequest":
		return a.mutate(ctx, v, nacosMutation{nacosKey: req.nacosKey, content: req.Content, format: req.Addition["type"], cas: req.CasMD5, remove: meta.Type == "ConfigRemoveRequest"})
	default:
		return nacosUnsupported
	}
}

type sdkWatch struct {
	wire  nacosKey
	grant nacosGrant
	leave func()
}
type sdkStream struct {
	changes *changeSet
	watches map[Key]sdkWatch // protected by sdkPeer.mu
}

func (a *nacosRPC) updateSubscription(peer *sdkPeer, grant nacosGrant, batch []nacosListen, listen bool) error {
	peer.mu.Lock()
	defer peer.mu.Unlock()
	sub := peer.stream
	if sub == nil {
		return offline
	}
	if listen {
		count := 0
		for _, item := range batch {
			if _, ok := sub.watches[item.key()]; !ok {
				count++
			}
		}
		if count+len(sub.watches) > nacosConnectionLimit || !reserve(&a.subscriptions, int64(count), nacosSubscriptionLimit) {
			return nacosBusy
		}
	}
	for _, item := range batch {
		k := item.key()
		old, ok := sub.watches[k]
		if !listen {
			if ok {
				old.leave()
				delete(sub.watches, k)
				a.subscriptions.Add(-1)
			}
			continue
		}
		if !ok {
			old.leave = a.s.hub.observe(k, sub.changes)
		}
		old.grant, old.wire = grant, item.nacosKey
		sub.watches[k] = old
	}
	return nil
}

// A connection has one receiver and exactly one writer. Only invalidate keys,
// never send bodies. The subsequent query must pass authorization independently.
func (a *nacosRPC) RequestBiStream(stream grpc.BidiStreamingServer[pb.Payload, pb.Payload]) error {
	if !reserve(&a.streams, 1, a.limit) {
		return status.Error(codes.ResourceExhausted, "stream limit")
	}
	defer a.streams.Add(-1)
	ctx := stream.Context()
	peer := ctx.Value(peerKey{}).(*sdkPeer)
	incoming := make(chan *pb.Payload)
	go func() {
		defer close(incoming)
		for {
			p, err := stream.Recv()
			if err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case incoming <- p:
			}
		}
	}()
	handshake := time.NewTimer(10 * time.Second)
	defer handshake.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-handshake.C:
		return status.Error(codes.DeadlineExceeded, "setup timeout")
	case p := <-incoming:
		if p.GetMetadata().GetType() != "ConnectionSetupRequest" {
			return status.Error(codes.InvalidArgument, "expected setup")
		}
	}
	sub := &sdkStream{changes: newChangeSet(), watches: make(map[Key]sdkWatch)}
	peer.mu.Lock()
	if peer.stream != nil {
		peer.mu.Unlock()
		return status.Error(codes.AlreadyExists, "duplicate stream")
	}
	peer.stream = sub
	close(peer.ready)
	peer.mu.Unlock()
	defer func() {
		peer.mu.Lock()
		peer.stream = nil
		peer.ready = make(chan struct{})
		peer.mu.Unlock()
		for _, w := range sub.watches {
			w.leave()
		}
		a.subscriptions.Add(-int64(len(sub.watches)))
	}()
	// A client can keep the TCP connection alive without advancing its HTTP/2
	// flow-control window. Let the handler return on a stalled Send so gRPC
	// cancels the stream and releases that writer as well as the receiver.
	frames := make(chan *pb.Payload)
	written := make(chan error, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case frame := <-frames:
				err := stream.Send(frame)
				written <- err
				if err != nil {
					return
				}
			}
		}
	}()
	// Keep at most one outstanding invalidation per key. ACK timeout closes the
	// stream, causing a fresh MD5 handshake instead of silently losing a change.
	type pendingPush struct {
		id    string
		sent  time.Time
		again bool
	}
	pending := map[Key]*pendingPush{}
	byID := map[string]Key{}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case p, ok := <-incoming:
			if !ok {
				return nil
			}
			// The official Go client acknowledges config notifications with the subscriber response type.
			switch p.GetMetadata().GetType() {
			case "ConfigChangeNotifyResponse", "NotifySubscriberResponse":
				var ack struct {
					ID     string `json:"requestId"`
					Result int    `json:"resultCode"`
				}
				if json.Unmarshal(p.GetBody().GetValue(), &ack) != nil {
					return status.Error(codes.InvalidArgument, "invalid ack")
				}
				if k, found := byID[ack.ID]; found {
					again := pending[k].again
					delete(pending, k)
					delete(byID, ack.ID)
					if ack.Result != 0 && ack.Result != 200 {
						return status.Error(codes.Aborted, "notification rejected")
					}
					if again {
						sub.changes.signal(k)
					}
				}
			}
		case now := <-tick.C:
			for _, p := range pending {
				if now.Sub(p.sent) > 30*time.Second {
					return status.Error(codes.DeadlineExceeded, "notification not acknowledged")
				}
			}
		case <-sub.changes.wake:
			for k := range sub.changes.drain() {
				if p := pending[k]; p != nil {
					p.again = true
					continue
				}
				peer.mu.Lock()
				w, found := sub.watches[k]
				peer.mu.Unlock()
				if !found {
					continue
				}
				check, cancel := context.WithTimeout(ctx, 3*time.Second)
				v, e := a.resolve(check, w.grant)
				cancel()
				if e != nil || a.authorize(v, w.wire) != nil {
					return status.Error(codes.PermissionDenied, "subscription expired")
				}
				if len(pending) >= nacosConnectionLimit {
					return status.Error(codes.ResourceExhausted, "too many unacknowledged notifications")
				}
				id := rand.Text()
				pending[k] = &pendingPush{id: id, sent: time.Now()}
				byID[id] = k
				frame := sdkPayload("ConfigChangeNotifyRequest", sdkJSON{"requestId": id, "dataId": w.wire.DataID, "group": w.wire.Group, "tenant": w.wire.Tenant, "module": "config", "headers": sdkJSON{}})
				select {
				case <-ctx.Done():
					return ctx.Err()
				case frames <- frame:
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(10 * time.Second):
					return status.Error(codes.DeadlineExceeded, "notification write timeout")
				case e = <-written:
					if e != nil {
						return e
					}
					a.notifications.Add(1)
				}
			}
		}
	}
}
