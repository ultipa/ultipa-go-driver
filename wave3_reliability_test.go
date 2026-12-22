package gqldb

import (
	"context"
	"errors"
	"math/big"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"github.com/ultipa/ultipa-go-driver/v6/services"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// =============================================================================
// G-B1: Atomic serviceSet snapshot & reconnectMu on reloginActiveHost
// =============================================================================

type raceNode struct {
	pb.UnimplementedSessionServiceServer
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedGraphServiceServer
	pb.UnimplementedHAServiceServer

	id         string
	isLeader   atomic.Bool
	nextSID    atomic.Uint64
	expireOnce atomic.Bool
	gqlCalls   atomic.Int32
}

func (n *raceNode) Login(_ context.Context, _ *pb.LoginRequest) (*pb.LoginResponse, error) {
	sid := n.nextSID.Add(1)
	return &pb.LoginResponse{SessionId: sid, ServerVersion: "6.3.4"}, nil
}

func (n *raceNode) UseGraph(_ context.Context, req *pb.UseGraphRequest) (*pb.UseGraphResponse, error) {
	return &pb.UseGraphResponse{Success: true}, nil
}

func (n *raceNode) Gql(_ context.Context, req *pb.GqlRequest) (*pb.GqlResponse, error) {
	n.gqlCalls.Add(1)
	if !n.isLeader.Load() {
		return nil, leaderChangedWithDetail()
	}
	// Periodically expire a session so autoReconnect races with concurrent Gql calls.
	if n.expireOnce.Swap(false) {
		return nil, expiredBeforeRun
	}
	return &pb.GqlResponse{Columns: []string{"x"}}, nil
}

func (n *raceNode) GetStatus(_ context.Context, _ *pb.HAGetStatusRequest) (*pb.HAGetStatusResponse, error) {
	return &pb.HAGetStatusResponse{Status: &pb.HAStatus{
		Enabled:      true,
		NodeId:       n.id,
		IsLeader:     n.isLeader.Load(),
		AppliedIndex: 100,
	}}, nil
}

func startRaceNode(t *testing.T, n *raceNode) string {
	t.Helper()
	return startNodeWith(t, func(srv *grpc.Server) {
		pb.RegisterSessionServiceServer(srv, n)
		pb.RegisterQueryServiceServer(srv, n)
		pb.RegisterGraphServiceServer(srv, n)
		pb.RegisterHAServiceServer(srv, n)
	})
}

func TestWave3_GB1_ConcurrentGqlWithAutoReconnectAndLeaderChange(t *testing.T) {
	n0 := &raceNode{id: "n0"}
	n1 := &raceNode{id: "n1"}
	n0.isLeader.Store(false)
	n1.isLeader.Store(true)
	n1.expireOnce.Store(true)

	a0 := startRaceNode(t, n0)
	a1 := startRaceNode(t, n1)

	cfg := NewConfigBuilder().Hosts(a0, a1).HealthCheckInterval(0).RetryCount(0).Build()
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := client.Login(ctx, "root", "root"); err != nil {
		t.Fatalf("Login: %v", err)
	}

	// Hammer concurrent Gql + explicit autoReconnect / reloginActiveHost under -race.
	var wg sync.WaitGroup
	const workers = 12
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if id%4 == 0 && j%5 == 0 {
					n1.expireOnce.Store(true)
				}
				_, _ = client.Gql(ctx, "RETURN 1", &QueryConfig{ReadOnly: true})
			}
		}(i)
	}
	// Concurrently flip leader once mid-flight so LEADER_CHANGED + reloginActiveHost run concurrently.
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(10 * time.Millisecond)
		n1.isLeader.Store(false)
		n0.isLeader.Store(true)
		time.Sleep(10 * time.Millisecond)
		n0.isLeader.Store(false)
		n1.isLeader.Store(true)
	}()
	wg.Wait()
}

// =============================================================================
// G-B2: Stream & conn.inflight cleanup on Export (IsFinal + early callback err),
// GqlStream (early callback err), and HealthService.Watch (early callback err)
// =============================================================================

type streamLeakNode struct {
	pb.UnimplementedDataServiceServer
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedHealthServer
	exportChunks int
}

func (n *streamLeakNode) Export(_ *pb.ExportRequest, stream pb.DataService_ExportServer) error {
	for i := 0; i < n.exportChunks; i++ {
		if err := stream.Send(&pb.ExportResponse{Data: []byte("{\"n\":1}\n")}); err != nil {
			return err
		}
	}
	return stream.Send(&pb.ExportResponse{
		Data:    []byte("{\"n\":2}\n"),
		IsFinal: true,
		Stats:   &pb.ExportStats{NodesExported: int64(n.exportChunks + 1)},
	})
}

func (n *streamLeakNode) GqlStream(_ *pb.GqlRequest, stream pb.QueryService_GqlStreamServer) error {
	for i := 0; i < 10; i++ {
		if err := stream.Send(&pb.GqlResponse{Columns: []string{"x"}, HasMore: true}); err != nil {
			return err
		}
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return stream.Send(&pb.GqlResponse{Columns: []string{"x"}, HasMore: false})
}

func (n *streamLeakNode) Watch(_ *pb.HealthCheckRequest, stream pb.Health_WatchServer) error {
	for {
		if err := stream.Send(&pb.HealthCheckResponse{Status: pb.HealthStatus(HealthStatusServing)}); err != nil {
			return err
		}
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func waitInflightZero(t *testing.T, conn *Connection, label string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if conn.inflight.Load() == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s: conn.inflight = %d, want 0 (stream leaked)", label, conn.inflight.Load())
}

func TestWave3_GB2_StreamInflightReleasedOnNormalAndEarlyExit(t *testing.T) {
	node := &streamLeakNode{exportChunks: 3}
	addr := startNodeWith(t, func(srv *grpc.Server) {
		pb.RegisterDataServiceServer(srv, node)
		pb.RegisterQueryServiceServer(srv, node)
		pb.RegisterHealthServer(srv, node)
	})

	cfg := NewConfigBuilder().Hosts(addr).PoolSize(1).HealthCheckInterval(0).Build()
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	conn := client.pool.entry(addr)
	ctx := context.Background()

	// 1. Export completing on resp.IsFinal must release conn.inflight immediately.
	err = client.Export(ctx, &ExportConfig{GraphName: "g", ExportNodes: true}, func(r *ExportResult) error {
		return nil
	})
	if err != nil {
		t.Fatalf("Export normal: %v", err)
	}
	if got := conn.inflight.Load(); got != 0 {
		t.Fatalf("Export IsFinal: conn.inflight = %d immediately after return, want 0", got)
	}

	// 2. Export returning early from callback must cancel stream and release conn.inflight.
	stopErr := errors.New("stop early")
	err = client.Export(ctx, &ExportConfig{GraphName: "g", ExportNodes: true}, func(r *ExportResult) error {
		return stopErr
	})
	if !errors.Is(err, stopErr) {
		t.Fatalf("Export early stop err = %v, want %v", err, stopErr)
	}
	waitInflightZero(t, conn, "Export early callback error")

	// 3. GqlStream returning early from callback must cancel stream and release conn.inflight.
	err = client.GqlStream(ctx, "MATCH (n) RETURN n", &QueryConfig{ReadOnly: true}, func(r *Response) error {
		return stopErr
	})
	if !errors.Is(err, stopErr) {
		t.Fatalf("GqlStream early stop err = %v, want %v", err, stopErr)
	}
	waitInflightZero(t, conn, "GqlStream early callback error")

	// 4. Health Watch returning early from callback must cancel stream and release conn.inflight.
	err = client.WatchWithCallback(ctx, "", func(s HealthStatus) error {
		return stopErr
	})
	if !errors.Is(err, stopErr) {
		t.Fatalf("WatchWithCallback early stop err = %v, want %v", err, stopErr)
	}
	waitInflightZero(t, conn, "WatchWithCallback early callback error")
}

// =============================================================================
// G-B3: Client.Export / DataService.Export nil guards & typed-nil parameters
// =============================================================================

func TestWave3_GB3_ExportNilGuardsAndTypedNilParams(t *testing.T) {
	c, _ := newInstantClient(t)
	ctx := context.Background()

	if err := c.Export(ctx, nil, func(*ExportResult) error { return nil }); err == nil {
		t.Fatal("Export(nil config) should return an error, got nil")
	}
	if err := c.Export(ctx, &ExportConfig{}, func(*ExportResult) error { return nil }); err == nil {
		t.Fatal("Export(empty GraphName) should return an error, got nil")
	}
	if err := c.Export(ctx, &ExportConfig{GraphName: "g"}, nil); err == nil {
		t.Fatal("Export(nil callback) should return an error, got nil")
	}

	svc := services.NewDataService(&services.ServiceContext{GetSessionID: func() uint64 { return 0 }})
	if err := svc.Export(ctx, nil, func(*services.ExportChunk) error { return nil }); err == nil {
		t.Fatal("DataService.Export(nil config) should return an error")
	}
	if err := svc.Export(ctx, &services.ExportConfig{GraphName: "g"}, nil); err == nil {
		t.Fatal("DataService.Export(nil callback) should return an error")
	}

	// Typed-nil *TypedValue and *big.Float in Gql parameters / InsertNodes props must not panic.
	var nilBF *big.Float
	var nilTV *TypedValue
	if _, err := c.Gql(ctx, "RETURN $a, $b", &QueryConfig{
		GraphName:  "g",
		Parameters: map[string]interface{}{"a": nilBF, "b": nilTV},
	}); err != nil {
		t.Fatalf("Gql with typed-nil parameters failed: %v", err)
	}
}

// =============================================================================
// G-B5: MaxPathResults, InsertEdgesResult.EdgeIDs/SkippedCount, traceparent MD
// =============================================================================

type gb5Node struct {
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedDataServiceServer

	mu             sync.Mutex
	lastGqlReq     *pb.GqlRequest
	lastGqlMD      metadata.MD
	insertEdgeResp *pb.InsertEdgesResponse
}

func (n *gb5Node) Gql(ctx context.Context, req *pb.GqlRequest) (*pb.GqlResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	n.mu.Lock()
	n.lastGqlReq = req
	n.lastGqlMD = md.Copy()
	n.mu.Unlock()
	return &pb.GqlResponse{}, nil
}

func (n *gb5Node) InsertEdges(ctx context.Context, req *pb.InsertEdgesRequest) (*pb.InsertEdgesResponse, error) {
	return n.insertEdgeResp, nil
}

func TestWave3_GB5_MaxPathResultsInsertEdgesAndMetadataPreserve(t *testing.T) {
	node := &gb5Node{
		insertEdgeResp: &pb.InsertEdgesResponse{
			Success:      true,
			EdgeIds:      []string{"e1", "e2"},
			EdgeCount:    2,
			SkippedCount: 3,
			Message:      "partial",
		},
	}
	addr := startNodeWith(t, func(srv *grpc.Server) {
		pb.RegisterQueryServiceServer(srv, node)
		pb.RegisterDataServiceServer(srv, node)
	})

	client, err := NewClient(NewConfigBuilder().Hosts(addr).HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	// 1. MaxPathResults + caller outgoing metadata (traceparent) preserved alongside session headers.
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"x-custom", "keep-me",
	))
	if _, err := client.Gql(ctx, "MATCH p=(a)-[]->(b) RETURN p", &QueryConfig{
		GraphName:      "g",
		MaxPathResults: 42,
	}); err != nil {
		t.Fatalf("Gql: %v", err)
	}
	node.mu.Lock()
	gotMax := node.lastGqlReq.GetMaxPathResults()
	gotTrace := node.lastGqlMD.Get("traceparent")
	gotCustom := node.lastGqlMD.Get("x-custom")
	gotSid := node.lastGqlMD.Get("session-id")
	node.mu.Unlock()

	if gotMax != 42 {
		t.Errorf("MaxPathResults = %d, want 42", gotMax)
	}
	if len(gotTrace) != 1 || gotTrace[0] != "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01" {
		t.Errorf("traceparent = %v, want preserved traceparent header", gotTrace)
	}
	if len(gotCustom) != 1 || gotCustom[0] != "keep-me" {
		t.Errorf("x-custom = %v, want [keep-me]", gotCustom)
	}
	if len(gotSid) != 1 {
		t.Errorf("session-id = %v, want 1 session-id header", gotSid)
	}

	// 2. InsertEdgesResult propagates EdgeIDs and SkippedCount.
	res, err := client.InsertEdges(context.Background(), "g", []*EdgeData{
		{ID: "e1", Label: "KNOWS", FromNodeID: "n1", ToNodeID: "n2"},
	}, &InsertEdgesConfig{SkipInvalidNodes: true})
	if err != nil {
		t.Fatalf("InsertEdges: %v", err)
	}
	if len(res.EdgeIDs) != 2 || res.EdgeIDs[0] != "e1" || res.EdgeIDs[1] != "e2" {
		t.Errorf("EdgeIDs = %v, want [e1 e2]", res.EdgeIDs)
	}
	if res.SkippedCount != 3 {
		t.Errorf("SkippedCount = %d, want 3", res.SkippedCount)
	}
	if res.EdgeCount != 2 {
		t.Errorf("EdgeCount = %d, want 2", res.EdgeCount)
	}
}

// =============================================================================
// G-B6: Logout clears txManager while preserving stored credentials
// =============================================================================

type logoutTxNode struct {
	pb.UnimplementedSessionServiceServer
	pb.UnimplementedTransactionServiceServer
}

func (logoutTxNode) Login(context.Context, *pb.LoginRequest) (*pb.LoginResponse, error) {
	return &pb.LoginResponse{SessionId: 11, ServerVersion: "6.3.4"}, nil
}
func (logoutTxNode) Logout(context.Context, *pb.LogoutRequest) (*pb.LogoutResponse, error) {
	return &pb.LogoutResponse{Success: true}, nil
}
func (logoutTxNode) Begin(context.Context, *pb.BeginRequest) (*pb.BeginResponse, error) {
	return &pb.BeginResponse{TransactionId: 99}, nil
}

func TestWave3_GB6_LogoutClearsTxManagerAndKeepsCredentials(t *testing.T) {
	addr := startNodeWith(t, func(srv *grpc.Server) {
		pb.RegisterSessionServiceServer(srv, logoutTxNode{})
		pb.RegisterTransactionServiceServer(srv, logoutTxNode{})
	})
	client, err := NewClient(NewConfigBuilder().Hosts(addr).HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	if _, err := client.Login(ctx, "alice", "secret"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if _, err := client.BeginTransaction(ctx, "g", false, 30); err != nil {
		t.Fatalf("BeginTransaction: %v", err)
	}
	if !client.txManager.HasActive() {
		t.Fatal("expected active transaction before Logout")
	}

	if err := client.Logout(ctx); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if client.txManager.HasActive() {
		t.Fatal("expected txManager.HasActive() == false after Logout")
	}
	if client.txManager.TakenCount() != 0 {
		t.Fatalf("expected txManager.TakenCount() == 0 after Logout, got %d", client.txManager.TakenCount())
	}
	// Stored credentials MUST remain intact for TestAutoReconnect_AfterLogout.
	u, p := client.storedCredentials()
	if u != "alice" || p != "secret" {
		t.Fatalf("storedCredentials after Logout = (%q, %q), want (alice, secret)", u, p)
	}
}

// =============================================================================
// R-04: GqlStream current_graph, DropGraph resets cache, SessionManager.Login
// clears stale defaultGraph, no-auth Config.DefaultGraph
// =============================================================================

type r04Node struct {
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedGraphServiceServer

	mu             sync.Mutex
	lastGraph      string
	dropResult     bool
	gqlErr         error
	streamCurGraph string
}

func (n *r04Node) Gql(_ context.Context, req *pb.GqlRequest) (*pb.GqlResponse, error) {
	n.mu.Lock()
	n.lastGraph = req.GraphName
	err := n.gqlErr
	n.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &pb.GqlResponse{}, nil
}

func (n *r04Node) GqlStream(_ *pb.GqlRequest, stream pb.QueryService_GqlStreamServer) error {
	n.mu.Lock()
	cg := n.streamCurGraph
	n.mu.Unlock()
	if err := stream.Send(&pb.GqlResponse{Columns: []string{"x"}, HasMore: true, CurrentGraph: "ignored_intermediate"}); err != nil {
		return err
	}
	return stream.Send(&pb.GqlResponse{Columns: []string{"x"}, HasMore: false, CurrentGraph: cg})
}

func (n *r04Node) DropGraph(_ context.Context, req *pb.DropGraphRequest) (*pb.DropGraphResponse, error) {
	return &pb.DropGraphResponse{Success: n.dropResult}, nil
}

func (n *r04Node) UseGraph(_ context.Context, req *pb.UseGraphRequest) (*pb.UseGraphResponse, error) {
	return &pb.UseGraphResponse{Success: true}, nil
}

func TestWave3_R04_CurrentGraphAndDefaultGraphFixes(t *testing.T) {
	node := &r04Node{dropResult: true, streamCurGraph: "streamed_graph"}
	addr := startNodeWith(t, func(srv *grpc.Server) {
		pb.RegisterQueryServiceServer(srv, node)
		pb.RegisterGraphServiceServer(srv, node)
	})

	// 1. No-auth client honors Config.DefaultGraph.
	client, err := NewClient(NewConfigBuilder().Hosts(addr).DefaultGraph("initial_noauth").HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if got := client.sessions.GetDefaultGraph(); got != "initial_noauth" {
		t.Fatalf("no-auth NewClient defaultGraph = %q, want initial_noauth", got)
	}
	ctx := context.Background()
	if _, err := client.Gql(ctx, "RETURN 1", nil); err != nil {
		t.Fatalf("no-auth Gql: %v", err)
	}
	node.mu.Lock()
	sentGraph := node.lastGraph
	node.mu.Unlock()
	if sentGraph != "initial_noauth" {
		t.Fatalf("no-auth Gql sent GraphName = %q, want initial_noauth", sentGraph)
	}

	// 2. GqlStream updates default graph from final batch (!HasMore && CurrentGraph != "").
	if err := client.GqlStream(ctx, "USE GRAPH streamed_graph; RETURN 1", nil, func(*Response) error { return nil }); err != nil {
		t.Fatalf("GqlStream: %v", err)
	}
	if got := client.sessions.GetDefaultGraph(); got != "streamed_graph" {
		t.Fatalf("after GqlStream: defaultGraph = %q, want streamed_graph", got)
	}

	// 2b. gqlStreamCollect (triggered by Gql row-limit fallback) also updates default graph.
	node.mu.Lock()
	node.gqlErr = statusWith(codes.ResourceExhausted, rowLimitText, "RESULT_ROW_LIMIT", "code", "0")
	node.streamCurGraph = "collected_graph"
	node.mu.Unlock()
	resp, err := client.Gql(ctx, "MATCH (n) RETURN n", &QueryConfig{ReadOnly: true})
	if err != nil {
		t.Fatalf("Gql stream fallback: %v", err)
	}
	if resp.CurrentGraph != "collected_graph" {
		t.Fatalf("gqlStreamCollect resp.CurrentGraph = %q, want collected_graph", resp.CurrentGraph)
	}
	if got := client.sessions.GetDefaultGraph(); got != "collected_graph" {
		t.Fatalf("after gqlStreamCollect: defaultGraph = %q, want collected_graph", got)
	}
	node.mu.Lock()
	node.gqlErr = nil
	node.mu.Unlock()

	// 3. DropGraph of current graph clears cached defaultGraph to "".
	if err := client.DropGraph(ctx, "other_graph", false); err != nil {
		t.Fatalf("DropGraph other: %v", err)
	}
	if got := client.sessions.GetDefaultGraph(); got != "collected_graph" {
		t.Fatalf("DropGraph non-current changed cache to %q", got)
	}
	if err := client.DropGraph(ctx, "collected_graph", false); err != nil {
		t.Fatalf("DropGraph current: %v", err)
	}
	if got := client.sessions.GetDefaultGraph(); got != "" {
		t.Fatalf("DropGraph current: defaultGraph = %q, want empty string", got)
	}

	// 4. SessionManager.Login with empty defaultGraph clears stale m.defaultGraph from prior session.
	sm := NewSessionManager()
	sm.Login(ctx, 1, "6.3.4", nil, "old_graph", nil)
	sm.SetDefaultGraph("switched_graph")
	sm.Login(ctx, 2, "6.3.4", nil, "", nil)
	if got := sm.GetDefaultGraph(); got != "" {
		t.Fatalf("SessionManager.Login with empty defaultGraph leaked stale %q", got)
	}
}

// =============================================================================
// R-06: reloginActiveHost propagates UseGraph error & authenticated follower
// reads use per-follower sessions instead of the leader's session-id
// =============================================================================

type r06Node struct {
	pb.UnimplementedSessionServiceServer
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedGraphServiceServer
	pb.UnimplementedHAServiceServer

	id             string
	isLeader       bool
	applied        uint64
	sessionID      uint64
	loginErr       error
	useGraphErr    error
	requireOwnSID  bool
	unauthOnce     atomic.Bool
	loginCalls     atomic.Int32
	gqlCalls       atomic.Int32
	returnCurGraph string

	mu               sync.Mutex
	lastMetadataSID  string
	lastRequestSID   uint64
}

func (n *r06Node) Login(_ context.Context, _ *pb.LoginRequest) (*pb.LoginResponse, error) {
	n.loginCalls.Add(1)
	if n.loginErr != nil {
		return nil, n.loginErr
	}
	return &pb.LoginResponse{SessionId: n.sessionID, ServerVersion: "6.3.4"}, nil
}

func (n *r06Node) Logout(_ context.Context, _ *pb.LogoutRequest) (*pb.LogoutResponse, error) {
	return &pb.LogoutResponse{Success: true}, nil
}

func (n *r06Node) UseGraph(_ context.Context, _ *pb.UseGraphRequest) (*pb.UseGraphResponse, error) {
	if n.useGraphErr != nil {
		return nil, n.useGraphErr
	}
	return &pb.UseGraphResponse{Success: true}, nil
}

func (n *r06Node) Gql(ctx context.Context, req *pb.GqlRequest) (*pb.GqlResponse, error) {
	n.gqlCalls.Add(1)
	md, _ := metadata.FromIncomingContext(ctx)
	mdSID := ""
	if vals := md.Get("session-id"); len(vals) > 0 {
		mdSID = vals[0]
	}
	n.mu.Lock()
	n.lastMetadataSID = mdSID
	n.lastRequestSID = req.SessionId
	n.mu.Unlock()

	if n.unauthOnce.Swap(false) {
		return nil, expiredBeforeRun
	}
	if n.requireOwnSID {
		want := strconv.FormatUint(n.sessionID, 10)
		if mdSID != want || req.SessionId != n.sessionID {
			return nil, status.Errorf(codes.Unauthenticated, "wrong session id: md=%s req=%d want=%s", mdSID, req.SessionId, want)
		}
	}
	return &pb.GqlResponse{CurrentGraph: n.returnCurGraph}, nil
}

func (n *r06Node) GetStatus(_ context.Context, _ *pb.HAGetStatusRequest) (*pb.HAGetStatusResponse, error) {
	return &pb.HAGetStatusResponse{Status: &pb.HAStatus{
		Enabled:      true,
		NodeId:       n.id,
		IsLeader:     n.isLeader,
		AppliedIndex: n.applied,
	}}, nil
}

func startR06Node(t *testing.T, n *r06Node) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := grpc.NewServer()
	pb.RegisterSessionServiceServer(srv, n)
	pb.RegisterQueryServiceServer(srv, n)
	pb.RegisterGraphServiceServer(srv, n)
	pb.RegisterHAServiceServer(srv, n)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func TestWave3_R06_ReloginActiveHostPropagatesUseGraphError(t *testing.T) {
	node := &r06Node{
		id:          "leader",
		isLeader:    true,
		sessionID:   10,
		useGraphErr: status.Error(codes.NotFound, "graph gone"),
	}
	addr := startR06Node(t, node)
	client, err := NewClient(NewConfigBuilder().Hosts(addr).HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	if _, err := client.Login(ctx, "root", "root"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	client.sessions.SetDefaultGraph("deleted_graph")

	if err := client.reloginActiveHost(ctx); err == nil {
		t.Fatal("reloginActiveHost must propagate UseGraph error instead of swallowing it")
	}
}

func TestWave3_R06_AuthenticatedFollowerReadUsesFollowerSession(t *testing.T) {
	leader := &r06Node{id: "leader", isLeader: true, applied: 100, sessionID: 1001, requireOwnSID: true}
	follower := &r06Node{
		id:             "follower",
		isLeader:       false,
		applied:        100,
		sessionID:      2002,
		requireOwnSID:  true,
		returnCurGraph: "follower_default",
	}

	client, err := NewClient(NewConfigBuilder().
		Hosts(startR06Node(t, leader), startR06Node(t, follower)).
		HealthCheckInterval(0).
		Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	if _, err := client.Login(ctx, "root", "root"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	client.sessions.SetDefaultGraph("leader_graph")

	// First follower read lazily logs into follower (sessionID=2002) instead of sending leader's 1001.
	if _, err := client.Gql(ctx, "MATCH (n) RETURN n", &QueryConfig{
		ReadPreference: ReadPreferenceFollower,
		ReadOnly:       true,
	}); err != nil {
		t.Fatalf("first follower read: %v", err)
	}
	if got := follower.loginCalls.Load(); got != 1 {
		t.Fatalf("follower login calls = %d, want 1", got)
	}
	if got := follower.gqlCalls.Load(); got != 1 {
		t.Fatalf("follower gql calls = %d, want 1", got)
	}
	follower.mu.Lock()
	gotMDSID, gotReqSID := follower.lastMetadataSID, follower.lastRequestSID
	follower.mu.Unlock()
	if gotMDSID != "2002" || gotReqSID != 2002 {
		t.Fatalf("follower received md=%q req=%d, want 2002/2002", gotMDSID, gotReqSID)
	}
	// Follower's returnCurGraph must NOT overwrite leader's cached defaultGraph.
	if got := client.sessions.GetDefaultGraph(); got != "leader_graph" {
		t.Fatalf("leader defaultGraph = %q, want leader_graph", got)
	}

	// Second follower read reuses cached follower session without another Login RPC.
	if _, err := client.Gql(ctx, "MATCH (n) RETURN n", &QueryConfig{
		ReadPreference: ReadPreferenceFollower,
		ReadOnly:       true,
	}); err != nil {
		t.Fatalf("second follower read: %v", err)
	}
	if got := follower.loginCalls.Load(); got != 1 {
		t.Fatalf("follower login calls after cached read = %d, want 1", got)
	}

	// UNAUTHENTICATED from follower invalidates cached session and falls back to leader for read-only;
	// the following follower read re-authenticates.
	follower.unauthOnce.Store(true)
	if _, err := client.Gql(ctx, "MATCH (n) RETURN n", &QueryConfig{
		ReadPreference: ReadPreferenceFollower,
		ReadOnly:       true,
	}); err != nil {
		t.Fatalf("follower read with expired follower session: %v", err)
	}
	if got := leader.gqlCalls.Load(); got != 1 {
		t.Fatalf("leader fallback gql calls = %d, want 1", got)
	}
	if _, err := client.Gql(ctx, "MATCH (n) RETURN n", &QueryConfig{
		ReadPreference: ReadPreferenceFollower,
		ReadOnly:       true,
	}); err != nil {
		t.Fatalf("follower read after invalidation: %v", err)
	}
	if got := follower.loginCalls.Load(); got != 2 {
		t.Fatalf("follower login calls after invalidation = %d, want 2", got)
	}

	// Logout clears cached follower sessions; after re-login, next follower read logs in again.
	if err := client.Logout(ctx); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, err := client.Login(ctx, "root", "root"); err != nil {
		t.Fatalf("re-Login: %v", err)
	}
	if _, err := client.Gql(ctx, "MATCH (n) RETURN n", &QueryConfig{
		ReadPreference: ReadPreferenceFollower,
		ReadOnly:       true,
	}); err != nil {
		t.Fatalf("follower read after Logout+Login: %v", err)
	}
	if got := follower.loginCalls.Load(); got != 3 {
		t.Fatalf("follower login calls after Logout+Login = %d, want 3", got)
	}
}

func TestWave3_R06_FollowerLoginFailureFallsBackToLeader(t *testing.T) {
	leader := &r06Node{id: "leader", isLeader: true, applied: 100, sessionID: 1001, requireOwnSID: true}
	follower := &r06Node{
		id:       "follower",
		isLeader: false,
		applied:  100,
		loginErr: status.Error(codes.PermissionDenied, "follower login refused"),
	}

	client, err := NewClient(NewConfigBuilder().
		Hosts(startR06Node(t, leader), startR06Node(t, follower)).
		HealthCheckInterval(0).
		Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	if _, err := client.Login(ctx, "root", "root"); err != nil {
		t.Fatalf("Login: %v", err)
	}

	if _, err := client.Gql(ctx, "MATCH (n) RETURN n", &QueryConfig{
		ReadPreference: ReadPreferenceFollower,
	}); err != nil {
		t.Fatalf("follower login failure should fall back to leader, got: %v", err)
	}
	if got := follower.gqlCalls.Load(); got != 0 {
		t.Fatalf("follower gql calls = %d, want 0", got)
	}
	if got := leader.gqlCalls.Load(); got != 1 {
		t.Fatalf("leader gql calls = %d, want 1", got)
	}
}
