package gqldb

import (
	"context"
	"sync"
	"testing"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"google.golang.org/grpc"
)

// A bulk session's in-memory tables can be sized from the driver: the request
// carried only the size estimates, so a load could not raise the flush queue
// the server stops every writer behind (benchmark finding F9).

type bulkStartRecorder struct {
	pb.UnimplementedBulkImportServiceServer
	mu   sync.Mutex
	reqs []*pb.StartBulkImportRequest
}

func (b *bulkStartRecorder) StartBulkImport(_ context.Context, r *pb.StartBulkImportRequest) (*pb.StartBulkImportResponse, error) {
	b.mu.Lock()
	b.reqs = append(b.reqs, r)
	b.mu.Unlock()
	return &pb.StartBulkImportResponse{Success: true, SessionId: "s1"}, nil
}

func TestStartBulkImport_SendsTheMemtableSettings(t *testing.T) {
	rec := &bulkStartRecorder{}
	addr := startNodeWith(t, func(srv *grpc.Server) {
		pb.RegisterSessionServiceServer(srv, &frNode{isLeader: true})
		pb.RegisterBulkImportServiceServer(srv, rec)
	})
	client := frClient(t, addr)
	ctx := context.Background()
	if _, err := client.StartBulkImport(ctx, "g", &BulkImportOptions{EstimatedEdges: 10, MemtableSize: 512 << 20, MaxMemtables: 8}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.StartBulkImport(ctx, "g", &BulkImportOptions{EstimatedEdges: 10}); err != nil {
		t.Fatal(err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.reqs) != 2 {
		t.Fatalf("%d StartBulkImport requests, want 2", len(rec.reqs))
	}
	if r := rec.reqs[0]; r.GetMemtableSize() != 512<<20 || r.GetMaxMemtables() != 8 || r.GetEstimatedEdges() != 10 {
		t.Errorf("set: memtable_size %d, max_memtables %d, estimated_edges %d", r.GetMemtableSize(), r.GetMaxMemtables(), r.GetEstimatedEdges())
	}
	if r := rec.reqs[1]; r.GetMemtableSize() != 0 || r.GetMaxMemtables() != 0 {
		t.Errorf("left unset: memtable_size %d, max_memtables %d, want 0 (the server's defaults)", r.GetMemtableSize(), r.GetMaxMemtables())
	}
}
