package gqldb

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"github.com/ultipa/ultipa-go-driver/v6/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// =============================================================================
// DR-01: HealthCheckDetails (GraphHealth) + Warnings across all 13 RPC responses
// =============================================================================

type open77DR01Server struct {
	pb.UnimplementedHealthServer
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedDataServiceServer
	pb.UnimplementedGraphServiceServer
	pb.UnimplementedAdminServiceServer
	pb.UnimplementedBulkImportServiceServer
	pb.UnimplementedLoaderServiceServer
	pb.UnimplementedSessionServiceServer
}

func (s *open77DR01Server) Login(context.Context, *pb.LoginRequest) (*pb.LoginResponse, error) {
	return &pb.LoginResponse{SessionId: 1, ServerVersion: "6.3.9"}, nil
}

func (s *open77DR01Server) Check(context.Context, *pb.HealthCheckRequest) (*pb.HealthCheckResponse, error) {
	return &pb.HealthCheckResponse{
		Status: pb.HealthStatus_HEALTH_STATUS_SERVING,
		DegradedGraphs: []*pb.GraphHealth{
			{Graph: "g_deg", Reason: "sst file quarantined"},
		},
		UnavailableGraphs: []*pb.GraphHealth{
			{Graph: "g_unavail", Reason: "manifest corrupt"},
		},
		Message: "1 degraded, 1 unavailable",
	}, nil
}

func (s *open77DR01Server) Explain(context.Context, *pb.GqlRequest) (*pb.ExplainResponse, error) {
	return &pb.ExplainResponse{
		Plan:          "NodeScan(Person)",
		Warnings:      []string{"w_explain"},
		TimeCostNs:    100,
		DiskCostNs:    10,
		ComputeCostNs: 5,
	}, nil
}

func (s *open77DR01Server) Profile(context.Context, *pb.GqlRequest) (*pb.ProfileResponse, error) {
	return &pb.ProfileResponse{
		Profile:       "ProfilePlan(rows=5)",
		Warnings:      []string{"w_profile"},
		TimeCostNs:    200,
		DiskCostNs:    20,
		ComputeCostNs: 15,
	}, nil
}

func (s *open77DR01Server) InsertNodes(context.Context, *pb.InsertNodesRequest) (*pb.InsertNodesResponse, error) {
	return &pb.InsertNodesResponse{
		Success:   true,
		NodeIds:   []string{"n1"},
		NodeCount: 1,
		Warnings:  []string{"w_insert_nodes"},
	}, nil
}

func (s *open77DR01Server) InsertEdges(context.Context, *pb.InsertEdgesRequest) (*pb.InsertEdgesResponse, error) {
	return &pb.InsertEdgesResponse{
		Success:   true,
		EdgeIds:   []string{"e1"},
		EdgeCount: 1,
		Warnings:  []string{"w_insert_edges"},
	}, nil
}

func (s *open77DR01Server) UseGraph(context.Context, *pb.UseGraphRequest) (*pb.UseGraphResponse, error) {
	return &pb.UseGraphResponse{
		Success:    true,
		Message:    "ok",
		Warnings:   []string{"w_use_graph"},
		TimeCostNs: 50,
	}, nil
}

func (s *open77DR01Server) GetGraphInfo(context.Context, *pb.GetGraphInfoRequest) (*pb.GetGraphInfoResponse, error) {
	return &pb.GetGraphInfoResponse{
		Info: &pb.GraphInfo{
			Name:      "g_deg",
			GraphType: pb.GraphType_GRAPH_TYPE_OPEN,
			NodeCount: 3,
			EdgeCount: 2,
		},
		Warnings: []string{"w_graph_info"},
	}, nil
}

func (s *open77DR01Server) Gql(_ context.Context, req *pb.GqlRequest) (*pb.GqlResponse, error) {
	if strings.EqualFold(strings.TrimSpace(req.GetGql()), "SHOW GRAPHS") {
		tvName, _ := NewTypedValue("g_deg")
		tvMode, _ := NewTypedValue("OPEN")
		return &pb.GqlResponse{
			Columns: []string{"graph_name", "graph_mode"},
			Rows: []*pb.Row{{Values: []*pb.TypedValue{
				{Type: pb.PropertyType(tvName.Type), Data: tvName.Data},
				{Type: pb.PropertyType(tvMode.Type), Data: tvMode.Data},
			}}},
			RowCount: 1,
			Warnings: []string{"w_show_graphs"},
		}, nil
	}
	return &pb.GqlResponse{}, nil
}

func (s *open77DR01Server) GetStatistics(context.Context, *pb.GetStatisticsRequest) (*pb.GetStatisticsResponse, error) {
	return &pb.GetStatisticsResponse{
		NodeCount: 10,
		EdgeCount: 20,
		Warnings:  []string{"w_stats"},
	}, nil
}

func (s *open77DR01Server) Compact(context.Context, *pb.CompactRequest) (*pb.CompactResponse, error) {
	return &pb.CompactResponse{
		Success:  true,
		Message:  "compacted",
		Warnings: []string{"w_compact"},
	}, nil
}

func (s *open77DR01Server) StartBulkImport(context.Context, *pb.StartBulkImportRequest) (*pb.StartBulkImportResponse, error) {
	return &pb.StartBulkImportResponse{
		Success:   true,
		SessionId: "bi-1",
		Warnings:  []string{"w_start_bulk"},
	}, nil
}

func (s *open77DR01Server) GetBulkImportStatus(context.Context, *pb.GetBulkImportStatusRequest) (*pb.GetBulkImportStatusResponse, error) {
	return &pb.GetBulkImportStatusResponse{
		IsActive: true,
		State:    pb.BulkImportState_BULK_IMPORT_STATE_ACTIVE,
	}, nil
}

func (s *open77DR01Server) EndBulkImport(context.Context, *pb.EndBulkImportRequest) (*pb.EndBulkImportResponse, error) {
	return &pb.EndBulkImportResponse{
		Success:      true,
		TotalRecords: 42,
		State:        pb.BulkImportState_BULK_IMPORT_STATE_ENDED,
		Warnings:     []string{"w_end_bulk"},
	}, nil
}

func (s *open77DR01Server) AbortBulkImport(context.Context, *pb.AbortBulkImportRequest) (*pb.AbortBulkImportResponse, error) {
	return &pb.AbortBulkImportResponse{
		Success:  true,
		State:    pb.BulkImportState_BULK_IMPORT_STATE_ABORTED,
		Warnings: []string{"w_abort_bulk"},
	}, nil
}

func (s *open77DR01Server) LoadCsv(stream pb.LoaderService_LoadCsvServer) error {
	for {
		_, err := stream.Recv()
		if err == io.EOF {
			return stream.SendAndClose(&pb.LoadCsvResponse{
				Imported: 5,
				Warnings: []string{"w_load_csv"},
			})
		}
		if err != nil {
			return err
		}
	}
}

func (s *open77DR01Server) LoadPrefix(context.Context, *pb.LoadPrefixRequest) (*pb.LoadPrefixResponse, error) {
	return &pb.LoadPrefixResponse{
		Registered: 2,
		Warnings:   []string{"w_load_prefix"},
	}, nil
}

func TestOpen77_DR01_HealthCheckDetailsAndAll13Warnings(t *testing.T) {
	srv := &open77DR01Server{}
	addr := startNodeWith(t, func(s *grpc.Server) {
		pb.RegisterHealthServer(s, srv)
		pb.RegisterQueryServiceServer(s, srv)
		pb.RegisterDataServiceServer(s, srv)
		pb.RegisterGraphServiceServer(s, srv)
		pb.RegisterAdminServiceServer(s, srv)
		pb.RegisterBulkImportServiceServer(s, srv)
		pb.RegisterLoaderServiceServer(s, srv)
		pb.RegisterSessionServiceServer(s, srv)
	})

	client, err := NewClient(NewConfigBuilder().Hosts(addr).HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	// HealthCheck backwards compat + HealthCheckDetails
	st, err := client.HealthCheck(ctx, "")
	if err != nil || st != HealthStatusServing {
		t.Fatalf("HealthCheck = (%v, %v), want (SERVING, nil)", st, err)
	}
	hd, err := client.HealthCheckDetails(ctx, "")
	if err != nil {
		t.Fatalf("HealthCheckDetails: %v", err)
	}
	if hd.Status != HealthStatusServing || hd.Message != "1 degraded, 1 unavailable" {
		t.Fatalf("HealthCheckDetails header mismatch: %+v", hd)
	}
	if len(hd.DegradedGraphs) != 1 || hd.DegradedGraphs[0] != (GraphHealth{Graph: "g_deg", Reason: "sst file quarantined"}) {
		t.Fatalf("DegradedGraphs = %+v", hd.DegradedGraphs)
	}
	if len(hd.UnavailableGraphs) != 1 || hd.UnavailableGraphs[0] != (GraphHealth{Graph: "g_unavail", Reason: "manifest corrupt"}) {
		t.Fatalf("UnavailableGraphs = %+v", hd.UnavailableGraphs)
	}

	assertWarn := func(name string, got []string, want string) {
		t.Helper()
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s warnings = %v, want [%s]", name, got, want)
		}
	}

	// 1. Explain
	expRes, err := client.ExplainWithResult(ctx, "RETURN 1", nil)
	if err != nil || expRes.Plan != "NodeScan(Person)" {
		t.Fatalf("ExplainWithResult = (%+v, %v)", expRes, err)
	}
	assertWarn("ExplainWithResult", expRes.Warnings, "w_explain")
	if plan, err := client.Explain(ctx, "RETURN 1", nil); err != nil || plan != "NodeScan(Person)" {
		t.Fatalf("Explain compat = (%q, %v)", plan, err)
	}

	// 2. Profile
	profRes, err := client.ProfileWithResult(ctx, "RETURN 1", nil)
	if err != nil || profRes.Profile != "ProfilePlan(rows=5)" {
		t.Fatalf("ProfileWithResult = (%+v, %v)", profRes, err)
	}
	assertWarn("ProfileWithResult", profRes.Warnings, "w_profile")
	if prof, err := client.Profile(ctx, "RETURN 1", nil); err != nil || prof != "ProfilePlan(rows=5)" {
		t.Fatalf("Profile compat = (%q, %v)", prof, err)
	}

	// 3. InsertNodes
	inRes, err := client.InsertNodes(ctx, "g_deg", []*NodeData{{ID: "n1", Labels: []string{"P"}}}, nil)
	if err != nil {
		t.Fatalf("InsertNodes: %v", err)
	}
	assertWarn("InsertNodes", inRes.Warnings, "w_insert_nodes")

	// 4. InsertEdges
	ieRes, err := client.InsertEdges(ctx, "g_deg", []*EdgeData{{ID: "e1", Label: "K", FromNodeID: "n1", ToNodeID: "n2"}}, nil)
	if err != nil {
		t.Fatalf("InsertEdges: %v", err)
	}
	assertWarn("InsertEdges", ieRes.Warnings, "w_insert_edges")

	// 5. UseGraph
	ugRes, err := client.UseGraphWithResult(ctx, "g_deg")
	if err != nil || !ugRes.Success {
		t.Fatalf("UseGraphWithResult = (%+v, %v)", ugRes, err)
	}
	assertWarn("UseGraphWithResult", ugRes.Warnings, "w_use_graph")
	if err := client.UseGraph(ctx, "g_deg"); err != nil {
		t.Fatalf("UseGraph compat: %v", err)
	}

	// 6. GetGraphInfo (both direct RPC service & Client GQL path)
	svcGI, err := client.svcs().graphSvc.GetGraphInfo(ctx, "g_deg")
	if err != nil {
		t.Fatalf("graphSvc.GetGraphInfo: %v", err)
	}
	assertWarn("graphSvc.GetGraphInfo", svcGI.Warnings, "w_graph_info")
	cliGI, err := client.GetGraphInfo(ctx, "g_deg")
	if err != nil {
		t.Fatalf("Client.GetGraphInfo: %v", err)
	}
	assertWarn("Client.GetGraphInfo", cliGI.Warnings, "w_show_graphs")

	// 7. GetStatistics
	statsRes, err := client.GetStatistics(ctx, "g_deg")
	if err != nil {
		t.Fatalf("GetStatistics: %v", err)
	}
	assertWarn("GetStatistics", statsRes.Warnings, "w_stats")

	// 8. Compact
	compRes, err := client.Compact(ctx)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	assertWarn("Compact", compRes.Warnings, "w_compact")

	// 9. StartBulkImport
	startRes, err := client.StartBulkImport(ctx, "g_deg", nil)
	if err != nil {
		t.Fatalf("StartBulkImport: %v", err)
	}
	assertWarn("StartBulkImport", startRes.Warnings, "w_start_bulk")

	// 10. EndBulkImport
	endRes, err := client.EndBulkImport(ctx, "bi-1")
	if err != nil {
		t.Fatalf("EndBulkImport: %v", err)
	}
	assertWarn("EndBulkImport", endRes.Warnings, "w_end_bulk")

	// 11. AbortBulkImport
	abortRes, err := client.AbortBulkImport(ctx, "bi-1")
	if err != nil {
		t.Fatalf("AbortBulkImport: %v", err)
	}
	assertWarn("AbortBulkImport", abortRes.Warnings, "w_abort_bulk")

	// 12. LoadCsv
	csvRes, err := client.LoadCsv(ctx, strings.NewReader("id\n1\n"), LoadCsvOptions{GraphName: "g_deg", Label: "P", WithHeader: true})
	if err != nil {
		t.Fatalf("LoadCsv: %v", err)
	}
	assertWarn("LoadCsv", csvRes.Warnings, "w_load_csv")

	// 13. LoadPrefix
	pfxRes, err := client.LoadPrefix(ctx, LoadPrefixOptions{GraphName: "g_deg", Name: "ex", IRI: "http://example.org/"})
	if err != nil {
		t.Fatalf("LoadPrefix: %v", err)
	}
	assertWarn("LoadPrefix", pfxRes.Warnings, "w_load_prefix")
}

// =============================================================================
// DR-02: Multi-item DDL emits 1 single-target statement per item
// =============================================================================

func TestOpen77_DR02_MultiItemDDLStatements(t *testing.T) {
	client, rec := newRecordingClient(t)
	ctx := context.Background()

	// Single-item CreateNodeProperty emits 1 identical statement.
	rec.reset()
	if _, err := client.CreateNodeProperty(ctx, "Person", []types.PropertyDef{
		{Name: "a", Type: PropertyTypeInt64},
	}, nil); err != nil {
		t.Fatalf("CreateNodeProperty single: %v", err)
	}
	if rec.queryCount() != 1 || rec.lastQuery(t) != "ALTER NODE `Person` ADD PROPERTY {`a` INT64}" {
		t.Fatalf("single CreateNodeProperty got queries=%v", rec.queries)
	}

	// Multi-item CreateProperty (Node) emits 1 statement per property.
	rec.reset()
	if _, err := client.CreateProperty(ctx, types.DBTypeNode, "Person", []types.PropertyDef{
		{Name: "a", Type: PropertyTypeInt64},
		{Name: "b", Type: PropertyTypeString},
	}, nil); err != nil {
		t.Fatalf("CreateProperty multi node: %v", err)
	}
	wantNodeAdds := []string{
		"ALTER NODE `Person` ADD PROPERTY {`a` INT64}",
		"ALTER NODE `Person` ADD PROPERTY {`b` STRING}",
	}
	rec.mu.Lock()
	got := append([]string(nil), rec.queries...)
	rec.mu.Unlock()
	if len(got) != len(wantNodeAdds) || got[0] != wantNodeAdds[0] || got[1] != wantNodeAdds[1] {
		t.Fatalf("CreateProperty multi node queries = %v, want %v", got, wantNodeAdds)
	}

	// Multi-item CreateEdgeProperty emits 1 statement per property.
	rec.reset()
	if _, err := client.CreateEdgeProperty(ctx, "KNOWS", []types.PropertyDef{
		{Name: "since", Type: PropertyTypeInt64},
		{Name: "weight", Type: PropertyTypeDouble},
	}, nil); err != nil {
		t.Fatalf("CreateEdgeProperty multi: %v", err)
	}
	rec.mu.Lock()
	got = append([]string(nil), rec.queries...)
	rec.mu.Unlock()
	if len(got) != 2 ||
		got[0] != "ALTER EDGE `KNOWS` ADD PROPERTY {`since` INT64}" ||
		got[1] != "ALTER EDGE `KNOWS` ADD PROPERTY {`weight` DOUBLE}" {
		t.Fatalf("CreateEdgeProperty multi queries = %v", got)
	}

	// Multi-item DropProperty (Node and Edge) emits 1 statement per property.
	rec.reset()
	if _, err := client.DropProperty(ctx, types.DBTypeNode, "Person", nil, "a", "b"); err != nil {
		t.Fatalf("DropProperty multi node: %v", err)
	}
	rec.mu.Lock()
	got = append([]string(nil), rec.queries...)
	rec.mu.Unlock()
	if len(got) != 2 ||
		got[0] != "ALTER NODE `Person` DROP PROPERTY `a`" ||
		got[1] != "ALTER NODE `Person` DROP PROPERTY `b`" {
		t.Fatalf("DropProperty multi node queries = %v", got)
	}

	rec.reset()
	if _, err := client.DropEdgeProperty(ctx, "KNOWS", nil, "since", "weight"); err != nil {
		t.Fatalf("DropEdgeProperty multi: %v", err)
	}
	rec.mu.Lock()
	got = append([]string(nil), rec.queries...)
	rec.mu.Unlock()
	if len(got) != 2 ||
		got[0] != "ALTER EDGE `KNOWS` DROP PROPERTY `since`" ||
		got[1] != "ALTER EDGE `KNOWS` DROP PROPERTY `weight`" {
		t.Fatalf("DropEdgeProperty multi queries = %v", got)
	}

	// Multi-item DropEdgeLabel emits 1 statement per edge label.
	rec.reset()
	if _, err := client.DropEdgeLabel(ctx, nil, "KNOWS", "LIKES"); err != nil {
		t.Fatalf("DropEdgeLabel multi: %v", err)
	}
	rec.mu.Lock()
	got = append([]string(nil), rec.queries...)
	rec.mu.Unlock()
	if len(got) != 2 ||
		got[0] != "ALTER GRAPH default_g DROP EDGE `KNOWS`" ||
		got[1] != "ALTER GRAPH default_g DROP EDGE `LIKES`" {
		t.Fatalf("DropEdgeLabel multi queries = %v", got)
	}

	// Empty lists emit 0 queries cleanly.
	rec.reset()
	if _, err := client.CreateNodeProperty(ctx, "Person", nil, nil); err != nil {
		t.Fatalf("empty CreateNodeProperty: %v", err)
	}
	if _, err := client.DropNodeProperty(ctx, "Person", nil); err != nil {
		t.Fatalf("empty DropNodeProperty: %v", err)
	}
	if _, err := client.DropEdgeLabel(ctx, nil); err != nil {
		t.Fatalf("empty DropEdgeLabel: %v", err)
	}
	if rec.queryCount() != 0 {
		t.Fatalf("expected 0 queries for empty DDL slices, got %d", rec.queryCount())
	}
}

// =============================================================================
// DR-03: All 5 Convenience Parsers
// =============================================================================

func mustPBTV(t *testing.T, v interface{}) *pb.TypedValue {
	t.Helper()
	tv, err := NewTypedValue(v)
	if err != nil {
		t.Fatalf("NewTypedValue(%v): %v", v, err)
	}
	return &pb.TypedValue{
		Type:   pb.PropertyType(tv.Type),
		Data:   tv.Data,
		IsNull: tv.IsNull,
	}
}

func TestOpen77_DR03_ShowAlgos_MapAndLegacy(t *testing.T) {
	// 1. Server single-column "algorithm" MapValue format
	algoMapTV, err := NewTypedValue(map[string]interface{}{
		"name":        "pagerank",
		"category":    "centrality",
		"version":     "1.0",
		"description": "PageRank algorithm",
		"modes":       []interface{}{"stream", "write"},
		"parameters":  map[string]interface{}{"damping": 0.85},
	})
	if err != nil {
		t.Fatalf("encode algo map: %v", err)
	}
	resp := NewResponse([]string{"algorithm"}, []*Row{{Values: []*TypedValue{algoMapTV}}}, 1, false, nil, 0)
	algos, err := parseAlgoInfoRows(resp)
	if err != nil || len(algos) != 1 {
		t.Fatalf("parseAlgoInfoRows(map) = (%+v, %v)", algos, err)
	}
	a := algos[0]
	if a.Name != "pagerank" || a.Category != "centrality" || a.Version != "1.0" || a.Description != "PageRank algorithm" {
		t.Fatalf("algo fields mismatch: %+v", a)
	}
	if len(a.Modes) != 2 || a.Modes[0] != "stream" || a.Modes[1] != "write" {
		t.Fatalf("algo modes = %v, want [stream write]", a.Modes)
	}
	if !strings.Contains(a.Parameters, "damping") {
		t.Fatalf("algo parameters = %q, want JSON containing damping", a.Parameters)
	}

	// 2. Legacy multi-column format fallback
	nTV, _ := NewTypedValue("louvain")
	dTV, _ := NewTypedValue("Community detection")
	vTV, _ := NewTypedValue("2.0")
	pTV, _ := NewTypedValue("max_iter")
	legacyResp := NewResponse(
		[]string{"name", "description", "version", "parameters"},
		[]*Row{{Values: []*TypedValue{nTV, dTV, vTV, pTV}}},
		1, false, nil, 0,
	)
	legacyAlgos, err := parseAlgoInfoRows(legacyResp)
	if err != nil || len(legacyAlgos) != 1 {
		t.Fatalf("parseAlgoInfoRows(legacy) = (%+v, %v)", legacyAlgos, err)
	}
	if legacyAlgos[0].Name != "louvain" || legacyAlgos[0].Version != "2.0" || legacyAlgos[0].Parameters != "max_iter" {
		t.Fatalf("legacy algo mismatch: %+v", legacyAlgos[0])
	}
}

func TestOpen77_DR03_Stats_CamelAndSnakeCase(t *testing.T) {
	// 1. Server camelCase format
	camelTV, err := NewTypedValue(map[string]interface{}{
		"graphName": "miniCircle",
		"nodeCount": int64(111),
		"edgeCount": int64(222),
		"labelCounts": map[string]interface{}{
			"Person": int64(50),
			"Movie":  int64(61),
		},
		"edgeLabelCounts": map[string]interface{}{
			"ACTED_IN": int64(222),
		},
		"nodePropertyStats": map[string]interface{}{
			"Person": map[string]interface{}{"name": int64(50), "age": int64(48)},
		},
		"edgePropertyStats": map[string]interface{}{
			"ACTED_IN": map[string]interface{}{"role": int64(200)},
		},
	})
	if err != nil {
		t.Fatalf("encode camel stats: %v", err)
	}
	gs, err := parseGraphStats(NewResponse([]string{"stats"}, []*Row{{Values: []*TypedValue{camelTV}}}, 1, false, nil, 0))
	if err != nil {
		t.Fatalf("parseGraphStats(camel): %v", err)
	}
	if gs.GraphName != "miniCircle" || gs.NodeCount != 111 || gs.EdgeCount != 222 {
		t.Fatalf("camel stats scalars mismatch: %+v", gs)
	}
	if gs.LabelCounts["Person"] != 50 || gs.LabelCounts["Movie"] != 61 {
		t.Fatalf("LabelCounts = %v", gs.LabelCounts)
	}
	if gs.EdgeLabelCounts["ACTED_IN"] != 222 {
		t.Fatalf("EdgeLabelCounts = %v", gs.EdgeLabelCounts)
	}
	if gs.NodePropertyStats["Person"]["age"] != 48 || gs.EdgePropertyStats["ACTED_IN"]["role"] != 200 {
		t.Fatalf("property stats = node:%v edge:%v", gs.NodePropertyStats, gs.EdgePropertyStats)
	}

	// 2. Legacy snake_case fallback
	snakeTV, err := NewTypedValue(map[string]interface{}{
		"graph_name":   "legacy_g",
		"node_count":   int64(7),
		"edge_count":   int64(9),
		"label_counts": map[string]interface{}{"A": int64(7)},
	})
	if err != nil {
		t.Fatalf("encode snake stats: %v", err)
	}
	gs2, err := parseGraphStats(NewResponse([]string{"stats"}, []*Row{{Values: []*TypedValue{snakeTV}}}, 1, false, nil, 0))
	if err != nil {
		t.Fatalf("parseGraphStats(snake): %v", err)
	}
	if gs2.GraphName != "legacy_g" || gs2.NodeCount != 7 || gs2.EdgeCount != 9 || gs2.LabelCounts["A"] != 7 {
		t.Fatalf("snake stats mismatch: %+v", gs2)
	}
}

func TestOpen77_DR03_ShowIndex_PrefixLengthNullIntComposite(t *testing.T) {
	strTV := func(s string) *TypedValue { tv, _ := NewTypedValue(s); return tv }
	intTV := func(n int64) *TypedValue { tv, _ := NewTypedValue(n); return tv }
	nullTV := &TypedValue{Type: PropertyTypeNull, IsNull: true}

	cols := []string{"index_name", "entity_type", "label", "property", "prefix_length", "status"}
	rows := []*Row{
		{Values: []*TypedValue{strTV("idx_full"), strTV("NODE"), strTV("Person"), strTV("name"), nullTV, strTV("ACTIVE")}},
		{Values: []*TypedValue{strTV("idx_pfx"), strTV("NODE"), strTV("Person"), strTV("name"), intTV(10), strTV("ACTIVE")}},
		{Values: []*TypedValue{strTV("idx_comp"), strTV("NODE"), strTV("Person"), strTV("name, email"), strTV("10, -"), strTV("ACTIVE")}},
	}
	indexes, err := parseIndexInfoRows(NewResponse(cols, rows, 3, false, nil, 0))
	if err != nil || len(indexes) != 3 {
		t.Fatalf("parseIndexInfoRows = (%+v, %v)", indexes, err)
	}

	// Full index: NULL must NOT be coerced to 0
	if indexes[0].PrefixLength != nil || indexes[0].PrefixLengths != "" {
		t.Errorf("full index: PrefixLength=%v PrefixLengths=%q, want (nil, \"\")", indexes[0].PrefixLength, indexes[0].PrefixLengths)
	}
	// Single prefix index: integer 10
	if indexes[1].PrefixLength == nil || *indexes[1].PrefixLength != 10 || indexes[1].PrefixLengths != "10" {
		t.Errorf("single prefix index: PrefixLength=%v PrefixLengths=%q, want (*10, \"10\")", indexes[1].PrefixLength, indexes[1].PrefixLengths)
	}
	// Composite prefix index: "10, -" must NOT be coerced to 0
	if indexes[2].PrefixLength != nil || indexes[2].PrefixLengths != "10, -" {
		t.Errorf("composite index: PrefixLength=%v PrefixLengths=%q, want (nil, \"10, -\")", indexes[2].PrefixLength, indexes[2].PrefixLengths)
	}
}

func TestOpen77_DR03_ParsePropertyString_ParameterizedAndConstraints(t *testing.T) {
	input := "id INT64 NOT NULL UNIQUE, price DECIMAL(10, 2) NOT NULL DEFAULT 0.00, emb VECTOR(128), tags LIST<INT64>, uniq SET<STRING>, meta MAP<STRING, INT64>, `first name` STRING NOT NULL"
	defs := types.ParsePropertyString(input)
	want := []types.PropertyDef{
		{Name: "id", Type: PropertyTypeInt64},
		{Name: "price", Type: PropertyTypeDecimal},
		{Name: "emb", Type: PropertyTypeVector},
		{Name: "tags", Type: PropertyTypeList},
		{Name: "uniq", Type: PropertyTypeSet},
		{Name: "meta", Type: PropertyTypeMap},
		{Name: "first name", Type: PropertyTypeString},
	}
	if len(defs) != len(want) {
		t.Fatalf("ParsePropertyString returned %d defs: %+v, want %d", len(defs), defs, len(want))
	}
	for i := range want {
		if defs[i] != want[i] {
			t.Errorf("def[%d] = %+v, want %+v", i, defs[i], want[i])
		}
	}
}

type labelTypeServer struct {
	pb.UnimplementedSessionServiceServer
	pb.UnimplementedQueryServiceServer
	mu      sync.Mutex
	queries []string
	labels  []struct {
		name string
		typ  string
	}
}

func (s *labelTypeServer) Login(context.Context, *pb.LoginRequest) (*pb.LoginResponse, error) {
	return &pb.LoginResponse{SessionId: 1, ServerVersion: "6.3.9"}, nil
}

func (s *labelTypeServer) Gql(_ context.Context, req *pb.GqlRequest) (*pb.GqlResponse, error) {
	q := req.GetGql()
	s.mu.Lock()
	s.queries = append(s.queries, q)
	labels := append([]struct {
		name string
		typ  string
	}(nil), s.labels...)
	s.mu.Unlock()

	if strings.EqualFold(strings.TrimSpace(q), "SHOW LABELS") {
		rows := make([]*pb.Row, 0, len(labels))
		for _, l := range labels {
			tvName, _ := NewTypedValue([]interface{}{l.name})
			tvType, _ := NewTypedValue(l.typ)
			rows = append(rows, &pb.Row{Values: []*pb.TypedValue{
				{Type: pb.PropertyType(tvName.Type), Data: tvName.Data},
				{Type: pb.PropertyType(tvType.Type), Data: tvType.Data},
			}})
		}
		return &pb.GqlResponse{
			Columns:  []string{"label", "type"},
			Rows:     rows,
			RowCount: int64(len(rows)),
		}, nil
	}
	return &pb.GqlResponse{}, nil
}

func TestOpen77_DR03_CreateLabelIfNotExist_RespectsDBType(t *testing.T) {
	srv := &labelTypeServer{
		labels: []struct {
			name string
			typ  string
		}{
			{name: "Related", typ: "EDGE"},
			{name: "Person", typ: "NODE"},
		},
	}
	addr := startNodeWith(t, func(s *grpc.Server) {
		pb.RegisterSessionServiceServer(s, srv)
		pb.RegisterQueryServiceServer(s, srv)
	})
	client, err := NewClient(NewConfigBuilder().Hosts(addr).DefaultGraph("g").HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	// EDGE "Related" exists -> creating NODE "Related" MUST proceed (not be skipped).
	created, err := client.CreateLabelIfNotExist(ctx, types.DBTypeNode, "Related", nil, nil)
	if err != nil || !created {
		t.Fatalf("CreateLabelIfNotExist(NODE, Related) = (%v, %v), want (true, nil)", created, err)
	}
	// NODE "Person" exists -> creating EDGE "Person" MUST proceed.
	created, err = client.CreateLabelIfNotExist(ctx, types.DBTypeEdge, "Person", nil, nil)
	if err != nil || !created {
		t.Fatalf("CreateLabelIfNotExist(EDGE, Person) = (%v, %v), want (true, nil)", created, err)
	}
	// NODE "Person" exists -> creating NODE "Person" MUST be skipped.
	created, err = client.CreateLabelIfNotExist(ctx, types.DBTypeNode, "Person", nil, nil)
	if err != nil || created {
		t.Fatalf("CreateLabelIfNotExist(NODE, Person) = (%v, %v), want (false, nil)", created, err)
	}
}

// =============================================================================
// DR-04: current_graph, autoReconnect after DROP GRAPH, reloginActiveHost, AlterGraph
// =============================================================================

type dr04Server struct {
	pb.UnimplementedSessionServiceServer
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedGraphServiceServer

	mu             sync.Mutex
	nextSID        uint64
	droppedGraphs  map[string]bool
	loginRequests  []string
	useRequests    []string
	lastGqlGraph   string
	expireNextGql  bool
	alterReturnOld bool
}

func (s *dr04Server) Login(_ context.Context, req *pb.LoginRequest) (*pb.LoginResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loginRequests = append(s.loginRequests, req.GetDefaultGraph())
	if dg := req.GetDefaultGraph(); dg != "" && s.droppedGraphs[dg] {
		return nil, status.Errorf(codes.NotFound, "graph %q does not exist", dg)
	}
	s.nextSID++
	return &pb.LoginResponse{
		SessionId:     s.nextSID,
		ServerVersion: "6.3.9",
		CurrentGraph:  req.GetDefaultGraph(),
	}, nil
}

func (s *dr04Server) UseGraph(_ context.Context, req *pb.UseGraphRequest) (*pb.UseGraphResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.useRequests = append(s.useRequests, req.GetName())
	if s.droppedGraphs[req.GetName()] {
		return nil, status.Errorf(codes.NotFound, "graph %q does not exist", req.GetName())
	}
	return &pb.UseGraphResponse{Success: true}, nil
}

func (s *dr04Server) DropGraph(_ context.Context, req *pb.DropGraphRequest) (*pb.DropGraphResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.droppedGraphs[req.GetName()] = true
	return &pb.DropGraphResponse{Success: true}, nil
}

func (s *dr04Server) Gql(_ context.Context, req *pb.GqlRequest) (*pb.GqlResponse, error) {
	s.mu.Lock()
	s.lastGqlGraph = req.GetGraphName()
	if s.expireNextGql {
		s.expireNextGql = false
		s.mu.Unlock()
		return nil, expiredBeforeRun
	}
	q := strings.TrimSpace(req.GetGql())
	alterOld := s.alterReturnOld
	s.mu.Unlock()

	if strings.HasPrefix(strings.ToUpper(q), "DROP GRAPH") {
		parts := strings.Fields(q)
		name := strings.Trim(parts[len(parts)-1], ";`\"'")
		s.mu.Lock()
		s.droppedGraphs[name] = true
		s.mu.Unlock()
		return &pb.GqlResponse{CurrentGraph: ""}, nil
	}
	if strings.HasPrefix(strings.ToUpper(q), "ALTER GRAPH") && alterOld {
		// Simulate pre-O77-11 server returning stale graph name
		return &pb.GqlResponse{CurrentGraph: req.GetGraphName()}, nil
	}
	return &pb.GqlResponse{CurrentGraph: ""}, nil
}

func (s *dr04Server) GqlStream(req *pb.GqlRequest, stream pb.QueryService_GqlStreamServer) error {
	return stream.Send(&pb.GqlResponse{HasMore: false, CurrentGraph: ""})
}

func TestOpen77_DR04_CurrentGraphAutoReconnectReloginAndAlterGraph(t *testing.T) {
	srv := &dr04Server{droppedGraphs: map[string]bool{}}
	addr := startNodeWith(t, func(s *grpc.Server) {
		pb.RegisterSessionServiceServer(s, srv)
		pb.RegisterQueryServiceServer(s, srv)
		pb.RegisterGraphServiceServer(s, srv)
	})

	client, err := NewClient(NewConfigBuilder().Hosts(addr).DefaultGraph("init_g").HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	// 1. Initial Login sends config.DefaultGraph ("init_g").
	if _, err := client.Login(ctx, "root", "root"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if got := client.sessions.GetDefaultGraph(); got != "init_g" {
		t.Fatalf("initial defaultGraph = %q, want init_g", got)
	}

	// 2. DROP GRAPH <self> via Gql clears cached default graph to "" (NOT "default"),
	// and subsequent Gql sends GraphName="" (does NOT fall back to config.DefaultGraph).
	if _, err := client.Gql(ctx, "DROP GRAPH init_g", nil); err != nil {
		t.Fatalf("DROP GRAPH init_g: %v", err)
	}
	if got := client.sessions.GetDefaultGraph(); got != "" {
		t.Fatalf("after DROP GRAPH init_g: defaultGraph = %q, want empty", got)
	}
	if _, err := client.Gql(ctx, "SHOW GRAPHS", &QueryConfig{ReadOnly: true}); err != nil {
		t.Fatalf("SHOW GRAPHS after drop: %v", err)
	}
	srv.mu.Lock()
	gotSent := srv.lastGqlGraph
	srv.mu.Unlock()
	if gotSent != "" {
		t.Fatalf("Gql after DROP GRAPH sent GraphName = %q, want empty", gotSent)
	}

	// 3. autoReconnect after dropping initial config.DefaultGraph succeeds by sending DefaultGraph="".
	srv.mu.Lock()
	srv.expireNextGql = true
	srv.mu.Unlock()
	if _, err := client.Gql(ctx, "SHOW GRAPHS", &QueryConfig{ReadOnly: true}); err != nil {
		t.Fatalf("autoReconnect after DROP GRAPH failed: %v", err)
	}
	srv.mu.Lock()
	reLoginGraph := srv.loginRequests[len(srv.loginRequests)-1]
	useCount := len(srv.useRequests)
	srv.mu.Unlock()
	if reLoginGraph != "" {
		t.Fatalf("autoReconnect Login sent DefaultGraph = %q, want empty", reLoginGraph)
	}
	if useCount != 0 {
		t.Fatalf("autoReconnect unexpectedly called UseGraph %d times when activeGraph was empty", useCount)
	}

	// 4. Switch to "other_g" while "init_g" stays dropped; reloginActiveHostLocked sends DefaultGraph=""
	// and restores "other_g" via UseGraph.
	if err := client.UseGraph(ctx, "other_g"); err != nil {
		t.Fatalf("UseGraph(other_g): %v", err)
	}
	if err := client.reloginActiveHost(ctx); err != nil {
		t.Fatalf("reloginActiveHost after dropped init_g failed: %v", err)
	}
	srv.mu.Lock()
	reLoginGraph = srv.loginRequests[len(srv.loginRequests)-1]
	lastUse := srv.useRequests[len(srv.useRequests)-1]
	srv.mu.Unlock()
	if reLoginGraph != "" {
		t.Fatalf("reloginActiveHost Login sent DefaultGraph = %q, want empty", reLoginGraph)
	}
	if lastUse != "other_g" || client.sessions.GetDefaultGraph() != "other_g" {
		t.Fatalf("reloginActiveHost restore: lastUse=%q cached=%q, want other_g", lastUse, client.sessions.GetDefaultGraph())
	}

	// 5. AlterGraph rename updates cached graph even when server returns stale CurrentGraph.
	srv.mu.Lock()
	srv.alterReturnOld = true
	srv.mu.Unlock()
	if _, err := client.AlterGraph(ctx, "other_g", "renamed_g", nil); err != nil {
		t.Fatalf("AlterGraph: %v", err)
	}
	if got := client.sessions.GetDefaultGraph(); got != "renamed_g" {
		t.Fatalf("after AlterGraph rename: defaultGraph = %q, want renamed_g", got)
	}
	// Renaming a non-active graph does not overwrite active graph.
	if _, err := client.AlterGraph(ctx, "unrelated_a", "unrelated_b", nil); err != nil {
		t.Fatalf("AlterGraph unrelated: %v", err)
	}
	if got := client.sessions.GetDefaultGraph(); got != "renamed_g" {
		t.Fatalf("after unrelated AlterGraph: defaultGraph = %q, want renamed_g", got)
	}

	// 6. Compound USE GRAPH g1; DROP GRAPH g1 via Gql and GqlStream clears cache to "".
	if _, err := client.Gql(ctx, "USE GRAPH renamed_g; DROP GRAPH renamed_g", nil); err != nil {
		t.Fatalf("compound DROP via Gql: %v", err)
	}
	if got := client.sessions.GetDefaultGraph(); got != "" {
		t.Fatalf("after compound Gql self-drop: defaultGraph = %q, want empty", got)
	}

	client.sessions.SetDefaultGraph("stream_g")
	if err := client.GqlStream(ctx, "USE GRAPH stream_g; DROP GRAPH stream_g", nil, func(*Response) error { return nil }); err != nil {
		t.Fatalf("compound DROP via GqlStream: %v", err)
	}
	if got := client.sessions.GetDefaultGraph(); got != "" {
		t.Fatalf("after compound GqlStream self-drop: defaultGraph = %q, want empty", got)
	}
}

// =============================================================================
// DR-07: WithTransactionRetry rollback uses live context on caller cancellation
// =============================================================================

type dr07TxServer struct {
	pb.UnimplementedTransactionServiceServer

	rollbackCalled     atomic.Bool
	rollbackTxID       atomic.Uint64
	rollbackCtxErr     atomic.Value
	rollbackHasDeadlin atomic.Bool
}

func (s *dr07TxServer) Begin(context.Context, *pb.BeginRequest) (*pb.BeginResponse, error) {
	return &pb.BeginResponse{TransactionId: 777}, nil
}

func (s *dr07TxServer) Rollback(ctx context.Context, req *pb.RollbackRequest) (*pb.RollbackResponse, error) {
	s.rollbackCalled.Store(true)
	s.rollbackTxID.Store(req.GetTransactionId())
	if err := ctx.Err(); err != nil {
		s.rollbackCtxErr.Store(err)
	}
	_, hasDeadline := ctx.Deadline()
	s.rollbackHasDeadlin.Store(hasDeadline)
	return &pb.RollbackResponse{Success: true}, nil
}

func TestOpen77_DR07_WithTransactionRetryRollbackSurvivesCancelledContext(t *testing.T) {
	srv := &dr07TxServer{}
	addr := startNodeWith(t, func(s *grpc.Server) {
		pb.RegisterTransactionServiceServer(s, srv)
	})
	client, err := NewClient(NewConfigBuilder().Hosts(addr).HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	err = client.WithTransactionRetry(ctx, "g", false, 0, func(txID uint64) error {
		cancel() // Caller context is cancelled before fn returns!
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WithTransactionRetry err = %v, want context.Canceled", err)
	}
	if !srv.rollbackCalled.Load() {
		t.Fatal("server never received Rollback when caller ctx was cancelled")
	}
	if got := srv.rollbackTxID.Load(); got != 777 {
		t.Fatalf("Rollback txID = %d, want 777", got)
	}
	if v := srv.rollbackCtxErr.Load(); v != nil {
		t.Fatalf("Rollback received cancelled context error: %v", v)
	}
	if !srv.rollbackHasDeadlin.Load() {
		t.Fatal("Rollback context should carry a bounded cleanup deadline")
	}
}

// =============================================================================
// DR-09: TimeoutSeconds ceiling & per-RPC gRPC deadline propagation
// =============================================================================

type dr09DeadlineServer struct {
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedSessionServiceServer
	pb.UnimplementedAdminServiceServer
	pb.UnimplementedHealthServer

	mu         sync.Mutex
	deadlines  map[string]time.Duration // -1 means no deadline
}

func (s *dr09DeadlineServer) record(method string, ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deadlines == nil {
		s.deadlines = make(map[string]time.Duration)
	}
	if d, ok := ctx.Deadline(); ok {
		s.deadlines[method] = time.Until(d)
	} else {
		s.deadlines[method] = -1
	}
}

func (s *dr09DeadlineServer) get(method string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deadlines[method]
}

func (s *dr09DeadlineServer) Gql(ctx context.Context, _ *pb.GqlRequest) (*pb.GqlResponse, error) {
	s.record("Gql", ctx)
	return &pb.GqlResponse{}, nil
}

func (s *dr09DeadlineServer) GqlStream(_ *pb.GqlRequest, stream pb.QueryService_GqlStreamServer) error {
	s.record("GqlStream", stream.Context())
	return stream.Send(&pb.GqlResponse{HasMore: false})
}

func (s *dr09DeadlineServer) Explain(ctx context.Context, _ *pb.GqlRequest) (*pb.ExplainResponse, error) {
	s.record("Explain", ctx)
	return &pb.ExplainResponse{Plan: "ok"}, nil
}

func (s *dr09DeadlineServer) Profile(ctx context.Context, _ *pb.GqlRequest) (*pb.ProfileResponse, error) {
	s.record("Profile", ctx)
	return &pb.ProfileResponse{Profile: "ok"}, nil
}

func (s *dr09DeadlineServer) Ping(ctx context.Context, _ *pb.PingRequest) (*pb.PingResponse, error) {
	s.record("Ping", ctx)
	return &pb.PingResponse{LatencyNs: 1}, nil
}

func (s *dr09DeadlineServer) Check(ctx context.Context, _ *pb.HealthCheckRequest) (*pb.HealthCheckResponse, error) {
	s.record("Check", ctx)
	return &pb.HealthCheckResponse{Status: pb.HealthStatus_HEALTH_STATUS_SERVING}, nil
}

func (s *dr09DeadlineServer) Compact(ctx context.Context, _ *pb.CompactRequest) (*pb.CompactResponse, error) {
	s.record("Compact", ctx)
	return &pb.CompactResponse{Success: true}, nil
}

func (s *dr09DeadlineServer) WaitForComputeTopology(ctx context.Context, _ *pb.WaitForComputeTopologyRequest) (*pb.WaitForComputeTopologyResponse, error) {
	s.record("WaitForComputeTopology", ctx)
	return &pb.WaitForComputeTopologyResponse{Ready: true}, nil
}

func (s *dr09DeadlineServer) GetStatistics(ctx context.Context, _ *pb.GetStatisticsRequest) (*pb.GetStatisticsResponse, error) {
	s.record("GetStatistics", ctx)
	return &pb.GetStatisticsResponse{}, nil
}

func TestOpen77_DR09_TimeoutSecondsRoundsUp(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want int
	}{
		{0, 0},
		{1 * time.Millisecond, 1},
		{500 * time.Millisecond, 1},
		{999 * time.Millisecond, 1},
		{1000 * time.Millisecond, 1},
		{1001 * time.Millisecond, 2},
		{30 * time.Second, 30},
	}
	for _, tc := range cases {
		cfg := &Config{Timeout: tc.d}
		if got := cfg.TimeoutSeconds(); got != tc.want {
			t.Errorf("TimeoutSeconds(%v) = %d, want %d", tc.d, got, tc.want)
		}
	}
}

func TestOpen77_DR09_GrpcDeadlinePropagation(t *testing.T) {
	srv := &dr09DeadlineServer{}
	addr := startNodeWith(t, func(s *grpc.Server) {
		pb.RegisterQueryServiceServer(s, srv)
		pb.RegisterSessionServiceServer(s, srv)
		pb.RegisterAdminServiceServer(s, srv)
		pb.RegisterHealthServer(s, srv)
	})

	client, err := NewClient(NewConfigBuilder().Hosts(addr).Timeout(10 * time.Second).HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	bg := context.Background()

	// 1. QueryConfig.Timeout attaches real gRPC deadline (~2s).
	if _, err := client.Gql(bg, "RETURN 1", &QueryConfig{Timeout: 2}); err != nil {
		t.Fatalf("Gql: %v", err)
	}
	if d := srv.get("Gql"); d <= 0 || d > 2500*time.Millisecond {
		t.Errorf("Gql(Timeout=2) wire deadline = %v, want ~2s", d)
	}

	// 2. Tighter caller ctx deadline (300ms) is respected over QueryConfig.Timeout (5s).
	tightCtx, tightCancel := context.WithTimeout(bg, 300*time.Millisecond)
	_, err = client.Gql(tightCtx, "RETURN 1", &QueryConfig{Timeout: 5})
	tightCancel()
	if err != nil {
		t.Fatalf("Gql tightCtx: %v", err)
	}
	if d := srv.get("Gql"); d <= 0 || d > 350*time.Millisecond {
		t.Errorf("Gql(tight 300ms, Timeout=5) wire deadline = %v, want <=350ms", d)
	}

	// 3. GqlStream, Explain, Profile also propagate QueryConfig.Timeout / Config.Timeout.
	if err := client.GqlStream(bg, "RETURN 1", &QueryConfig{Timeout: 3}, func(*Response) error { return nil }); err != nil {
		t.Fatalf("GqlStream: %v", err)
	}
	if d := srv.get("GqlStream"); d <= 0 || d > 3500*time.Millisecond {
		t.Errorf("GqlStream(Timeout=3) wire deadline = %v, want ~3s", d)
	}
	if _, err := client.Explain(bg, "RETURN 1", &QueryConfig{Timeout: 4}); err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if d := srv.get("Explain"); d <= 0 || d > 4500*time.Millisecond {
		t.Errorf("Explain(Timeout=4) wire deadline = %v, want ~4s", d)
	}
	if _, err := client.Profile(bg, "RETURN 1", nil); err != nil {
		t.Fatalf("Profile: %v", err)
	}
	if d := srv.get("Profile"); d <= 5*time.Second || d > 11*time.Second {
		t.Errorf("Profile(default 10s) wire deadline = %v, want ~10s", d)
	}

	// 4. Fast non-query RPCs receive Config.Timeout (~10s).
	if _, err := client.Ping(bg); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if d := srv.get("Ping"); d <= 5*time.Second || d > 11*time.Second {
		t.Errorf("Ping wire deadline = %v, want ~10s", d)
	}
	if _, err := client.HealthCheckDetails(bg, ""); err != nil {
		t.Fatalf("HealthCheckDetails: %v", err)
	}
	if d := srv.get("Check"); d <= 5*time.Second || d > 11*time.Second {
		t.Errorf("Check wire deadline = %v, want ~10s", d)
	}
	if _, err := client.GetStatistics(bg, "g"); err != nil {
		t.Fatalf("GetStatistics: %v", err)
	}
	if d := srv.get("GetStatistics"); d <= 5*time.Second || d > 11*time.Second {
		t.Errorf("GetStatistics wire deadline = %v, want ~10s", d)
	}

	// 5. Compact is NOT clamped to Config.Timeout (unbounded when caller ctx has no deadline).
	if _, err := client.Compact(bg); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if d := srv.get("Compact"); d != -1 {
		t.Errorf("Compact(bg) wire deadline = %v, want unbounded (-1)", d)
	}

	// 6. WaitForComputeTopology(60s) gets 60s + 5s (~65s), NOT clamped to 10s Config.Timeout.
	if _, err := client.WaitForComputeTopology(bg, "g", 60*time.Second); err != nil {
		t.Fatalf("WaitForComputeTopology(60s): %v", err)
	}
	if d := srv.get("WaitForComputeTopology"); d < 62*time.Second || d > 66*time.Second {
		t.Errorf("WaitForComputeTopology(60s) wire deadline = %v, want ~65s", d)
	}
	// Tighter caller deadline (2s) is respected by WaitForComputeTopology(60s).
	tightTopo, tightTopoCancel := context.WithTimeout(bg, 2*time.Second)
	_, err = client.WaitForComputeTopology(tightTopo, "g", 60*time.Second)
	tightTopoCancel()
	if err != nil {
		t.Fatalf("WaitForComputeTopology tight: %v", err)
	}
	if d := srv.get("WaitForComputeTopology"); d <= 0 || d > 2500*time.Millisecond {
		t.Errorf("WaitForComputeTopology(tight 2s) wire deadline = %v, want <=2.5s", d)
	}

	// 7. Config.Timeout == 0 ("no timeout") attaches NO deadline on Gql or fast RPCs.
	noTimeoutClient, err := NewClient(NewConfigBuilder().Hosts(addr).Timeout(0).HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatalf("NewClient(Timeout=0): %v", err)
	}
	t.Cleanup(func() { _ = noTimeoutClient.Close() })
	if _, err := noTimeoutClient.Gql(bg, "RETURN 1", nil); err != nil {
		t.Fatalf("noTimeout Gql: %v", err)
	}
	if d := srv.get("Gql"); d != -1 {
		t.Errorf("Timeout=0 Gql wire deadline = %v, want unbounded (-1)", d)
	}
	if _, err := noTimeoutClient.Ping(bg); err != nil {
		t.Fatalf("noTimeout Ping: %v", err)
	}
	if d := srv.get("Ping"); d != -1 {
		t.Errorf("Timeout=0 Ping wire deadline = %v, want unbounded (-1)", d)
	}
}

// =============================================================================
// DR-11: DAY_TO_SECOND signed int32 nanos & PROPERTY_TYPE_ERROR string code
// =============================================================================

func TestOpen77_DR11_DayToSecondSignedNanosWireAndFormat(t *testing.T) {
	// Wire bytes for -PT0.5S: seconds=0, nanos=-500_000_000 (signed int32 LE)
	wire := make([]byte, 12)
	binary.LittleEndian.PutUint64(wire[0:8], 0)
	negNanos := int32(-500_000_000)
	binary.LittleEndian.PutUint32(wire[8:12], uint32(negNanos))

	tv := &TypedValue{Type: PropertyTypeDayToSecond, Data: wire}
	v, err := tv.ToGo()
	if err != nil {
		t.Fatalf("ToGo: %v", err)
	}
	dts, ok := v.(DayToSecond)
	if !ok {
		t.Fatalf("got %T, want DayToSecond", v)
	}
	if dts.Seconds != 0 || dts.Nanoseconds != -500_000_000 {
		t.Fatalf("decoded = %+v, want {0, -500000000}", dts)
	}

	formatted, err := tv.FormatValue()
	if err != nil || formatted != "-PT0.5S" {
		t.Fatalf("FormatValue = (%q, %v), want (-PT0.5S, nil)", formatted, err)
	}

	parsedTV, err := NewTypedValueFromString("-PT0.5S", PropertyTypeDayToSecond)
	if err != nil {
		t.Fatalf("NewTypedValueFromString(-PT0.5S): %v", err)
	}
	if string(parsedTV.Data) != string(wire) {
		t.Fatalf("re-encoded wire bytes = %x, want %x", parsedTV.Data, wire)
	}
	pv, _ := parsedTV.ToGo()
	if pv.(DayToSecond) != (DayToSecond{Seconds: 0, Nanoseconds: -500_000_000}) {
		t.Fatalf("parsed DayToSecond = %+v", pv)
	}
}

func TestOpen77_DR11_PropertyTypeErrorStringAndNumericCode(t *testing.T) {
	cases := []struct {
		name        string
		payload     string
		wantCode    int
		wantCodeStr string
		wantMsg     string
	}{
		{
			name:        "string_code",
			payload:     `{"code":"PROPERTY_TYPE_ERROR","message":"cannot convert string to int"}`,
			wantCode:    0,
			wantCodeStr: "PROPERTY_TYPE_ERROR",
			wantMsg:     "cannot convert string to int",
		},
		{
			name:        "numeric_string_code",
			payload:     `{"code":"5017","message":"parse error"}`,
			wantCode:    5017,
			wantCodeStr: "5017",
			wantMsg:     "parse error",
		},
		{
			name:        "legacy_numeric_code",
			payload:     `{"code":1001,"message":"Something went wrong"}`,
			wantCode:    1001,
			wantCodeStr: "1001",
			wantMsg:     "Something went wrong",
		},
		{
			name:        "plain_non_json",
			payload:     "raw error text",
			wantCode:    0,
			wantCodeStr: "",
			wantMsg:     "raw error text",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tv := &TypedValue{Type: PropertyTypeError, Data: []byte(tc.payload)}
			v, err := tv.ToGo()
			if err != nil {
				t.Fatalf("ToGo: %v", err)
			}
			ge, ok := v.(*types.GqldbError)
			if !ok {
				t.Fatalf("got %T, want *types.GqldbError", v)
			}
			if ge.Code != tc.wantCode || ge.CodeStr != tc.wantCodeStr || ge.Message != tc.wantMsg || ge.Error() != tc.wantMsg {
				t.Fatalf("decoded = {Code:%d CodeStr:%q Message:%q}, want {Code:%d CodeStr:%q Message:%q}",
					ge.Code, ge.CodeStr, ge.Message, tc.wantCode, tc.wantCodeStr, tc.wantMsg)
			}
		})
	}
}
