package gqldb

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"github.com/ultipa/ultipa-go-driver/v6/services"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// =============================================================================
// Test Wire Encoders (Narrow 2-byte and Wide 4-byte)
// =============================================================================

func wcAppendCount(buf []byte, n uint32, wide bool) []byte {
	if wide {
		return binary.LittleEndian.AppendUint32(buf, n)
	}
	return binary.LittleEndian.AppendUint16(buf, uint16(n))
}

func wcAppendString(buf []byte, s string, wide bool) []byte {
	buf = wcAppendCount(buf, uint32(len(s)), wide)
	return append(buf, s...)
}

func wcAppendTVE(buf []byte, t PropertyType, isNull bool, data []byte) []byte {
	buf = append(buf, byte(t))
	if isNull {
		buf = append(buf, 1)
	} else {
		buf = append(buf, 0)
	}
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(data)))
	return append(buf, data...)
}

func wcInt64Bytes(v int64) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint64(b, uint64(v))
	return b
}

func wcEncodeIntList(n int, wide bool) []byte {
	buf := make([]byte, 0, 4+n*14)
	buf = wcAppendCount(buf, uint32(n), wide)
	var intBuf [8]byte
	for i := 0; i < n; i++ {
		binary.LittleEndian.PutUint64(intBuf[:], uint64(i))
		buf = wcAppendTVE(buf, PropertyTypeInt64, false, intBuf[:])
	}
	return buf
}

func wcEncodeStringList(items []string, wide bool) []byte {
	buf := wcAppendCount(nil, uint32(len(items)), wide)
	for _, s := range items {
		buf = wcAppendTVE(buf, PropertyTypeString, false, []byte(s))
	}
	return buf
}

type wcKV struct {
	key  string
	typ  PropertyType
	data []byte
}

func wcEncodeMap(entries []wcKV, wide bool) []byte {
	buf := wcAppendCount(nil, uint32(len(entries)), wide)
	for _, e := range entries {
		buf = wcAppendString(buf, e.key, wide)
		buf = wcAppendTVE(buf, e.typ, false, e.data)
	}
	return buf
}

func wcEncodeNode(id string, labels []string, props []wcKV, internalID *uint64, wide bool) []byte {
	buf := wcAppendString(nil, id, wide)
	buf = wcAppendCount(buf, uint32(len(labels)), wide)
	for _, l := range labels {
		buf = wcAppendString(buf, l, wide)
	}
	buf = append(buf, wcEncodeMap(props, wide)...)
	if internalID != nil {
		buf = binary.LittleEndian.AppendUint64(buf, *internalID)
	}
	return buf
}

func wcEncodeEdge(id, label, from, to string, props []wcKV, internalID *uint64, wide bool) []byte {
	buf := wcAppendString(nil, id, wide)
	buf = wcAppendString(buf, label, wide)
	buf = wcAppendString(buf, from, wide)
	buf = wcAppendString(buf, to, wide)
	buf = append(buf, wcEncodeMap(props, wide)...)
	if internalID != nil {
		buf = binary.LittleEndian.AppendUint64(buf, *internalID)
	}
	return buf
}

func wcEncodePath(nodes [][]byte, edges [][]byte, wide bool) []byte {
	buf := wcAppendCount(nil, uint32(len(nodes)), wide)
	for _, n := range nodes {
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(n)))
		buf = append(buf, n...)
	}
	buf = wcAppendCount(buf, uint32(len(edges)), wide)
	for _, e := range edges {
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(e)))
		buf = append(buf, e...)
	}
	return buf
}

func wcEncodeTable(cols []string, rows [][]wcKV, wide bool) []byte {
	buf := wcAppendCount(nil, uint32(len(cols)), wide)
	for _, c := range cols {
		buf = wcAppendString(buf, c, wide)
	}
	buf = wcAppendCount(buf, uint32(len(rows)), wide)
	for _, r := range rows {
		buf = wcAppendCount(buf, uint32(len(r)), wide)
		for _, cell := range r {
			buf = wcAppendTVE(buf, cell.typ, false, cell.data)
		}
	}
	return buf
}

// =============================================================================
// Fake Server for End-to-End Wide Counts Tests
// =============================================================================

type wideCountsFake struct {
	pb.UnimplementedSessionServiceServer
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedBulkImportServiceServer

	mu         sync.Mutex
	gqlCaps    []string
	streamCaps []string
	endCaps    []string
	gqlFn      func(n int, req *pb.GqlRequest) (*pb.GqlResponse, error)
	streamFn   func(req *pb.GqlRequest, stream pb.QueryService_GqlStreamServer) error
	gqlN       int
}

func (f *wideCountsFake) Login(ctx context.Context, req *pb.LoginRequest) (*pb.LoginResponse, error) {
	return &pb.LoginResponse{SessionId: 42, ServerVersion: "6.4.1-test"}, nil
}

func (f *wideCountsFake) Gql(ctx context.Context, req *pb.GqlRequest) (*pb.GqlResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	f.gqlCaps = append(f.gqlCaps, strings.Join(md.Get(services.CapabilitiesHeader), ","))
	f.gqlN++
	n, fn := f.gqlN, f.gqlFn
	f.mu.Unlock()
	if fn != nil {
		return fn(n, req)
	}
	return &pb.GqlResponse{}, nil
}

func (f *wideCountsFake) GqlStream(req *pb.GqlRequest, stream pb.QueryService_GqlStreamServer) error {
	md, _ := metadata.FromIncomingContext(stream.Context())
	f.mu.Lock()
	f.streamCaps = append(f.streamCaps, strings.Join(md.Get(services.CapabilitiesHeader), ","))
	fn := f.streamFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req, stream)
	}
	return nil
}

func (f *wideCountsFake) GetBulkImportStatus(ctx context.Context, req *pb.GetBulkImportStatusRequest) (*pb.GetBulkImportStatusResponse, error) {
	return &pb.GetBulkImportStatusResponse{IsActive: true, State: pb.BulkImportState_BULK_IMPORT_STATE_ACTIVE}, nil
}

func (f *wideCountsFake) EndBulkImport(ctx context.Context, req *pb.EndBulkImportRequest) (*pb.EndBulkImportResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	f.endCaps = append(f.endCaps, strings.Join(md.Get(services.CapabilitiesHeader), ","))
	f.mu.Unlock()
	return &pb.EndBulkImportResponse{
		Success:      true,
		TotalRecords: 10,
		State:        pb.BulkImportState_BULK_IMPORT_STATE_ENDED,
	}, nil
}

func startWideCountsFake(t *testing.T, f *wideCountsFake) *Client {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterSessionServiceServer(srv, f)
	pb.RegisterQueryServiceServer(srv, f)
	pb.RegisterBulkImportServiceServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	cfg := NewConfigBuilder().Hosts(lis.Addr().String()).HealthCheckInterval(0).Build()
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if _, err := client.Login(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	return client
}

// =============================================================================
// Tests
// =============================================================================

func TestWideCounts_OldServerNarrowPayloads(t *testing.T) {
	nodeUUID := uint64(987654321012345)
	edgeUUID := uint64(1122334455667788)

	for _, n := range []int{0, 91, 65535} {
		t.Run(fmt.Sprintf("narrow_list_len_%d", n), func(t *testing.T) {
			data := wcEncodeIntList(n, false)
			tv := &TypedValue{Type: PropertyTypeList, Data: data}
			got, err := tv.ToGo()
			if err != nil {
				t.Fatalf("ToGo narrow list len %d: %v", n, err)
			}
			list := got.([]interface{})
			if len(list) != n {
				t.Fatalf("len = %d, want %d", len(list), n)
			}
			if n > 0 && (list[0].(int64) != 0 || list[n-1].(int64) != int64(n-1)) {
				t.Fatalf("boundary mismatch: first=%v last=%v", list[0], list[n-1])
			}
		})
	}

	// Narrow Node and Edge with InternalID trailer via Gql(wide_counts=false)
	nodeData := wcEncodeNode("n1", []string{"Person", "VIP"}, []wcKV{
		{key: "tags", typ: PropertyTypeList, data: wcEncodeStringList([]string{"a", "b"}, false)},
	}, &nodeUUID, false)
	edgeData := wcEncodeEdge("e1", "KNOWS", "n1", "n2", []wcKV{
		{key: "w", typ: PropertyTypeInt64, data: wcInt64Bytes(7)},
	}, &edgeUUID, false)

	f := &wideCountsFake{
		gqlFn: func(n int, req *pb.GqlRequest) (*pb.GqlResponse, error) {
			return &pb.GqlResponse{
				Columns:    []string{"n", "e"},
				WideCounts: false,
				Rows: []*pb.Row{{
					Values: []*pb.TypedValue{
						{Type: pb.PropertyType_PROPERTY_TYPE_NODE, Data: nodeData},
						{Type: pb.PropertyType_PROPERTY_TYPE_EDGE, Data: edgeData},
					},
				}},
				RowCount: 1,
			}, nil
		},
	}
	client := startWideCountsFake(t, f)
	resp, err := client.Gql(context.Background(), "MATCH (n)-[e]->() RETURN n, e", nil)
	if err != nil {
		t.Fatalf("Gql failed: %v", err)
	}
	nv, err := resp.Rows[0].Get(0)
	if err != nil {
		t.Fatalf("Get(0): %v", err)
	}
	node := nv.(*Node)
	if node.ID != "n1" || node.UUID != "987654321012345" || len(node.Labels) != 2 {
		t.Fatalf("unexpected narrow node: %+v", node)
	}
	ev, err := resp.Rows[0].Get(1)
	if err != nil {
		t.Fatalf("Get(1): %v", err)
	}
	edge := ev.(*Edge)
	if edge.ID != "e1" || edge.UUID != "1122334455667788" || edge.FromNodeID != "n1" || edge.ToNodeID != "n2" {
		t.Fatalf("unexpected narrow edge: %+v", edge)
	}
}

func TestWideCounts_NewServerGqlAndGqlStream(t *testing.T) {
	// Verify wide list lengths: 0, 91 (0x5B!), 65535, 70000 (> uint16 max!)
	for _, n := range []int{0, 91, 65535, 70000} {
		t.Run(fmt.Sprintf("wide_list_len_%d", n), func(t *testing.T) {
			data := wcEncodeIntList(n, true)
			if n == 91 && data[0] != '[' {
				t.Fatalf("expected byte 0 == '[' (0x5B) for wide len 91, got 0x%02x", data[0])
			}
			tv := &TypedValue{Type: PropertyTypeList, Data: data}
			tv.SetWideCounts(true)
			got, err := tv.ToGo()
			if err != nil {
				t.Fatalf("ToGo wide list len %d: %v", n, err)
			}
			list := got.([]interface{})
			if len(list) != n {
				t.Fatalf("len = %d, want %d", len(list), n)
			}
			if n > 0 && (list[0].(int64) != 0 || list[n-1].(int64) != int64(n-1)) {
				t.Fatalf("boundary mismatch: first=%v last=%v", list[0], list[n-1])
			}
		})
	}

	// Wide list len 91 ending with ']' must NEVER trigger legacy JSON fallback.
	items91 := make([]string, 91)
	for i := range items91 {
		items91[i] = fmt.Sprintf("v-%d]", i)
	}
	wide91 := wcEncodeStringList(items91, true)
	if wide91[0] != '[' || wide91[len(wide91)-1] != ']' {
		t.Fatalf("expected wide91 to start with '[' and end with ']'")
	}

	// Build deeply nested wide composite:
	// TABLE -> cell[0]: PATH(wide NODE with wide MAP+wide LIST+wide SET + wide EDGE with InternalID)
	//       -> cell[1]: RECORD(wide) containing wide91
	nodeUUID := uint64(1234567890123456)
	edgeUUID := uint64(6543210987654321)
	innerMap := wcEncodeMap([]wcKV{
		{key: "nested_list", typ: PropertyTypeList, data: wide91},
		{key: "nested_set", typ: PropertyTypeSet, data: wcEncodeStringList([]string{"s1", "s2"}, true)},
	}, true)
	wideNode := wcEncodeNode("wn1", []string{"Alpha", "Beta"}, []wcKV{
		{key: "meta", typ: PropertyTypeMap, data: innerMap},
	}, &nodeUUID, true)
	wideEdge := wcEncodeEdge("we1", "LINKS", "wn1", "wn2", []wcKV{
		{key: "score", typ: PropertyTypeInt64, data: wcInt64Bytes(99)},
	}, &edgeUUID, true)
	widePath := wcEncodePath([][]byte{wideNode}, [][]byte{wideEdge}, true)
	wideRecord := wcEncodeMap([]wcKV{
		{key: "arr91", typ: PropertyTypeList, data: wide91},
	}, true)
	wideTable := wcEncodeTable(
		[]string{"p", "rec"},
		[][]wcKV{{
			{typ: PropertyTypePath, data: widePath},
			{typ: PropertyTypeRecord, data: wideRecord},
		}},
		true,
	)

	f := &wideCountsFake{
		gqlFn: func(n int, req *pb.GqlRequest) (*pb.GqlResponse, error) {
			return &pb.GqlResponse{
				Columns:    []string{"tbl", "big"},
				WideCounts: true,
				Rows: []*pb.Row{{
					Values: []*pb.TypedValue{
						{Type: pb.PropertyType_PROPERTY_TYPE_TABLE, Data: wideTable},
						{Type: pb.PropertyType_PROPERTY_TYPE_LIST, Data: wcEncodeIntList(70000, true)},
					},
				}},
				RowCount: 1,
			}, nil
		},
		streamFn: func(req *pb.GqlRequest, stream pb.QueryService_GqlStreamServer) error {
			return stream.Send(&pb.GqlResponse{
				Columns:    []string{"p"},
				WideCounts: true,
				Rows: []*pb.Row{{
					Values: []*pb.TypedValue{
						{Type: pb.PropertyType_PROPERTY_TYPE_PATH, Data: widePath},
					},
				}},
				RowCount: 1,
				HasMore:  false,
			})
		},
	}

	client := startWideCountsFake(t, f)

	// 1. Unary Gql
	resp, err := client.Gql(context.Background(), "RETURN 1", nil)
	if err != nil {
		t.Fatalf("Gql failed: %v", err)
	}
	if len(f.gqlCaps) != 1 || f.gqlCaps[0] != services.CapabilityWideCounts {
		t.Fatalf("Gql capabilities = %v, want [%s]", f.gqlCaps, services.CapabilityWideCounts)
	}
	tblVal, err := resp.Rows[0].Get(0)
	if err != nil {
		t.Fatalf("Get(tbl): %v", err)
	}
	tbl := tblVal.(GqldbTable)
	if len(tbl.Columns) != 2 || len(tbl.Rows) != 1 {
		t.Fatalf("unexpected table: %+v", tbl)
	}
	p := tbl.Rows[0][0].(Path)
	if len(p.Nodes) != 1 || p.Nodes[0].ID != "wn1" || p.Nodes[0].UUID != "1234567890123456" {
		t.Fatalf("unexpected wide path node: %+v", p.Nodes)
	}
	if len(p.Edges) != 1 || p.Edges[0].ID != "we1" || p.Edges[0].UUID != "6543210987654321" {
		t.Fatalf("unexpected wide path edge: %+v", p.Edges)
	}
	meta := p.Nodes[0].Properties["meta"].(map[string]interface{})
	nestedList := meta["nested_list"].([]interface{})
	if len(nestedList) != 91 || nestedList[90] != "v-90]" {
		t.Fatalf("nested wide 91-list mismatch: len=%d", len(nestedList))
	}
	nestedSet := meta["nested_set"].(Set)
	if len(nestedSet) != 2 {
		t.Fatalf("nested wide set mismatch: %+v", nestedSet)
	}
	rec := tbl.Rows[0][1].(Record)
	if len(rec["arr91"].([]interface{})) != 91 {
		t.Fatalf("wide record arr91 mismatch")
	}

	bigVal, err := resp.Rows[0].Get(1)
	if err != nil {
		t.Fatalf("Get(big): %v", err)
	}
	bigList := bigVal.([]interface{})
	if len(bigList) != 70000 || bigList[69999].(int64) != 69999 {
		t.Fatalf("70000-element wide list mismatch: len=%d", len(bigList))
	}

	// 2. Streaming GqlStream
	var streamed int
	err = client.GqlStream(context.Background(), "RETURN 1", nil, func(chunk *Response) error {
		streamed++
		pv, err := chunk.Rows[0].Get(0)
		if err != nil {
			return err
		}
		sp := pv.(Path)
		if len(sp.Nodes) != 1 || sp.Nodes[0].ID != "wn1" {
			return fmt.Errorf("unexpected streamed path: %+v", sp)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("GqlStream failed: %v", err)
	}
	if streamed != 1 {
		t.Fatalf("streamed = %d, want 1", streamed)
	}
	if len(f.streamCaps) != 1 || f.streamCaps[0] != services.CapabilityWideCounts {
		t.Fatalf("GqlStream capabilities = %v, want [%s]", f.streamCaps, services.CapabilityWideCounts)
	}
}

func TestWideCounts_MixedVersionFailover(t *testing.T) {
	wideList := wcEncodeIntList(91, true)
	narrowList := wcEncodeIntList(91, false)

	f := &wideCountsFake{
		gqlFn: func(n int, req *pb.GqlRequest) (*pb.GqlResponse, error) {
			if n == 1 {
				return &pb.GqlResponse{
					Columns:    []string{"l"},
					WideCounts: true,
					Rows:       []*pb.Row{{Values: []*pb.TypedValue{{Type: pb.PropertyType_PROPERTY_TYPE_LIST, Data: wideList}}}},
					RowCount:   1,
				}, nil
			}
			return &pb.GqlResponse{
				Columns:    []string{"l"},
				WideCounts: false,
				Rows:       []*pb.Row{{Values: []*pb.TypedValue{{Type: pb.PropertyType_PROPERTY_TYPE_LIST, Data: narrowList}}}},
				RowCount:   1,
			}, nil
		},
	}

	client := startWideCountsFake(t, f)

	r1, err := client.Gql(context.Background(), "RETURN [1]", nil)
	if err != nil {
		t.Fatalf("call 1 (wide) failed: %v", err)
	}
	v1, err := r1.Rows[0].Get(0)
	if err != nil || len(v1.([]interface{})) != 91 {
		t.Fatalf("call 1 decode failed: v=%v err=%v", v1, err)
	}

	r2, err := client.Gql(context.Background(), "RETURN [1]", nil)
	if err != nil {
		t.Fatalf("call 2 (narrow failover) failed: %v", err)
	}
	v2, err := r2.Rows[0].Get(0)
	if err != nil || len(v2.([]interface{})) != 91 {
		t.Fatalf("call 2 decode failed: v=%v err=%v", v2, err)
	}
}

func TestWideCounts_Corrupt0xFFFFFFFFFailsCleanlyWithoutOOM(t *testing.T) {
	ff4 := []byte{0xFF, 0xFF, 0xFF, 0xFF}

	cases := []struct {
		name string
		typ  PropertyType
		data []byte
	}{
		{"list_0xFFFFFFFF", PropertyTypeList, ff4},
		{"set_0xFFFFFFFF", PropertyTypeSet, ff4},
		{"map_0xFFFFFFFF", PropertyTypeMap, ff4},
		{"record_0xFFFFFFFF", PropertyTypeRecord, ff4},
		{"node_idLen_0xFFFFFFFF", PropertyTypeNode, ff4},
		{"node_labelCount_0xFFFFFFFF", PropertyTypeNode, append(wcAppendString(nil, "n1", true), ff4...)},
		{"edge_idLen_0xFFFFFFFF", PropertyTypeEdge, ff4},
		{"path_nodeCount_0xFFFFFFFF", PropertyTypePath, ff4},
		{"path_edgeCount_0xFFFFFFFF", PropertyTypePath, append([]byte{0, 0, 0, 0}, ff4...)},
		{"table_colCount_0xFFFFFFFF", PropertyTypeTable, ff4},
		{"table_rowCount_0xFFFFFFFF", PropertyTypeTable, append([]byte{0, 0, 0, 0}, ff4...)},
		{"table_cellCount_0xFFFFFFFF", PropertyTypeTable, append([]byte{0, 0, 0, 0, 1, 0, 0, 0}, ff4...)},
		{"list_legacy_json_rejected_in_wide", PropertyTypeList, []byte("[1, 2, 3]")},
		{"list_truncated_header", PropertyTypeList, []byte{0x01, 0x00}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tv := &TypedValue{Type: tc.typ, Data: tc.data}
			tv.SetWideCounts(true)
			if _, err := tv.ToGo(); err == nil {
				t.Fatalf("%s: expected error on corrupt wide payload, got nil", tc.name)
			}
		})
	}
}

func TestWideCounts_HeaderCoexistenceWithBulkProgress(t *testing.T) {
	f := &wideCountsFake{}
	client := startWideCountsFake(t, f)

	// 1. Normal Gql sends wide-counts; BulkImport EndBulkImport sends bulk-progress.
	if _, err := client.Gql(context.Background(), "RETURN 1", nil); err != nil {
		t.Fatalf("Gql: %v", err)
	}
	if _, err := client.EndBulkImport(context.Background(), "s1", BulkImportWaitOptions{
		ProgressInterval: time.Second,
	}); err != nil {
		t.Fatalf("EndBulkImport: %v", err)
	}

	// 2. Caller context already carrying bulk-progress + Gql appends wide-counts without overwriting.
	ctxWithBulk := metadata.AppendToOutgoingContext(context.Background(), services.CapabilitiesHeader, services.CapabilityBulkProgress)
	if _, err := client.Gql(ctxWithBulk, "RETURN 2", nil); err != nil {
		t.Fatalf("Gql with existing bulk-progress: %v", err)
	}

	// 3. Caller context already carrying wide-counts + EndBulkImport appends bulk-progress without overwriting.
	ctxWithWide := metadata.AppendToOutgoingContext(context.Background(), services.CapabilitiesHeader, services.CapabilityWideCounts)
	if _, err := client.EndBulkImport(ctxWithWide, "s2", BulkImportWaitOptions{
		ProgressInterval: time.Second,
	}); err != nil {
		t.Fatalf("EndBulkImport with existing wide-counts: %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.gqlCaps) != 2 || f.gqlCaps[0] != "wide-counts" {
		t.Fatalf("gqlCaps = %v", f.gqlCaps)
	}
	if !strings.Contains(f.gqlCaps[1], "bulk-progress") || !strings.Contains(f.gqlCaps[1], "wide-counts") {
		t.Fatalf("gqlCaps[1] = %q, want both bulk-progress and wide-counts", f.gqlCaps[1])
	}
	if len(f.endCaps) != 2 || f.endCaps[0] != "bulk-progress" {
		t.Fatalf("endCaps = %v", f.endCaps)
	}
	if !strings.Contains(f.endCaps[1], "wide-counts") || !strings.Contains(f.endCaps[1], "bulk-progress") {
		t.Fatalf("endCaps[1] = %q, want both wide-counts and bulk-progress", f.endCaps[1])
	}
}
