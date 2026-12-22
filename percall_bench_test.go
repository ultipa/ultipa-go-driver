package gqldb

import (
	"context"
	"testing"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// The driver's own work on one short call (F42): what Client.Gql costs in time
// and allocations outside the network and the server. The call goes to a
// connection that answers at once with a one-row count, so the figures are the
// driver's alone. The query and its configuration are the benchmark client's:
// a 1-hop count with the start node's _id as a string parameter, the graph
// named on each call, a context with a deadline, and the value read off the row.

const perCallQuery = "MATCH KHOP (s {_id: $id})-[:follows]-{1}(n) RETURN count(n) AS n"

// instantConn answers every unary call with a one-row count and records the
// outgoing metadata of the last call.
type instantConn struct {
	record bool
	md     metadata.MD
}

func (c *instantConn) Invoke(ctx context.Context, method string, args, reply interface{}, opts ...grpc.CallOption) error {
	if c.record {
		c.md, _ = metadata.FromOutgoingContext(ctx)
	}
	if r, ok := reply.(*pb.GqlResponse); ok {
		r.Columns = []string{"n"}
		r.Rows = []*pb.Row{{Values: []*pb.TypedValue{{Type: pb.PropertyType_PROPERTY_TYPE_INT64, Data: []byte{42, 0, 0, 0, 0, 0, 0, 0}}}}}
		r.RowCount = 1
	}
	return nil
}

func (c *instantConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	panic("not used")
}

// newInstantClient returns a client whose calls go to an instantConn, signed in
// as session 7.
func newInstantClient(tb testing.TB) (*Client, *instantConn) {
	tb.Helper()
	conn := &instantConn{}
	c := &Client{
		config:          DefaultConfig(),
		sessions:        NewSessionManager(),
		txManager:       NewTransactionManager(),
		clientSessionID: "0123456789abcdef0123456789abcdef",
	}
	c.config.RetryCount = 0
	c.sessions.Login(context.Background(), 7, "6.2-test", nil, "", nil)
	c.initClients(conn)
	return c, conn
}

func perCallGql(b *testing.B, c *Client, cfg *QueryConfig) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	resp, err := c.Gql(ctx, perCallQuery, cfg)
	cancel()
	if err != nil {
		b.Fatal(err)
	}
	if _, err := resp.Rows[0].Get(0); err != nil {
		b.Fatal(err)
	}
}

// BenchmarkPerCall_Gql is the whole of Client.Gql on the instant connection.
func BenchmarkPerCall_Gql(b *testing.B) {
	c, _ := newInstantClient(b)
	cfg := &QueryConfig{GraphName: "lj", Parameters: map[string]any{"id": "1254707"}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		perCallGql(b, c, cfg)
	}
}

// BenchmarkPerCall_Parts measures each step of the call path on its own.
func BenchmarkPerCall_Parts(b *testing.B) {
	c, _ := newInstantClient(b)
	cfg := &QueryConfig{GraphName: "lj", Parameters: map[string]any{"id": "1254707"}}
	ctx := context.Background()
	nop := func() error { return nil }

	b.Run("transactionSignInLost", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = c.transactionSignInLost(transactionIDOf(cfg))
		}
	})
	b.Run("retryReadWhileIndexLoads", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = c.retryReadWhileIndexLoads(ctx, cfg, nil, nop)
		}
	})
	b.Run("withAutoReconnect", func(b *testing.B) {
		rule := resendRule{readOnly: isReadOnlyRequest(cfg)}
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = c.withAutoReconnect(ctx, rule, nop)
		}
	})
	b.Run("convertToServiceQueryConfig", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = c.convertToServiceQueryConfig(cfg)
		}
	})
	b.Run("newParameter", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _ = c.newParameterAdapter("id", "1254707")
		}
	})
	b.Run("withClientHeader", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = withClientHeader(ctx)
		}
	})
}

// TestPerCall_MetadataAndGraph pins what a call sends and keeps: the session
// headers on every call, and the graph a USE GRAPH statement chose when the
// server does not report it.
func TestPerCall_MetadataAndGraph(t *testing.T) {
	c, conn := newInstantClient(t)
	conn.record = true
	cfg := &QueryConfig{GraphName: "lj", Parameters: map[string]any{"id": "1"}}
	if _, err := c.Gql(context.Background(), perCallQuery, cfg); err != nil {
		t.Fatal(err)
	}
	if got := conn.md.Get("session-id"); len(got) != 1 || got[0] != "7" {
		t.Errorf("session-id = %v, want [7]", got)
	}
	if got := conn.md.Get("x-ultipa-session-id"); len(got) != 1 || got[0] != c.clientSessionID {
		t.Errorf("x-ultipa-session-id = %v, want [%s]", got, c.clientSessionID)
	}
	if g := c.sessions.GetDefaultGraph(); g != "" {
		t.Errorf("default graph after a query = %q, want none", g)
	}
	for _, q := range []string{"USE GRAPH g1", "  use graph `g2` ;", "Use Graph g3"} {
		if _, err := c.Gql(context.Background(), q, nil); err != nil {
			t.Fatal(err)
		}
	}
	if g := c.sessions.GetDefaultGraph(); g != "g3" {
		t.Errorf("default graph after USE GRAPH g3 = %q, want g3", g)
	}
	// Not a USE GRAPH statement: the graph stays.
	for _, q := range []string{"MATCH (n:USE) RETURN n", "USE GRAPH g4; MATCH (n) RETURN n", "RETURN 'USE GRAPH g5'"} {
		if _, err := c.Gql(context.Background(), q, nil); err != nil {
			t.Fatal(err)
		}
	}
	if g := c.sessions.GetDefaultGraph(); g != "g3" {
		t.Errorf("default graph = %q, want g3", g)
	}
}
