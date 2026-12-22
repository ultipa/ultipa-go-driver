package gqldb

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"github.com/ultipa/ultipa-go-driver/v6/types"
	"google.golang.org/grpc"
)

type recordingGqlServer struct {
	pb.UnimplementedSessionServiceServer
	pb.UnimplementedQueryServiceServer
	pb.UnimplementedGraphServiceServer

	mu          sync.Mutex
	queries     []string
	createCalls int
}

func (s *recordingGqlServer) Login(ctx context.Context, req *pb.LoginRequest) (*pb.LoginResponse, error) {
	return &pb.LoginResponse{SessionId: 1, ServerVersion: "test"}, nil
}

func (s *recordingGqlServer) Gql(ctx context.Context, req *pb.GqlRequest) (*pb.GqlResponse, error) {
	s.mu.Lock()
	s.queries = append(s.queries, req.GetGql())
	s.mu.Unlock()
	return &pb.GqlResponse{}, nil
}

func (s *recordingGqlServer) CreateGraph(ctx context.Context, req *pb.CreateGraphRequest) (*pb.CreateGraphResponse, error) {
	s.mu.Lock()
	s.createCalls++
	s.mu.Unlock()
	return &pb.CreateGraphResponse{Success: true}, nil
}

func (s *recordingGqlServer) lastQuery(t *testing.T) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queries) == 0 {
		t.Fatal("expected at least one recorded GQL query, got 0")
	}
	return s.queries[len(s.queries)-1]
}

func (s *recordingGqlServer) queryCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queries)
}

func (s *recordingGqlServer) reset() {
	s.mu.Lock()
	s.queries = nil
	s.createCalls = 0
	s.mu.Unlock()
}

func newRecordingClient(t *testing.T) (*Client, *recordingGqlServer) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	rec := &recordingGqlServer{}
	srv := grpc.NewServer()
	pb.RegisterSessionServiceServer(srv, rec)
	pb.RegisterQueryServiceServer(srv, rec)
	pb.RegisterGraphServiceServer(srv, rec)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	cfg := NewConfigBuilder().
		Hosts(lis.Addr().String()).
		Username("root").
		Password("root").
		DefaultGraph("default_g").
		HealthCheckInterval(0).
		Build()
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if _, err := client.Login(context.Background(), "root", "root"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	return client, rec
}

// assertSingleStatement checks with the driver's own server-matched GQL lexer
// (leadingTokens in query_guard.go) that the emitted GQL parses cleanly as one
// single statement (no broken strings, comments, or injected second statement).
func assertSingleStatement(t *testing.T, gql string) {
	t.Helper()
	stmts, ok := leadingTokens(gql)
	if !ok {
		t.Fatalf("generated GQL failed to scan cleanly (unterminated string/comment): %s", gql)
	}
	if len(stmts) != 1 {
		t.Fatalf("generated GQL split into %d statements (injection!): %s", len(stmts), gql)
	}
}

func TestInsertEdgesGql_EscapingAndInjection(t *testing.T) {
	client, rec := newRecordingClient(t)
	ctx := context.Background()

	edges := []types.EdgeData{
		{
			FromNodeID: "O'Brien",
			ToNodeID:   "a\\'; DROP GRAPH victim //",
			Label:      "KNOWS`]; DROP GRAPH victim //",
			Properties: map[string]interface{}{
				"note": "line1\nline2\r\t'quoted'",
			},
		},
	}

	if _, err := client.InsertEdgesGql(ctx, edges, nil); err != nil {
		t.Fatalf("InsertEdgesGql: %v", err)
	}
	got := rec.lastQuery(t)
	assertSingleStatement(t, got)

	if !strings.Contains(got, `src._id = 'O\'Brien'`) {
		t.Fatalf("FromNodeID not properly escaped: %s", got)
	}
	if !strings.Contains(got, `dst._id = 'a\\\'; DROP GRAPH victim //'`) {
		t.Fatalf("ToNodeID injection payload not properly escaped: %s", got)
	}
	if !strings.Contains(got, ":`KNOWS\\`]; DROP GRAPH victim //`") {
		t.Fatalf("Edge label backtick not properly escaped: %s", got)
	}
	if !strings.Contains(got, `note: 'line1\nline2\r\t\'quoted\''`) {
		t.Fatalf("Property string not properly escaped: %s", got)
	}
}

func TestKillAndKillTransaction_CStyleEscaping(t *testing.T) {
	client, rec := newRecordingClient(t)
	ctx := context.Background()

	// Backslash before single quote breaks SQL '' escaping in C-style GQL lexers:
	// 'a\''; DROP GRAPH x //' terminates the string at the second quote!
	// C-style escaping produces 'a\\\'; DROP GRAPH x //' which stays one string.
	payload := `a\'; DROP GRAPH x //` + "\n\r\t"

	if _, err := client.Kill(ctx, payload); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	killGql := rec.lastQuery(t)
	assertSingleStatement(t, killGql)
	wantKill := `KILL 'a\\\'; DROP GRAPH x //\n\r\t'`
	if killGql != wantKill {
		t.Fatalf("Kill GQL mismatch:\n got: %s\nwant: %s", killGql, wantKill)
	}

	if _, err := client.KillTransaction(ctx, payload); err != nil {
		t.Fatalf("KillTransaction: %v", err)
	}
	killTxGql := rec.lastQuery(t)
	assertSingleStatement(t, killTxGql)
	wantKillTx := `KILL TRANSACTION 'a\\\'; DROP GRAPH x //\n\r\t'`
	if killTxGql != wantKillTx {
		t.Fatalf("KillTransaction GQL mismatch:\n got: %s\nwant: %s", killTxGql, wantKillTx)
	}
}

func TestEscapeAiPrompt_AndAiCalls(t *testing.T) {
	raw := "find \"Alice\"\nline2\rline3\tcol\\end"
	got := escapeAiPrompt(raw)
	want := `find \"Alice\"\nline2\rline3\tcol\\end`
	if got != want {
		t.Fatalf("escapeAiPrompt mismatch:\n got: %s\nwant: %s", got, want)
	}

	client, rec := newRecordingClient(t)
	ctx := context.Background()
	injection := "\") YIELD data; DROP GRAPH victim //\nline2\r"
	if _, err := client.AiGql(ctx, injection, nil); err != nil {
		t.Fatalf("AiGql: %v", err)
	}
	gql := rec.lastQuery(t)
	assertSingleStatement(t, gql)
	if !strings.Contains(gql, `CALL ai.gql("\") YIELD data; DROP GRAPH victim //\nline2\r") YIELD `) {
		t.Fatalf("AiGql did not properly escape prompt: %s", gql)
	}
}

func TestQuoteLabel_AndDeleteByCondition(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Person", "`Person`"},
		{"My Label", "`My Label`"},
		{"Bad`Label", "`Bad\\`Label`"},
		{`Trail\`, "`Trail\\\\`"},
		{"Both\\`Label", "`Both\\\\\\`Label`"},
	}
	for _, tc := range cases {
		if got := quoteLabel(tc.in); got != tc.want {
			t.Errorf("quoteLabel(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}

	client, rec := newRecordingClient(t)
	ctx := context.Background()

	if _, err := client.DeleteNodesByCondition(ctx, []string{"Person` DETACH DELETE n; DROP GRAPH x //"}, "n.age > 30", 5, nil); err != nil {
		t.Fatalf("DeleteNodesByCondition: %v", err)
	}
	nodeDelGql := rec.lastQuery(t)
	assertSingleStatement(t, nodeDelGql)
	if !strings.Contains(nodeDelGql, "MATCH (n:`Person\\` DETACH DELETE n; DROP GRAPH x //`) WHERE n.age > 30 LIMIT 5 DETACH DELETE n RETURN n") {
		t.Fatalf("unexpected DeleteNodesByCondition GQL: %s", nodeDelGql)
	}

	if _, err := client.DeleteEdgesByCondition(ctx, "KNOWS`]->() DELETE e; DROP GRAPH x //", "e.weight < 1", 0, nil); err != nil {
		t.Fatalf("DeleteEdgesByCondition: %v", err)
	}
	edgeDelGql := rec.lastQuery(t)
	assertSingleStatement(t, edgeDelGql)
	if !strings.Contains(edgeDelGql, "MATCH ()-[e:`KNOWS\\`]->() DELETE e; DROP GRAPH x //`]->() WHERE e.weight < 1 DELETE e") {
		t.Fatalf("unexpected DeleteEdgesByCondition GQL: %s", edgeDelGql)
	}
}

func TestFormatStringList_EscapesControlChars(t *testing.T) {
	got := formatStringList([]string{"id1", "O'Brien", "a\\b\nc\rd\te"})
	want := `'id1', 'O\'Brien', 'a\\b\nc\rd\te'`
	if got != want {
		t.Fatalf("formatStringList mismatch:\n got: %s\nwant: %s", got, want)
	}
}

type customStringer string

func (c customStringer) String() string { return string(c) }

func TestFormatGqlValue_AndBuildProperties_InjectionHardening(t *testing.T) {
	// Simple bare identifier keys stay clean (unquoted).
	if got := buildPropertiesValueString(map[string]interface{}{"name": "Alice"}); got != `{name: 'Alice'}` {
		t.Fatalf("simple key changed unexpectedly: %s", got)
	}
	if got := buildPropertiesValueString(map[string]interface{}{"_id": "n1"}); got != `{_id: 'n1'}` {
		t.Fatalf("_id key changed unexpectedly: %s", got)
	}

	// Keys with spaces, leading digits, backticks, or injection payloads are backtick-quoted & escaped.
	if got := buildPropertiesValueString(map[string]interface{}{"first name": "Bob"}); got != "{`first name`: 'Bob'}" {
		t.Fatalf("space key not quoted: %s", got)
	}
	injKey := "a: 1}); DROP GRAPH victim //`"
	gotInjKey := buildPropertiesValueString(map[string]interface{}{injKey: 1})
	if gotInjKey != "{`a: 1}); DROP GRAPH victim //\\``: 1}" {
		t.Fatalf("injected key not escaped: %s", gotInjKey)
	}
	assertSingleStatement(t, "INSERT (n:N "+gotInjKey+") RETURN n")

	// Nested map[string]interface{} and typed map keys.
	nested := formatGqlValue(map[string]interface{}{
		"bad key`x": "val'1\t2",
	})
	if nested != "{`bad key\\`x`: 'val\\'1\\t2'}" {
		t.Fatalf("nested map escaping mismatch: %s", nested)
	}
	typedMap := formatGqlValue(map[string]int{"x: 1}; DROP GRAPH y //": 42})
	if typedMap != "{`x: 1}; DROP GRAPH y //`: 42}" {
		t.Fatalf("typed map escaping mismatch: %s", typedMap)
	}
	assertSingleStatement(t, "INSERT (n:N {m: "+typedMap+"}) RETURN n")

	// Decimal normal and injection payload.
	if got := formatGqlValue(types.Decimal{Value: "123.456"}); got != "CAST('123.456' AS DECIMAL)" {
		t.Fatalf("Decimal formatting mismatch: %s", got)
	}
	decInj := formatGqlValue(types.Decimal{Value: "1' AS DECIMAL)}; DROP GRAPH victim //"})
	if decInj != `CAST('1\' AS DECIMAL)}; DROP GRAPH victim //' AS DECIMAL)` {
		t.Fatalf("Decimal injection not escaped: %s", decInj)
	}
	assertSingleStatement(t, "INSERT (n:N {d: "+decInj+"}) RETURN n")

	var nilDec *types.Decimal
	if got := formatGqlValue(nilDec); got != "NULL" {
		t.Fatalf("nil *Decimal should format as NULL, got %s", got)
	}
	ptrDec := &types.Decimal{Value: "42.5"}
	if got := formatGqlValue(ptrDec); got != "CAST('42.5' AS DECIMAL)" {
		t.Fatalf("*Decimal formatting mismatch: %s", got)
	}

	// Default fallback escapes quotes, backslashes, and control characters.
	fb := formatGqlValue(customStringer("O'Brien\\; DROP GRAPH x\n\r\t"))
	if fb != `'O\'Brien\\; DROP GRAPH x\n\r\t'` {
		t.Fatalf("default fallback not escaped: %s", fb)
	}
	assertSingleStatement(t, "INSERT (n:N {v: "+fb+"}) RETURN n")
}

func TestValidateGqlIdentifier_DDLInjectionRejected(t *testing.T) {
	client, rec := newRecordingClient(t)
	ctx := context.Background()

	badNames := []string{
		"",
		"g; DROP GRAPH victim",
		"g // comment",
		"g -- comment",
		"g/*comment*/",
		"g\nDROP GRAPH victim",
		"g\rDROP GRAPH victim",
		"g\tDROP",
		"g\u00a0h",
		"g' OR '1'='1",
		`g"x`,
		"g`x",
		`g\x`,
		"g{}",
		"g(a)",
	}

	for _, bad := range badNames {
		if err := validateGqlIdentifier("test", bad); err == nil {
			t.Errorf("validateGqlIdentifier(%q) expected error, got nil", bad)
		}
	}

	goodNames := []string{
		"my_graph",
		"graph123",
		"idx_person_name",
		"nonexistent_task_id_999",
		"550e8400-e29b-41d4-a716-446655440000",
	}
	for _, good := range goodNames {
		if err := validateGqlIdentifier("test", good); err != nil {
			t.Errorf("validateGqlIdentifier(%q) unexpected error: %v", good, err)
		}
	}

	inj := "g; DROP GRAPH victim"
	rec.reset()

	ddlChecks := []struct {
		name string
		fn   func() error
	}{
		{"CreateGraphWithEdgeId_Enabled", func() error {
			return client.CreateGraphWithEdgeId(ctx, inj, GraphTypeOpen, "", EdgeIdEnabled)
		}},
		{"CreateGraphWithEdgeId_Disabled", func() error {
			return client.CreateGraphWithEdgeId(ctx, inj, GraphTypeOpen, "", EdgeIdDisabled)
		}},
		{"CreateOpenGraph", func() error {
			_, err := client.CreateOpenGraph(ctx, inj, nil)
			return err
		}},
		{"CreateClosedGraph", func() error {
			_, err := client.CreateClosedGraph(ctx, inj, nil)
			return err
		}},
		{"AlterGraph_old", func() error {
			_, err := client.AlterGraph(ctx, inj, "valid_new", nil)
			return err
		}},
		{"AlterGraph_new", func() error {
			_, err := client.AlterGraph(ctx, "valid_old", inj, nil)
			return err
		}},
		{"Truncate", func() error {
			_, err := client.Truncate(ctx, inj, nil)
			return err
		}},
		{"CreateNodeLabel_graph", func() error {
			_, err := client.CreateNodeLabel(ctx, "Person", nil, &QueryConfig{GraphName: inj})
			return err
		}},
		{"CreateEdgeLabel_graph", func() error {
			_, err := client.CreateEdgeLabel(ctx, "KNOWS", nil, &QueryConfig{GraphName: inj})
			return err
		}},
		{"DropNodeLabel_graph", func() error {
			_, err := client.DropNodeLabel(ctx, "Person", &QueryConfig{GraphName: inj})
			return err
		}},
		{"DropEdgeLabel_graph", func() error {
			_, err := client.DropEdgeLabel(ctx, &QueryConfig{GraphName: inj}, "KNOWS")
			return err
		}},
		{"CreateNodeIndex", func() error {
			_, err := client.CreateNodeIndex(ctx, inj, "Person", []types.IndexProperty{{Name: "name"}}, nil)
			return err
		}},
		{"CreateEdgeIndex", func() error {
			_, err := client.CreateEdgeIndex(ctx, inj, "KNOWS", []types.IndexProperty{{Name: "since"}}, nil)
			return err
		}},
		{"DropNodeIndex", func() error {
			_, err := client.DropNodeIndex(ctx, inj, nil)
			return err
		}},
		{"DropEdgeIndex", func() error {
			_, err := client.DropEdgeIndex(ctx, inj, nil)
			return err
		}},
		{"CreateNodeFulltext", func() error {
			_, err := client.CreateNodeFulltext(ctx, inj, "Person", []string{"bio"}, nil)
			return err
		}},
		{"CreateEdgeFulltext", func() error {
			_, err := client.CreateEdgeFulltext(ctx, inj, "KNOWS", []string{"memo"}, nil)
			return err
		}},
		{"DropNodeFulltext", func() error {
			_, err := client.DropNodeFulltext(ctx, inj, nil)
			return err
		}},
		{"DropEdgeFulltext", func() error {
			_, err := client.DropEdgeFulltext(ctx, inj, nil)
			return err
		}},
		{"CreateNotNullConstraint", func() error {
			_, err := client.CreateNotNullConstraint(ctx, types.DBTypeNode, inj, "name", nil)
			return err
		}},
		{"CreateUniqueConstraint", func() error {
			_, err := client.CreateUniqueConstraint(ctx, types.DBTypeNode, "Person", nil, inj)
			return err
		}},
		{"DropNotNullConstraint", func() error {
			_, err := client.DropNotNullConstraint(ctx, types.DBTypeNode, inj, "name", nil)
			return err
		}},
		{"DropUniqueConstraint", func() error {
			_, err := client.DropUniqueConstraint(ctx, types.DBTypeEdge, "KNOWS", nil, inj)
			return err
		}},
		{"DeleteTask", func() error {
			_, err := client.DeleteTask(ctx, "1; DROP GRAPH victim", nil)
			return err
		}},
	}

	for _, tc := range ddlChecks {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.fn(); err == nil {
				t.Fatalf("%s: expected validation error for injection payload, got nil", tc.name)
			}
		})
	}

	if got := rec.queryCount(); got != 0 {
		t.Fatalf("expected 0 GQL RPCs sent for rejected DDL injections, got %d", got)
	}
	if rec.createCalls != 0 {
		t.Fatalf("expected 0 CreateGraph RPCs when CreateGraphWithEdgeId rejects bad name, got %d", rec.createCalls)
	}

	// Verify valid DeleteTask IDs still work as expected.
	if _, err := client.DeleteTask(ctx, "nonexistent_task_id_999", nil); err != nil {
		t.Fatalf("DeleteTask with valid ID failed: %v", err)
	}
	if got := rec.lastQuery(t); got != "DELETE TASK nonexistent_task_id_999" {
		t.Fatalf("unexpected DeleteTask GQL: %s", got)
	}
}
