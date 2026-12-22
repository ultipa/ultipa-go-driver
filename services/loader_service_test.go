package services

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// fakeLoaderServer is a real in-process pb.LoaderServiceServer for unit tests.
type fakeLoaderServer struct {
	pb.UnimplementedLoaderServiceServer

	mu sync.Mutex

	calls atomic.Int32

	// Optional early rejection behavior:
	// - rejectImmediately: return this error before calling Recv() at all.
	// - rejectAfterHeader: return this error right after receiving the header.
	// - maxUploadBytes: if > 0, return codes.ResourceExhausted once received chunk bytes exceed this limit.
	rejectImmediately error
	rejectAfterHeader error
	maxUploadBytes    int64

	// If blockOnRecv is true, wait for stream.Context().Done() after receiving header+first chunk
	// and close serverCtxCanceled when observed.
	blockAfterFirstChunk bool
	serverCtxCanceled    chan struct{}

	// Recorded last requests
	lastOntologyHeader *pb.LoadOntologyHeader
	lastOntologyBytes  []byte
	lastDataHeader     *pb.LoadDataHeader
	lastDataBytes      []byte
	lastCsvHeader      *pb.LoadCsvHeader
	lastCsvBytes       []byte
	lastPrefixReq      *pb.LoadPrefixRequest
	lastSessionID      string

	// Configurable responses
	ontologyResp *pb.LoadOntologyResponse
	dataResp     *pb.LoadDataResponse
	csvResp      *pb.LoadCsvResponse
	prefixResp   *pb.LoadPrefixResponse
	capsResp     *pb.GetLoaderCapabilitiesResponse
}

func (f *fakeLoaderServer) recordSession(ctx context.Context) {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get("session-id"); len(vals) > 0 {
			f.mu.Lock()
			f.lastSessionID = vals[0]
			f.mu.Unlock()
		}
	}
}

func (f *fakeLoaderServer) LoadOntology(stream pb.LoaderService_LoadOntologyServer) error {
	f.calls.Add(1)
	f.recordSession(stream.Context())

	f.mu.Lock()
	rejImm := f.rejectImmediately
	rejHdr := f.rejectAfterHeader
	maxBytes := f.maxUploadBytes
	block := f.blockAfterFirstChunk
	canceledCh := f.serverCtxCanceled
	resp := f.ontologyResp
	f.mu.Unlock()

	if rejImm != nil {
		return rejImm
	}

	var hdr *pb.LoadOntologyHeader
	var buf bytes.Buffer
	firstChunk := false

	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || status.Code(err) == codes.Canceled {
				if canceledCh != nil {
					select {
					case <-canceledCh:
					default:
						close(canceledCh)
					}
				}
			}
			return err
		}
		switch m := req.Msg.(type) {
		case *pb.LoadOntologyRequest_Header:
			hdr = m.Header
			if rejHdr != nil {
				return rejHdr
			}
		case *pb.LoadOntologyRequest_Chunk:
			buf.Write(m.Chunk)
			if maxBytes > 0 && int64(buf.Len()) > maxBytes {
				return status.Errorf(codes.ResourceExhausted, "upload exceeds max_upload_bytes (%d)", maxBytes)
			}
			if block && !firstChunk {
				firstChunk = true
				<-stream.Context().Done()
				if canceledCh != nil {
					select {
					case <-canceledCh:
					default:
						close(canceledCh)
					}
				}
				return stream.Context().Err()
			}
		}
	}

	f.mu.Lock()
	f.lastOntologyHeader = hdr
	f.lastOntologyBytes = append([]byte(nil), buf.Bytes()...)
	f.mu.Unlock()

	if resp == nil {
		resp = &pb.LoadOntologyResponse{
			Iri:                "http://example.org/onto#",
			Classes:            3,
			ObjectProperties:   1,
			DataProperties:     2,
			PrefixesRegistered: 2,
			Prefixes:           map[string]string{"ex": "http://example.org/"},
			Warnings:           []string{"w1"},
			Parsed:             10,
			Failed:             1,
			Skipped:            1,
			ParserVersionUsed:  "v2.1",
			Errors:             []*pb.ParseError{{Line: 7, Snippet: "bad", Reason: "syntax"}},
			TimeCostNs:         100,
			DiskCostNs:         20,
			ComputeCostNs:      80,
		}
	}
	return stream.SendAndClose(resp)
}

func (f *fakeLoaderServer) LoadData(stream pb.LoaderService_LoadDataServer) error {
	f.calls.Add(1)
	f.recordSession(stream.Context())

	f.mu.Lock()
	rejImm := f.rejectImmediately
	rejHdr := f.rejectAfterHeader
	maxBytes := f.maxUploadBytes
	block := f.blockAfterFirstChunk
	canceledCh := f.serverCtxCanceled
	resp := f.dataResp
	f.mu.Unlock()

	if rejImm != nil {
		return rejImm
	}

	var hdr *pb.LoadDataHeader
	var buf bytes.Buffer
	firstChunk := false

	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || status.Code(err) == codes.Canceled {
				if canceledCh != nil {
					select {
					case <-canceledCh:
					default:
						close(canceledCh)
					}
				}
			}
			return err
		}
		switch m := req.Msg.(type) {
		case *pb.LoadDataRequest_Header:
			hdr = m.Header
			if rejHdr != nil {
				return rejHdr
			}
		case *pb.LoadDataRequest_Chunk:
			buf.Write(m.Chunk)
			if maxBytes > 0 && int64(buf.Len()) > maxBytes {
				return status.Errorf(codes.ResourceExhausted, "upload exceeds max_upload_bytes (%d)", maxBytes)
			}
			if block && !firstChunk {
				firstChunk = true
				<-stream.Context().Done()
				if canceledCh != nil {
					select {
					case <-canceledCh:
					default:
						close(canceledCh)
					}
				}
				return stream.Context().Err()
			}
		}
	}

	f.mu.Lock()
	f.lastDataHeader = hdr
	f.lastDataBytes = append([]byte(nil), buf.Bytes()...)
	f.mu.Unlock()

	if resp == nil {
		resp = &pb.LoadDataResponse{
			NodesCreated:       5,
			EdgesCreated:       4,
			PrefixesRegistered: 1,
			Prefixes:           map[string]string{"res": "http://example.org/res/"},
			Warnings:           []string{"dw1"},
			Parsed:             12,
			Failed:             2,
			Skipped:            1,
			ParserVersionUsed:  "v2.1",
			Errors:             []*pb.ParseError{{Line: 11, Snippet: "oops", Reason: "bad triple"}},
			TimeCostNs:         200,
			DiskCostNs:         50,
			ComputeCostNs:      150,
		}
	}
	return stream.SendAndClose(resp)
}

func (f *fakeLoaderServer) LoadCsv(stream pb.LoaderService_LoadCsvServer) error {
	f.calls.Add(1)
	f.recordSession(stream.Context())

	f.mu.Lock()
	rejImm := f.rejectImmediately
	rejHdr := f.rejectAfterHeader
	maxBytes := f.maxUploadBytes
	block := f.blockAfterFirstChunk
	canceledCh := f.serverCtxCanceled
	resp := f.csvResp
	f.mu.Unlock()

	if rejImm != nil {
		return rejImm
	}

	var hdr *pb.LoadCsvHeader
	var buf bytes.Buffer
	firstChunk := false

	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || status.Code(err) == codes.Canceled {
				if canceledCh != nil {
					select {
					case <-canceledCh:
					default:
						close(canceledCh)
					}
				}
			}
			return err
		}
		switch m := req.Msg.(type) {
		case *pb.LoadCsvRequest_Header:
			hdr = m.Header
			if rejHdr != nil {
				return rejHdr
			}
		case *pb.LoadCsvRequest_Chunk:
			buf.Write(m.Chunk)
			if maxBytes > 0 && int64(buf.Len()) > maxBytes {
				return status.Errorf(codes.ResourceExhausted, "upload exceeds max_upload_bytes (%d)", maxBytes)
			}
			if block && !firstChunk {
				firstChunk = true
				<-stream.Context().Done()
				if canceledCh != nil {
					select {
					case <-canceledCh:
					default:
						close(canceledCh)
					}
				}
				return stream.Context().Err()
			}
		}
	}

	f.mu.Lock()
	f.lastCsvHeader = hdr
	f.lastCsvBytes = append([]byte(nil), buf.Bytes()...)
	f.mu.Unlock()

	if resp == nil {
		resp = &pb.LoadCsvResponse{
			Imported:      42,
			Skipped:       3,
			IsEdge:        hdr != nil && hdr.GetEdge(),
			TimeCostNs:    300,
			DiskCostNs:    100,
			ComputeCostNs: 200,
		}
	}
	return stream.SendAndClose(resp)
}

func (f *fakeLoaderServer) LoadPrefix(ctx context.Context, req *pb.LoadPrefixRequest) (*pb.LoadPrefixResponse, error) {
	f.calls.Add(1)
	f.recordSession(ctx)
	f.mu.Lock()
	f.lastPrefixReq = req
	rejImm := f.rejectImmediately
	resp := f.prefixResp
	f.mu.Unlock()
	if rejImm != nil {
		return nil, rejImm
	}
	if resp == nil {
		resp = &pb.LoadPrefixResponse{
			Registered: 2,
			Updated:    1,
			Prefixes:   map[string]string{"ax": "http://aichax.com/ontology/"},
			TimeCostNs: 55,
		}
	}
	return resp, nil
}

func (f *fakeLoaderServer) GetLoaderCapabilities(ctx context.Context, _ *pb.GetLoaderCapabilitiesRequest) (*pb.GetLoaderCapabilitiesResponse, error) {
	f.calls.Add(1)
	f.recordSession(ctx)
	f.mu.Lock()
	rejImm := f.rejectImmediately
	resp := f.capsResp
	f.mu.Unlock()
	if rejImm != nil {
		return nil, rejImm
	}
	if resp == nil {
		resp = &pb.GetLoaderCapabilitiesResponse{
			OntologyFormats:     []string{"TURTLE", "RDFXML", "NTRIPLES"},
			DataFormats:         []string{"TURTLE", "NTRIPLES"},
			MaxUploadBytes:      16 * 1024 * 1024,
			RemoteSourceEnabled: true,
		}
	}
	return resp, nil
}

func startFakeLoaderService(t *testing.T, srv *fakeLoaderServer, defaultGraph string) (*LoaderService, *atomic.Int32) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	pb.RegisterLoaderServiceServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	cc, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = cc.Close() })

	var activityCount atomic.Int32
	sctx := &ServiceContext{
		LoaderClient:    pb.NewLoaderServiceClient(cc),
		GetSessionID:    func() uint64 { return 42 },
		GetDefaultGraph: func() string { return defaultGraph },
		UpdateActivity:  func() { activityCount.Add(1) },
	}
	return NewLoaderService(sctx), &activityCount
}

// failingReader yields firstChunk bytes once and then returns err.
type failingReader struct {
	firstChunk []byte
	sent       bool
	err        error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if !r.sent && len(r.firstChunk) > 0 {
		r.sent = true
		n := copy(p, r.firstChunk)
		return n, nil
	}
	return 0, r.err
}

// =============================================================================
// 1. Real gRPC error propagation on early server rejection (never raw io.EOF)
// =============================================================================

func TestLoaderService_EarlyRejectionPropagatesRealGRPCError(t *testing.T) {
	// Payload large enough (2 MiB, 8 chunks of 256 KiB) to guarantee stream.Send
	// observes io.EOF on the wire when the server aborts early.
	largePayload := bytes.Repeat([]byte("a"), 2*1024*1024)

	cases := []struct {
		name     string
		setup    func(*fakeLoaderServer)
		wantCode codes.Code
	}{
		{
			name:     "mid-stream RESOURCE_EXHAUSTED (max_upload_bytes)",
			setup:    func(s *fakeLoaderServer) { s.maxUploadBytes = 64 * 1024 },
			wantCode: codes.ResourceExhausted,
		},
		{
			name:     "immediate UNAUTHENTICATED",
			setup:    func(s *fakeLoaderServer) { s.rejectImmediately = status.Error(codes.Unauthenticated, "session expired") },
			wantCode: codes.Unauthenticated,
		},
		{
			name:     "after-header PERMISSION_DENIED",
			setup:    func(s *fakeLoaderServer) { s.rejectAfterHeader = status.Error(codes.PermissionDenied, "lack WRITE privilege") },
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "after-header INVALID_ARGUMENT",
			setup:    func(s *fakeLoaderServer) { s.rejectAfterHeader = status.Error(codes.InvalidArgument, "unsupported format") },
			wantCode: codes.InvalidArgument,
		},
	}

	for _, tc := range cases {
		t.Run("LoadOntology/"+tc.name, func(t *testing.T) {
			srv := &fakeLoaderServer{}
			tc.setup(srv)
			svc, _ := startFakeLoaderService(t, srv, "g")
			_, err := svc.LoadOntology(context.Background(), bytes.NewReader(largePayload), LoadOntologyOptions{Format: "TURTLE"})
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if errors.Is(err, io.EOF) {
				t.Fatalf("got raw io.EOF instead of gRPC status %v", tc.wantCode)
			}
			if got := status.Code(err); got != tc.wantCode {
				t.Fatalf("status.Code = %v (err=%v), want %v", got, err, tc.wantCode)
			}
		})

		t.Run("LoadData/"+tc.name, func(t *testing.T) {
			srv := &fakeLoaderServer{}
			tc.setup(srv)
			svc, _ := startFakeLoaderService(t, srv, "g")
			_, err := svc.LoadData(context.Background(), bytes.NewReader(largePayload), LoadDataOptions{Format: "TURTLE"})
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if errors.Is(err, io.EOF) {
				t.Fatalf("got raw io.EOF instead of gRPC status %v", tc.wantCode)
			}
			if got := status.Code(err); got != tc.wantCode {
				t.Fatalf("status.Code = %v (err=%v), want %v", got, err, tc.wantCode)
			}
		})

		t.Run("LoadCsv/"+tc.name, func(t *testing.T) {
			srv := &fakeLoaderServer{}
			tc.setup(srv)
			svc, _ := startFakeLoaderService(t, srv, "g")
			_, err := svc.LoadCsv(context.Background(), bytes.NewReader(largePayload), LoadCsvOptions{Label: "Person"})
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if errors.Is(err, io.EOF) {
				t.Fatalf("got raw io.EOF instead of gRPC status %v", tc.wantCode)
			}
			if got := status.Code(err); got != tc.wantCode {
				t.Fatalf("status.Code = %v (err=%v), want %v", got, err, tc.wantCode)
			}
		})
	}

	// Also verify *FromSource immediate/after-header rejections.
	for _, wantCode := range []codes.Code{codes.Unauthenticated, codes.PermissionDenied, codes.InvalidArgument} {
		srv := &fakeLoaderServer{rejectImmediately: status.Errorf(wantCode, "rejected: %v", wantCode)}
		svc, _ := startFakeLoaderService(t, srv, "g")

		if _, err := svc.LoadOntologyFromSource(context.Background(), "http://example.org/o.ttl", LoadOntologyOptions{}); status.Code(err) != wantCode {
			t.Fatalf("LoadOntologyFromSource code = %v (err=%v), want %v", status.Code(err), err, wantCode)
		}
		if _, err := svc.LoadDataFromSource(context.Background(), "http://example.org/d.ttl", LoadDataOptions{}); status.Code(err) != wantCode {
			t.Fatalf("LoadDataFromSource code = %v (err=%v), want %v", status.Code(err), err, wantCode)
		}
	}
}

// mockClientStream deterministically simulates gRPC-Go returning io.EOF from
// Send and the real status error from CloseAndRecv.
type mockClientStream[Req, Resp any] struct {
	grpc.ClientStream
	sendErr    error
	recvErr    error
	recvCalled int
}

func (m *mockClientStream[Req, Resp]) Send(*Req) error { return m.sendErr }
func (m *mockClientStream[Req, Resp]) CloseAndRecv() (*Resp, error) {
	m.recvCalled++
	return nil, m.recvErr
}

func TestSendStreamMsg_ResolvesEOFViaCloseAndRecv(t *testing.T) {
	realErr := status.Error(codes.PermissionDenied, "forbidden")
	st := &mockClientStream[pb.LoadOntologyRequest, pb.LoadOntologyResponse]{
		sendErr: io.EOF,
		recvErr: realErr,
	}
	err := sendStreamMsg(st, &pb.LoadOntologyRequest{})
	if st.recvCalled != 1 {
		t.Fatalf("CloseAndRecv called %d times, want 1", st.recvCalled)
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("got err=%v, want PermissionDenied", err)
	}

	// Non-EOF send error must NOT call CloseAndRecv.
	otherErr := errors.New("transport broken")
	st2 := &mockClientStream[pb.LoadOntologyRequest, pb.LoadOntologyResponse]{
		sendErr: otherErr,
		recvErr: realErr,
	}
	if err := sendStreamMsg(st2, &pb.LoadOntologyRequest{}); !errors.Is(err, otherErr) {
		t.Fatalf("got err=%v, want %v", err, otherErr)
	}
	if st2.recvCalled != 0 {
		t.Fatalf("CloseAndRecv called %d times on non-EOF error, want 0", st2.recvCalled)
	}
}

// =============================================================================
// 2. Nil reader guard (no panic, no stream opened)
// =============================================================================

func TestLoaderService_NilReaderGuard(t *testing.T) {
	srv := &fakeLoaderServer{}
	svc, activity := startFakeLoaderService(t, srv, "g")
	ctx := context.Background()

	if _, err := svc.LoadOntology(ctx, nil, LoadOntologyOptions{Format: "TURTLE"}); err == nil {
		t.Fatalf("LoadOntology(nil): expected error, got nil")
	}
	if _, err := svc.LoadData(ctx, nil, LoadDataOptions{Format: "TURTLE"}); err == nil {
		t.Fatalf("LoadData(nil): expected error, got nil")
	}
	if _, err := svc.LoadCsv(ctx, nil, LoadCsvOptions{Label: "Person"}); err == nil {
		t.Fatalf("LoadCsv(nil): expected error, got nil")
	}
	if got := srv.calls.Load(); got != 0 {
		t.Fatalf("server received %d RPCs for nil readers, want 0", got)
	}
	if got := activity.Load(); got != 0 {
		t.Fatalf("UpdateActivity called %d times on nil-reader error, want 0", got)
	}
}

// =============================================================================
// 3. Stream context canceled on reader error
// =============================================================================

func TestLoaderService_ReaderErrorCancelsStreamContext(t *testing.T) {
	readErr := errors.New("disk read failure")

	run := func(name string, invoke func(svc *LoaderService, r io.Reader) error) {
		t.Run(name, func(t *testing.T) {
			canceled := make(chan struct{})
			srv := &fakeLoaderServer{
				blockAfterFirstChunk: true,
				serverCtxCanceled:    canceled,
			}
			svc, _ := startFakeLoaderService(t, srv, "g")
			r := &failingReader{firstChunk: []byte("partial-chunk"), err: readErr}

			err := invoke(svc, r)
			if !errors.Is(err, readErr) {
				t.Fatalf("err = %v, want %v", err, readErr)
			}
			select {
			case <-canceled:
			case <-time.After(2 * time.Second):
				t.Fatalf("server stream context was not canceled after reader error")
			}
		})
	}

	run("LoadOntology", func(svc *LoaderService, r io.Reader) error {
		_, err := svc.LoadOntology(context.Background(), r, LoadOntologyOptions{Format: "TURTLE"})
		return err
	})
	run("LoadData", func(svc *LoaderService, r io.Reader) error {
		_, err := svc.LoadData(context.Background(), r, LoadDataOptions{Format: "TURTLE"})
		return err
	})
	run("LoadCsv", func(svc *LoaderService, r io.Reader) error {
		_, err := svc.LoadCsv(context.Background(), r, LoadCsvOptions{Label: "Person"})
		return err
	})
}

// =============================================================================
// 4. Full happy paths, options, fault tolerance, GetDefaultGraph, UpdateActivity
// =============================================================================

func TestLoaderService_AllRPCsAndDefaultGraphAndActivity(t *testing.T) {
	srv := &fakeLoaderServer{}
	svc, activity := startFakeLoaderService(t, srv, "default_onto_graph")
	ctx := context.Background()
	tmpDir := t.TempDir()

	// 1. LoadOntology (default graph fallback + fault-tolerance options)
	ontoBody := "@prefix ax: <http://aichax.com/ontology/> .\nax:Person a owl:Class .\n"
	ontoRes, err := svc.LoadOntology(ctx, strings.NewReader(ontoBody), LoadOntologyOptions{
		Format:          "TURTLE",
		BaseIRI:         "http://base.example/",
		ValidateOnly:    true,
		ContinueOnError: true,
		ParserVersion:   "v2",
	})
	if err != nil {
		t.Fatalf("LoadOntology: %v", err)
	}
	if srv.lastOntologyHeader.GetGraphName() != "default_onto_graph" {
		t.Errorf("LoadOntology default graph = %q, want default_onto_graph", srv.lastOntologyHeader.GetGraphName())
	}
	if !srv.lastOntologyHeader.GetValidateOnly() || !srv.lastOntologyHeader.GetContinueOnError() || srv.lastOntologyHeader.GetParserVersion() != "v2" {
		t.Errorf("LoadOntology fault-tolerance header mismatch: %+v", srv.lastOntologyHeader)
	}
	if srv.lastOntologyHeader.GetBaseIri() != "http://base.example/" || string(srv.lastOntologyBytes) != ontoBody {
		t.Errorf("LoadOntology base/body mismatch: base=%q body=%q", srv.lastOntologyHeader.GetBaseIri(), string(srv.lastOntologyBytes))
	}
	if ontoRes.Classes != 3 || ontoRes.ObjectProperties != 1 || ontoRes.DataProperties != 2 ||
		ontoRes.Parsed != 10 || ontoRes.Failed != 1 || ontoRes.Skipped != 1 || ontoRes.ParserVersionUsed != "v2.1" ||
		len(ontoRes.Errors) != 1 || ontoRes.Errors[0].Line != 7 || ontoRes.Errors[0].Reason != "syntax" {
		t.Errorf("LoadOntology result mismatch: %+v", ontoRes)
	}

	// 2. LoadOntologyFile (auto-detect format + explicit GraphName preserved)
	ontoFile := filepath.Join(tmpDir, "schema.ttl")
	if err := os.WriteFile(ontoFile, []byte(ontoBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LoadOntologyFile(ctx, ontoFile, LoadOntologyOptions{GraphName: "explicit_g"}); err != nil {
		t.Fatalf("LoadOntologyFile: %v", err)
	}
	if srv.lastOntologyHeader.GetFormat() != "TURTLE" || srv.lastOntologyHeader.GetGraphName() != "explicit_g" {
		t.Errorf("LoadOntologyFile header = %+v", srv.lastOntologyHeader)
	}
	if _, err := svc.LoadOntologyFile(ctx, filepath.Join(tmpDir, "missing.ttl"), LoadOntologyOptions{}); err == nil {
		t.Errorf("LoadOntologyFile missing file: expected error")
	}

	// 3. LoadOntologyFromSource (default graph fallback)
	if _, err := svc.LoadOntologyFromSource(ctx, "https://example.org/onto.owl", LoadOntologyOptions{
		Format: "RDFXML", ValidateOnly: true, ContinueOnError: true, ParserVersion: "v2",
	}); err != nil {
		t.Fatalf("LoadOntologyFromSource: %v", err)
	}
	if srv.lastOntologyHeader.GetGraphName() != "default_onto_graph" || srv.lastOntologyHeader.GetSource() != "https://example.org/onto.owl" {
		t.Errorf("LoadOntologyFromSource header = %+v", srv.lastOntologyHeader)
	}

	// 4. LoadData (default graph fallback + fault-tolerance fields)
	dataBody := "@prefix ax: <http://aichax.com/ontology/> .\nax:alice a ax:Person .\n"
	dataRes, err := svc.LoadData(ctx, strings.NewReader(dataBody), LoadDataOptions{
		Format:          "TURTLE",
		BaseIRI:         "http://data.example/",
		ValidateOnly:    true,
		ContinueOnError: true,
		ParserVersion:   "v2",
	})
	if err != nil {
		t.Fatalf("LoadData: %v", err)
	}
	if srv.lastDataHeader.GetGraphName() != "default_onto_graph" || !srv.lastDataHeader.GetValidateOnly() ||
		!srv.lastDataHeader.GetContinueOnError() || srv.lastDataHeader.GetParserVersion() != "v2" ||
		string(srv.lastDataBytes) != dataBody {
		t.Errorf("LoadData request mismatch: hdr=%+v body=%q", srv.lastDataHeader, string(srv.lastDataBytes))
	}
	if dataRes.NodesCreated != 5 || dataRes.EdgesCreated != 4 || dataRes.Parsed != 12 || dataRes.Failed != 2 ||
		dataRes.Skipped != 1 || dataRes.ParserVersionUsed != "v2.1" || len(dataRes.Errors) != 1 || dataRes.Errors[0].Line != 11 {
		t.Errorf("LoadData result mismatch: %+v", dataRes)
	}

	// 5. LoadDataFile (auto-detect .nt format)
	dataFile := filepath.Join(tmpDir, "instances.nt")
	if err := os.WriteFile(dataFile, []byte(dataBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LoadDataFile(ctx, dataFile, LoadDataOptions{}); err != nil {
		t.Fatalf("LoadDataFile: %v", err)
	}
	if srv.lastDataHeader.GetFormat() != "NTRIPLES" || srv.lastDataHeader.GetGraphName() != "default_onto_graph" {
		t.Errorf("LoadDataFile header = %+v", srv.lastDataHeader)
	}

	// 6. LoadDataFromSource
	if _, err := svc.LoadDataFromSource(ctx, "https://example.org/data.ttl", LoadDataOptions{Format: "TURTLE"}); err != nil {
		t.Fatalf("LoadDataFromSource: %v", err)
	}
	if srv.lastDataHeader.GetSource() != "https://example.org/data.ttl" || srv.lastDataHeader.GetGraphName() != "default_onto_graph" {
		t.Errorf("LoadDataFromSource header = %+v", srv.lastDataHeader)
	}

	// 7. LoadCsv (default graph fallback + all CSV options)
	csvBody := "from_id,to_id,weight\na,b,1.5\n"
	csvRes, err := svc.LoadCsv(ctx, strings.NewReader(csvBody), LoadCsvOptions{
		Label:       "KNOWS",
		Edge:        true,
		EdgeFromCol: "from_id",
		EdgeToCol:   "to_id",
		WithHeader:  true,
		Delimiter:   ",",
		Quote:       "\"",
		Skip:        1,
		Mapping:     []CsvColumnMapping{{Property: "weight", Column: "weight", Type: "FLOAT"}},
	})
	if err != nil {
		t.Fatalf("LoadCsv: %v", err)
	}
	if srv.lastCsvHeader.GetGraphName() != "default_onto_graph" || !srv.lastCsvHeader.GetEdge() ||
		srv.lastCsvHeader.GetEdgeFromCol() != "from_id" || srv.lastCsvHeader.GetEdgeToCol() != "to_id" ||
		len(srv.lastCsvHeader.GetMapping()) != 1 || srv.lastCsvHeader.GetMapping()[0].GetType() != "FLOAT" ||
		string(srv.lastCsvBytes) != csvBody {
		t.Errorf("LoadCsv header/body mismatch: hdr=%+v body=%q", srv.lastCsvHeader, string(srv.lastCsvBytes))
	}
	if csvRes.Imported != 42 || csvRes.Skipped != 3 || !csvRes.IsEdge {
		t.Errorf("LoadCsv result mismatch: %+v", csvRes)
	}

	// 8. LoadCsvFile
	csvFile := filepath.Join(tmpDir, "nodes.csv")
	if err := os.WriteFile(csvFile, []byte("id,name\n1,Alice\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LoadCsvFile(ctx, csvFile, LoadCsvOptions{Label: "Person", WithHeader: true}); err != nil {
		t.Fatalf("LoadCsvFile: %v", err)
	}
	if srv.lastCsvHeader.GetGraphName() != "default_onto_graph" || srv.lastCsvHeader.GetLabel() != "Person" {
		t.Errorf("LoadCsvFile header = %+v", srv.lastCsvHeader)
	}

	// 9. LoadPrefix (default graph fallback)
	prefRes, err := svc.LoadPrefix(ctx, LoadPrefixOptions{
		Name: "ax", IRI: "http://aichax.com/ontology/", AllStandard: true, Source: "https://example.org/p.ttl",
	})
	if err != nil {
		t.Fatalf("LoadPrefix: %v", err)
	}
	if srv.lastPrefixReq.GetGraphName() != "default_onto_graph" || srv.lastPrefixReq.GetName() != "ax" ||
		!srv.lastPrefixReq.GetAllStandard() || srv.lastPrefixReq.GetSource() != "https://example.org/p.ttl" {
		t.Errorf("LoadPrefix req = %+v", srv.lastPrefixReq)
	}
	if prefRes.Registered != 2 || prefRes.Updated != 1 || prefRes.Prefixes["ax"] != "http://aichax.com/ontology/" {
		t.Errorf("LoadPrefix res = %+v", prefRes)
	}

	// 10. GetLoaderCapabilities
	caps, err := svc.GetLoaderCapabilities(ctx)
	if err != nil {
		t.Fatalf("GetLoaderCapabilities: %v", err)
	}
	if len(caps.OntologyFormats) != 3 || len(caps.DataFormats) != 2 || caps.MaxUploadBytes != 16*1024*1024 || !caps.RemoteSourceEnabled {
		t.Errorf("GetLoaderCapabilities res = %+v", caps)
	}

	// Verify UpdateActivity was invoked for all 10 successful RPCs.
	if got := activity.Load(); got != 10 {
		t.Errorf("UpdateActivity called %d times, want 10", got)
	}
	if srv.lastSessionID != "42" {
		t.Errorf("session-id metadata = %q, want \"42\"", srv.lastSessionID)
	}
}

func TestLoaderService_NilOptionalHooksSafe(t *testing.T) {
	srv := &fakeLoaderServer{}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	pb.RegisterLoaderServiceServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	cc, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })

	// GetDefaultGraph and UpdateActivity intentionally nil.
	svc := NewLoaderService(&ServiceContext{
		LoaderClient: pb.NewLoaderServiceClient(cc),
		GetSessionID: func() uint64 { return 0 },
	})
	if _, err := svc.GetLoaderCapabilities(context.Background()); err != nil {
		t.Fatalf("GetLoaderCapabilities with nil hooks: %v", err)
	}
	if _, err := svc.LoadPrefix(context.Background(), LoadPrefixOptions{AllStandard: true}); err != nil {
		t.Fatalf("LoadPrefix with nil hooks: %v", err)
	}
}

func TestDetectRDFFormat(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{"a.ttl", "TURTLE"},
		{"/tmp/SCHEMA.TTL", "TURTLE"},
		{"data.nt", "NTRIPLES"},
		{"onto.owl", "RDFXML"},
		{"onto.rdf", "RDFXML"},
		{"onto.xml", "RDFXML"},
		{"quads.nq", "NQUADS"},
		{"graph.trig", "TRIG"},
		{"doc.jsonld", "JSONLD"},
		{"nodes.csv", ""},
		{"noext", ""},
		{"", ""},
	}
	for _, tc := range tests {
		if got := detectRDFFormat(tc.path); got != tc.want {
			t.Errorf("detectRDFFormat(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}
