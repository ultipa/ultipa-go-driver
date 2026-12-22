package gqldb

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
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

// loaderTestNode is a real in-process gRPC server implementing SessionService,
// GraphService, HAService, and LoaderService for client-level loader tests.
type loaderTestNode struct {
	pb.UnimplementedSessionServiceServer
	pb.UnimplementedGraphServiceServer
	pb.UnimplementedHAServiceServer
	pb.UnimplementedLoaderServiceServer

	id       string
	isLeader atomic.Bool
	nextSID  atomic.Uint64

	logins      atomic.Int32
	useGraphs   atomic.Int32
	loaderCalls atomic.Int32

	mu sync.Mutex
	// If failNext is non-nil, the next loader RPC fails with it (once) and clears it.
	failNext error
	// If failAfterFirstChunk is non-nil, the next streaming loader RPC fails after receiving 1 chunk (once).
	failAfterFirstChunk error
	// If alwaysFail is non-nil, every loader RPC fails with it.
	alwaysFail error
	// If blockAfterFirstChunk is true, the stream handler blocks until stream.Context().Done().
	blockAfterFirstChunk bool

	lastGraphName string
	lastBytes     []byte
	lastSessionID string
}

func (n *loaderTestNode) Login(_ context.Context, _ *pb.LoginRequest) (*pb.LoginResponse, error) {
	n.logins.Add(1)
	sid := n.nextSID.Add(1)
	return &pb.LoginResponse{SessionId: sid, ServerVersion: "6.3.4"}, nil
}

func (n *loaderTestNode) Logout(_ context.Context, _ *pb.LogoutRequest) (*pb.LogoutResponse, error) {
	return &pb.LogoutResponse{Success: true}, nil
}

func (n *loaderTestNode) UseGraph(_ context.Context, req *pb.UseGraphRequest) (*pb.UseGraphResponse, error) {
	n.useGraphs.Add(1)
	return &pb.UseGraphResponse{Success: true}, nil
}

func (n *loaderTestNode) GetStatus(_ context.Context, _ *pb.HAGetStatusRequest) (*pb.HAGetStatusResponse, error) {
	return &pb.HAGetStatusResponse{Status: &pb.HAStatus{
		Enabled:      true,
		NodeId:       n.id,
		IsLeader:     n.isLeader.Load(),
		AppliedIndex: 100,
	}}, nil
}

func (n *loaderTestNode) popFail(ctx context.Context) (imm error, afterChunk error, block bool) {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get("session-id"); len(vals) > 0 {
			n.mu.Lock()
			n.lastSessionID = vals[0]
			n.mu.Unlock()
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.alwaysFail != nil {
		return n.alwaysFail, nil, false
	}
	imm = n.failNext
	n.failNext = nil
	afterChunk = n.failAfterFirstChunk
	n.failAfterFirstChunk = nil
	block = n.blockAfterFirstChunk
	return imm, afterChunk, block
}

func (n *loaderTestNode) LoadOntology(stream pb.LoaderService_LoadOntologyServer) error {
	n.loaderCalls.Add(1)
	imm, afterChunk, block := n.popFail(stream.Context())
	if imm != nil {
		return imm
	}
	var hdr *pb.LoadOntologyHeader
	var buf bytes.Buffer
	gotChunk := false
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch m := req.Msg.(type) {
		case *pb.LoadOntologyRequest_Header:
			hdr = m.Header
		case *pb.LoadOntologyRequest_Chunk:
			buf.Write(m.Chunk)
			if !gotChunk {
				gotChunk = true
				if afterChunk != nil {
					return afterChunk
				}
				if block {
					<-stream.Context().Done()
					return stream.Context().Err()
				}
			}
		}
	}
	n.mu.Lock()
	if hdr != nil {
		n.lastGraphName = hdr.GetGraphName()
	}
	n.lastBytes = append([]byte(nil), buf.Bytes()...)
	n.mu.Unlock()
	return stream.SendAndClose(&pb.LoadOntologyResponse{Classes: 2, Parsed: 2, ParserVersionUsed: "v2"})
}

func (n *loaderTestNode) LoadData(stream pb.LoaderService_LoadDataServer) error {
	n.loaderCalls.Add(1)
	imm, afterChunk, block := n.popFail(stream.Context())
	if imm != nil {
		return imm
	}
	var hdr *pb.LoadDataHeader
	var buf bytes.Buffer
	gotChunk := false
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch m := req.Msg.(type) {
		case *pb.LoadDataRequest_Header:
			hdr = m.Header
		case *pb.LoadDataRequest_Chunk:
			buf.Write(m.Chunk)
			if !gotChunk {
				gotChunk = true
				if afterChunk != nil {
					return afterChunk
				}
				if block {
					<-stream.Context().Done()
					return stream.Context().Err()
				}
			}
		}
	}
	n.mu.Lock()
	if hdr != nil {
		n.lastGraphName = hdr.GetGraphName()
	}
	n.lastBytes = append([]byte(nil), buf.Bytes()...)
	n.mu.Unlock()
	return stream.SendAndClose(&pb.LoadDataResponse{NodesCreated: 3, EdgesCreated: 1})
}

func (n *loaderTestNode) LoadCsv(stream pb.LoaderService_LoadCsvServer) error {
	n.loaderCalls.Add(1)
	imm, afterChunk, block := n.popFail(stream.Context())
	if imm != nil {
		return imm
	}
	var hdr *pb.LoadCsvHeader
	var buf bytes.Buffer
	gotChunk := false
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch m := req.Msg.(type) {
		case *pb.LoadCsvRequest_Header:
			hdr = m.Header
		case *pb.LoadCsvRequest_Chunk:
			buf.Write(m.Chunk)
			if !gotChunk {
				gotChunk = true
				if afterChunk != nil {
					return afterChunk
				}
				if block {
					<-stream.Context().Done()
					return stream.Context().Err()
				}
			}
		}
	}
	n.mu.Lock()
	if hdr != nil {
		n.lastGraphName = hdr.GetGraphName()
	}
	n.lastBytes = append([]byte(nil), buf.Bytes()...)
	n.mu.Unlock()
	return stream.SendAndClose(&pb.LoadCsvResponse{Imported: 5})
}

func (n *loaderTestNode) LoadPrefix(ctx context.Context, req *pb.LoadPrefixRequest) (*pb.LoadPrefixResponse, error) {
	n.loaderCalls.Add(1)
	imm, _, _ := n.popFail(ctx)
	if imm != nil {
		return nil, imm
	}
	n.mu.Lock()
	n.lastGraphName = req.GetGraphName()
	n.mu.Unlock()
	return &pb.LoadPrefixResponse{Registered: 1}, nil
}

func (n *loaderTestNode) GetLoaderCapabilities(ctx context.Context, _ *pb.GetLoaderCapabilitiesRequest) (*pb.GetLoaderCapabilitiesResponse, error) {
	n.loaderCalls.Add(1)
	imm, _, _ := n.popFail(ctx)
	if imm != nil {
		return nil, imm
	}
	return &pb.GetLoaderCapabilitiesResponse{
		OntologyFormats:     []string{"TURTLE", "RDFXML"},
		DataFormats:         []string{"TURTLE"},
		MaxUploadBytes:      1024 * 1024,
		RemoteSourceEnabled: true,
	}, nil
}

func startLoaderNode(t *testing.T, n *loaderTestNode) string {
	t.Helper()
	return startNodeWith(t, func(srv *grpc.Server) {
		pb.RegisterSessionServiceServer(srv, n)
		pb.RegisterGraphServiceServer(srv, n)
		pb.RegisterHAServiceServer(srv, n)
		pb.RegisterLoaderServiceServer(srv, n)
	})
}

type errAfterOneChunkReader struct {
	sent bool
	err  error
}

func (r *errAfterOneChunkReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, "chunk-0"), nil
	}
	return 0, r.err
}

// =============================================================================
// 1. Stream & conn.inflight cleanup on reader error, early rejection, nil reader
// =============================================================================

func TestLoader_StreamInflightReleasedOnReaderErrorAndEarlyRejection(t *testing.T) {
	node := &loaderTestNode{id: "n0"}
	node.isLeader.Store(true)
	addr := startLoaderNode(t, node)

	cfg := NewConfigBuilder().Hosts(addr).PoolSize(1).HealthCheckInterval(0).Build()
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	conn := client.pool.entry(addr)
	ctx := context.Background()

	// Nil reader must not open a stream or bump inflight.
	if _, err := client.LoadOntology(ctx, nil, LoadOntologyOptions{Format: "TURTLE"}); err == nil {
		t.Fatalf("LoadOntology(nil): expected error")
	}
	if _, err := client.LoadData(ctx, nil, LoadDataOptions{Format: "TURTLE"}); err == nil {
		t.Fatalf("LoadData(nil): expected error")
	}
	if _, err := client.LoadCsv(ctx, nil, LoadCsvOptions{Label: "P"}); err == nil {
		t.Fatalf("LoadCsv(nil): expected error")
	}
	if node.loaderCalls.Load() != 0 {
		t.Fatalf("server got %d calls for nil readers, want 0", node.loaderCalls.Load())
	}
	if got := conn.inflight.Load(); got != 0 {
		t.Fatalf("conn.inflight after nil readers = %d, want 0", got)
	}

	// Reader error mid-stream must cancel streamCtx and release conn.inflight.
	node.mu.Lock()
	node.blockAfterFirstChunk = true
	node.mu.Unlock()
	readErr := errors.New("boom-read")

	if _, err := client.LoadOntology(ctx, &errAfterOneChunkReader{err: readErr}, LoadOntologyOptions{Format: "TURTLE"}); !errors.Is(err, readErr) {
		t.Fatalf("LoadOntology reader err = %v, want %v", err, readErr)
	}
	waitInflightZero(t, conn, "LoadOntology reader error")

	if _, err := client.LoadData(ctx, &errAfterOneChunkReader{err: readErr}, LoadDataOptions{Format: "TURTLE"}); !errors.Is(err, readErr) {
		t.Fatalf("LoadData reader err = %v, want %v", err, readErr)
	}
	waitInflightZero(t, conn, "LoadData reader error")

	if _, err := client.LoadCsv(ctx, &errAfterOneChunkReader{err: readErr}, LoadCsvOptions{Label: "P"}); !errors.Is(err, readErr) {
		t.Fatalf("LoadCsv reader err = %v, want %v", err, readErr)
	}
	waitInflightZero(t, conn, "LoadCsv reader error")

	// Early server rejection mid-stream must propagate real gRPC error AND release conn.inflight.
	node.mu.Lock()
	node.blockAfterFirstChunk = false
	node.failAfterFirstChunk = status.Error(codes.ResourceExhausted, "max_upload_bytes exceeded")
	node.mu.Unlock()

	large := bytes.Repeat([]byte("x"), 2*1024*1024)
	_, err = client.LoadOntology(ctx, bytes.NewReader(large), LoadOntologyOptions{Format: "TURTLE"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("LoadOntology early reject code = %v (err=%v), want ResourceExhausted", status.Code(err), err)
	}
	waitInflightZero(t, conn, "LoadOntology early rejection")
}

// =============================================================================
// 2. withAutoReconnect on unary / replayable loader methods (UNAUTHENTICATED + HA)
// =============================================================================

func TestLoader_WithAutoReconnectOnExpiredSession(t *testing.T) {
	node := &loaderTestNode{id: "n0"}
	node.isLeader.Store(true)
	addr := startLoaderNode(t, node)

	cfg := NewConfigBuilder().Hosts(addr).PoolSize(1).HealthCheckInterval(0).Build()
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
	if err := client.UseGraph(ctx, "onto_g"); err != nil {
		t.Fatalf("UseGraph: %v", err)
	}

	tmpDir := t.TempDir()
	// Multi-chunk (>256KB) files so retry proves the file is re-opened from byte 0.
	ontoContent := append([]byte("@prefix ax: <http://example.org/> .\n"), bytes.Repeat([]byte("# onto\n"), 60000)...)
	ontoFile := filepath.Join(tmpDir, "onto.ttl")
	if err := os.WriteFile(ontoFile, ontoContent, 0o644); err != nil {
		t.Fatal(err)
	}
	dataContent := append([]byte("@prefix ax: <http://example.org/> .\n"), bytes.Repeat([]byte("# data\n"), 60000)...)
	dataFile := filepath.Join(tmpDir, "data.ttl")
	if err := os.WriteFile(dataFile, dataContent, 0o644); err != nil {
		t.Fatal(err)
	}
	csvContent := append([]byte("id,name\n"), bytes.Repeat([]byte("1,Alice\n"), 45000)...)
	csvFile := filepath.Join(tmpDir, "nodes.csv")
	if err := os.WriteFile(csvFile, csvContent, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. GetLoaderCapabilities retries even on bare UNAUTHENTICATED (readOnly=true).
	node.mu.Lock()
	node.failNext = status.Error(codes.Unauthenticated, "session expired")
	node.mu.Unlock()
	if caps, err := client.GetLoaderCapabilities(ctx); err != nil || caps.MaxUploadBytes == 0 {
		t.Fatalf("GetLoaderCapabilities autoReconnect failed: caps=%+v err=%v", caps, err)
	}

	// 2. LoadPrefix retries on expiredBeforeRun.
	node.mu.Lock()
	node.failNext = expiredBeforeRun
	node.mu.Unlock()
	if _, err := client.LoadPrefix(ctx, LoadPrefixOptions{AllStandard: true}); err != nil {
		t.Fatalf("LoadPrefix autoReconnect failed: %v", err)
	}
	if node.lastGraphName != "onto_g" {
		t.Errorf("LoadPrefix graph = %q, want onto_g (default graph fallback)", node.lastGraphName)
	}

	// 3. LoadOntologyFromSource retries on expiredBeforeRun.
	node.mu.Lock()
	node.failNext = expiredBeforeRun
	node.mu.Unlock()
	if _, err := client.LoadOntologyFromSource(ctx, "http://example.org/o.ttl", LoadOntologyOptions{}); err != nil {
		t.Fatalf("LoadOntologyFromSource autoReconnect failed: %v", err)
	}

	// 4. LoadDataFromSource retries on bare UNAUTHENTICATED when ValidateOnly=true (readOnly=true).
	node.mu.Lock()
	node.failNext = status.Error(codes.Unauthenticated, "expired")
	node.mu.Unlock()
	if _, err := client.LoadDataFromSource(ctx, "http://example.org/d.ttl", LoadDataOptions{ValidateOnly: true}); err != nil {
		t.Fatalf("LoadDataFromSource(ValidateOnly) autoReconnect failed: %v", err)
	}

	// 5. LoadOntologyFile fails mid-stream after chunk 1 with expiredBeforeRun -> re-logins + re-opens file from byte 0!
	node.mu.Lock()
	node.failAfterFirstChunk = expiredBeforeRun
	node.lastBytes = nil
	node.mu.Unlock()
	if _, err := client.LoadOntologyFile(ctx, ontoFile, LoadOntologyOptions{}); err != nil {
		t.Fatalf("LoadOntologyFile autoReconnect failed: %v", err)
	}
	if !bytes.Equal(node.lastBytes, ontoContent) {
		t.Fatalf("LoadOntologyFile retry sent %d bytes, want full %d bytes", len(node.lastBytes), len(ontoContent))
	}

	// 6. LoadDataFile fails mid-stream after chunk 1 with expiredBeforeRun -> re-logins + re-opens file from byte 0!
	node.mu.Lock()
	node.failAfterFirstChunk = expiredBeforeRun
	node.lastBytes = nil
	node.mu.Unlock()
	if _, err := client.LoadDataFile(ctx, dataFile, LoadDataOptions{}); err != nil {
		t.Fatalf("LoadDataFile autoReconnect failed: %v", err)
	}
	if !bytes.Equal(node.lastBytes, dataContent) {
		t.Fatalf("LoadDataFile retry sent %d bytes, want full %d bytes", len(node.lastBytes), len(dataContent))
	}

	// 7. LoadCsvFile fails mid-stream after chunk 1 with expiredBeforeRun -> re-logins + re-opens file from byte 0!
	node.mu.Lock()
	node.failAfterFirstChunk = expiredBeforeRun
	node.lastBytes = nil
	node.mu.Unlock()
	if _, err := client.LoadCsvFile(ctx, csvFile, LoadCsvOptions{Label: "Person", WithHeader: true}); err != nil {
		t.Fatalf("LoadCsvFile autoReconnect failed: %v", err)
	}
	if !bytes.Equal(node.lastBytes, csvContent) {
		t.Fatalf("LoadCsvFile retry sent %d bytes, want full %d bytes", len(node.lastBytes), len(csvContent))
	}

	// 8. Raw io.Reader methods must NOT retry (non-replayable), and must propagate real Unauthenticated status.
	beforeCalls := node.loaderCalls.Load()
	node.mu.Lock()
	node.failAfterFirstChunk = expiredBeforeRun
	node.mu.Unlock()
	_, err = client.LoadOntology(ctx, bytes.NewReader(ontoContent), LoadOntologyOptions{Format: "TURTLE"})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("LoadOntology raw reader code = %v (err=%v), want Unauthenticated", status.Code(err), err)
	}
	if got := node.loaderCalls.Load() - beforeCalls; got != 1 {
		t.Fatalf("LoadOntology raw reader made %d calls, want 1 (must not retry)", got)
	}
}

func TestLoader_WithAutoReconnectHA_LeaderChanged(t *testing.T) {
	follower := &loaderTestNode{id: "f0"}
	follower.isLeader.Store(false)
	follower.mu.Lock()
	follower.alwaysFail = leaderChangedWithDetail()
	follower.mu.Unlock()

	leader := &loaderTestNode{id: "l1"}
	leader.isLeader.Store(true)

	a0 := startLoaderNode(t, follower)
	a1 := startLoaderNode(t, leader)

	cfg := NewConfigBuilder().Hosts(a0, a1).PoolSize(1).HealthCheckInterval(0).Build()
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

	tmpFile := filepath.Join(t.TempDir(), "ha.ttl")
	body := []byte("@prefix ax: <http://example.org/> .\nax:A a owl:Class .\n")
	if err := os.WriteFile(tmpFile, body, 0o644); err != nil {
		t.Fatal(err)
	}

	// Starts on follower (a0) -> gets LEADER_CHANGED -> routes to leader (a1) -> re-opens file & succeeds!
	if _, err := client.LoadOntologyFile(ctx, tmpFile, LoadOntologyOptions{GraphName: "g"}); err != nil {
		t.Fatalf("LoadOntologyFile HA failover failed: %v", err)
	}
	if leader.loaderCalls.Load() != 1 {
		t.Fatalf("leader received %d calls, want 1", leader.loaderCalls.Load())
	}
	if !bytes.Equal(leader.lastBytes, body) {
		t.Fatalf("leader received %q, want %q", string(leader.lastBytes), string(body))
	}
}

// =============================================================================
// 3. No-auth UseGraph -> GetDefaultGraph fallback + UpdateActivity
// =============================================================================

func TestLoader_NoAuthDefaultGraphFallbackAndActivity(t *testing.T) {
	node := &loaderTestNode{id: "n0"}
	node.isLeader.Store(true)
	addr := startLoaderNode(t, node)

	cfg := NewConfigBuilder().Hosts(addr).PoolSize(1).HealthCheckInterval(0).Build()
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	// No Login (no-auth mode), just UseGraph.
	if err := client.UseGraph(ctx, "noauth_onto"); err != nil {
		t.Fatalf("UseGraph: %v", err)
	}

	// Reset lastTouch so UpdateActivity writes a fresh timestamp deterministically.
	client.sessions.lastTouch.Store(0)
	before := time.Now().Add(-time.Second)

	if _, err := client.LoadOntology(ctx, strings.NewReader("ax:A a owl:Class ."), LoadOntologyOptions{Format: "TURTLE"}); err != nil {
		t.Fatalf("LoadOntology: %v", err)
	}
	if node.lastGraphName != "noauth_onto" {
		t.Errorf("LoadOntology graph = %q, want noauth_onto", node.lastGraphName)
	}
	if _, err := client.LoadData(ctx, strings.NewReader("ax:a a ax:A ."), LoadDataOptions{Format: "TURTLE"}); err != nil {
		t.Fatalf("LoadData: %v", err)
	}
	if node.lastGraphName != "noauth_onto" {
		t.Errorf("LoadData graph = %q, want noauth_onto", node.lastGraphName)
	}
	if _, err := client.LoadCsv(ctx, strings.NewReader("id\n1\n"), LoadCsvOptions{Label: "A", WithHeader: true}); err != nil {
		t.Fatalf("LoadCsv: %v", err)
	}
	if node.lastGraphName != "noauth_onto" {
		t.Errorf("LoadCsv graph = %q, want noauth_onto", node.lastGraphName)
	}
	if _, err := client.LoadPrefix(ctx, LoadPrefixOptions{AllStandard: true}); err != nil {
		t.Fatalf("LoadPrefix: %v", err)
	}
	if node.lastGraphName != "noauth_onto" {
		t.Errorf("LoadPrefix graph = %q, want noauth_onto", node.lastGraphName)
	}

	if got := client.sessions.lastTouch.Load(); got < before.UnixNano() {
		t.Errorf("UpdateActivity did not advance lastTouch: got %d, want >= %d", got, before.UnixNano())
	}
}

// =============================================================================
// 4. GraphTypeOntology & GraphTypeFromMode
// =============================================================================

func TestGraphTypeOntologyAndFromMode(t *testing.T) {
	if GraphTypeOntology != 2 {
		t.Fatalf("GraphTypeOntology = %d, want 2", GraphTypeOntology)
	}
	if got := services.GraphTypeToProto(GraphTypeOntology); got != pb.GraphType_GRAPH_TYPE_ONTOLOGY {
		t.Fatalf("GraphTypeToProto(GraphTypeOntology) = %v, want GRAPH_TYPE_ONTOLOGY", got)
	}
	tests := []struct {
		mode string
		want GraphType
	}{
		{"ONTOLOGY", GraphTypeOntology},
		{"ontology", GraphTypeOntology},
		{"  Ontology  ", GraphTypeOntology},
		{"CLOSED", GraphTypeClosed},
		{"closed", GraphTypeClosed},
		{"OPEN", GraphTypeOpen},
		{"", GraphTypeOpen},
		{"unknown", GraphTypeOpen},
	}
	for _, tc := range tests {
		if got := GraphTypeFromMode(tc.mode); got != tc.want {
			t.Errorf("GraphTypeFromMode(%q) = %v, want %v", tc.mode, got, tc.want)
		}
	}
}
