package services

import (
	"context"
	"io"
	"regexp"
	"strings"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"github.com/ultipa/ultipa-go-driver/v6/types"
)

// useGraphRE matches a SINGLE `USE GRAPH <ident>` statement (case-insensitive)
// with optional trailing whitespace and semicolons. Compound queries do not
// match — see comment in (*QueryService).Gql below.
var useGraphRE = regexp.MustCompile(`(?i)^\s*USE\s+GRAPH\s+(\S+?)\s*;*\s*$`)

// matchUseGraph is useGraphRE.FindStringSubmatch(query), run only on a query
// whose first word is USE: the regular expression ran on every query the
// server answered without a current graph (a graph named per call), about a
// tenth of the driver's own time on a short query (F42).
func matchUseGraph(query string) []string {
	if !hasPrefixFold(strings.TrimLeft(query, " \t\r\n\v\f"), "USE") {
		return nil
	}
	return useGraphRE.FindStringSubmatch(query)
}

// hasPrefixFold is strings.HasPrefix(strings.ToUpper(s), prefix) for an
// upper-case ASCII prefix, without copying s.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// QueryService handles query execution operations.
type QueryService struct {
	ctx *ServiceContext
}

// NewQueryService creates a new QueryService.
func NewQueryService(ctx *ServiceContext) *QueryService {
	return &QueryService{
		ctx: ctx,
	}
}

// QueryConfig represents query configuration (mirrors main package).
type QueryConfig struct {
	GraphName     string
	TransactionID uint64
	// Timeout is the query timeout in seconds. If set to 0, the driver will use
	// the context deadline (if set) or fall back to the client's default timeout.
	// The timeout priority is: QueryConfig.Timeout > context deadline > client default.
	Timeout int
	// ReadOnly indicates if the query is read-only.
	ReadOnly bool
	// Parameters are the query parameters.
	Parameters map[string]interface{}
	// MaxPathResults limits the number of paths returned from path queries.
	// 0 means unlimited.
	MaxPathResults int64
}

// Response represents query response (mirrors main package).
type Response struct {
	Columns      []string
	Rows         []*Row
	RowCount     int64
	HasMore      bool
	Warnings     []string
	RowsAffected int64
	// CurrentGraph is the session's current graph after this RPC
	// executed, as authoritatively reported by the server. Always
	// populated on success against new servers (covers single/compound
	// USE GRAPH at any position, last-write-wins). Empty when running
	// against a pre-fix server, which the driver detects to fall back
	// to its USE GRAPH text-parsing path.
	CurrentGraph string
	// Server-side timing (nanoseconds), read from the engine's
	// ResultSet. Network / client-side time is NOT included. Old
	// servers omit these proto3 fields → 0 means "not reported", not
	// "took zero time". Streaming queries populate only on the final
	// batch (HasMore=false) — matches CurrentGraph / RowsAffected.
	TimeCostNs    int64
	DiskCostNs    int64
	ComputeCostNs int64
	// DmlStats holds per-category data-modification counts for a DML query
	// (INSERT / SET / REMOVE / DELETE / MERGE). nil for a pure read or a
	// pre-DmlStats server — treat "absent" as "not a data-modifying query",
	// NOT as "changed nothing". RowsAffected stays the sum across categories.
	// Streaming queries populate only on the final batch (HasMore=false),
	// matching CurrentGraph / RowsAffected / the timing trio.
	DmlStats *DmlStats
}

// DmlStats reports per-category data-modification counts, mirroring the
// server's DmlStats proto message (and the engine ResultSet's DMLStats).
// Each field counts that op category; RowsAffected is their sum. A nil
// *DmlStats means "not a data-modifying query" (pure read or a pre-DmlStats
// server), NOT "changed nothing".
type DmlStats struct {
	InsertedNodes int64
	InsertedEdges int64
	DeletedNodes  int64
	DeletedEdges  int64
	SetNodes      int64
	SetEdges      int64
}

// Row represents a result row (mirrors main package).
type Row struct {
	Values []*TypedValue
}

// Parameter represents a query parameter (mirrors main package).
type Parameter struct {
	Name  string
	Value *TypedValue
}

// Gql executes a GQL query and returns the results.
//
// Falls back to GqlStream + client-side aggregation when the server
// rejects the result set as too large for non-streaming RPC, and the
// request is safe to send again (streamFallbackAllowed): read-only, or
// refused before it ran.
func (s *QueryService) Gql(ctx context.Context, query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (*Response, error) {
	return s.GqlVia(ctx, s.ctx.QueryClient, query, config, newParameter, getDefaultGraph, getTimeout)
}

// GqlVia executes a GQL query against an EXPLICIT QueryServiceClient — identical to Gql except the
// caller chooses the gRPC client. Used by HA follower-read routing to run a read on a follower's
// connection (design §12); the too-large-result streaming fallback still uses the service's default
// (leader-pinned) streaming path.
func (s *QueryService) GqlVia(ctx context.Context, qc pb.QueryServiceClient, query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (*Response, error) {
	return s.gqlVia(ctx, qc, 0, false, query, config, newParameter, getDefaultGraph, getTimeout)
}

// GqlViaSession executes a GQL query against an explicit QueryServiceClient using an explicit
// session ID (e.g., a follower's per-node session for HA follower reads). Unlike Gql/GqlVia, it
// does not mutate the leader session's cached default graph or metadata.
func (s *QueryService) GqlViaSession(ctx context.Context, qc pb.QueryServiceClient, sessionID uint64,
	query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (*Response, error) {
	return s.gqlVia(ctx, qc, sessionID, true, query, config, newParameter, getDefaultGraph, getTimeout)
}

func (s *QueryService) withQueryTimeout(ctx context.Context, config *QueryConfig, getTimeout func() int) (context.Context, context.CancelFunc) {
	if config != nil && config.Timeout > 0 {
		return WithDeadline(ctx, time.Duration(config.Timeout)*time.Second)
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	d := s.ctx.defaultTimeoutDuration()
	if d <= 0 && getTimeout != nil {
		if secs := getTimeout(); secs > 0 {
			d = time.Duration(secs) * time.Second
		}
	}
	return WithDeadline(ctx, d)
}

// syncCurrentGraph updates the cached session default graph from the server's
// authoritative current_graph or, when empty, from USE GRAPH / DROP GRAPH
// statements in query (handling both single and compound queries).
func (s *QueryService) syncCurrentGraph(query, serverCurrent string) {
	if s.ctx == nil || s.ctx.SetDefaultGraph == nil {
		return
	}
	if serverCurrent != "" {
		s.ctx.SetDefaultGraph(serverCurrent)
		return
	}
	if m := matchUseGraph(query); m != nil {
		s.ctx.SetDefaultGraph(strings.Trim(m[1], "`\"'"))
		return
	}
	// Handle single or compound DROP GRAPH <self> (e.g. `DROP GRAPH g1` or
	// `USE GRAPH g1; DROP GRAPH g1`), where the server clears session
	// DefaultGraph to "" and returns resp.CurrentGraph == "".
	current := ""
	if s.ctx.GetDefaultGraph != nil {
		current = s.ctx.GetDefaultGraph()
	}
	sim := current
	droppedActive := false
	for _, stmt := range splitGqlStatements(query) {
		trimmed := strings.TrimSpace(stmt)
		if trimmed == "" {
			continue
		}
		if m := matchUseGraph(trimmed); m != nil {
			sim = strings.Trim(m[1], "`\"'")
			continue
		}
		if hasPrefixFold(trimmed, "DROP GRAPH") {
			rest := strings.TrimSpace(trimmed[len("DROP GRAPH"):])
			if hasPrefixFold(rest, "IF EXISTS") {
				rest = strings.TrimSpace(rest[len("IF EXISTS"):])
			}
			dropped := strings.Trim(strings.TrimSpace(rest), "`\"'")
			if dropped != "" && (dropped == sim || (current != "" && dropped == current)) {
				sim = ""
				droppedActive = true
			}
		}
	}
	if droppedActive {
		s.ctx.SetDefaultGraph(sim)
	}
}

// splitGqlStatements splits a GQL query on top-level semicolons outside string
// literals and backtick-quoted identifiers.
func splitGqlStatements(query string) []string {
	var stmts []string
	var quote byte
	escaped := false
	start := 0
	for i := 0; i < len(query); i++ {
		c := query[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case ';':
			stmts = append(stmts, query[start:i])
			start = i + 1
		}
	}
	stmts = append(stmts, query[start:])
	return stmts
}

func (s *QueryService) gqlVia(ctx context.Context, qc pb.QueryServiceClient, sessionID uint64, overrideSession bool,
	query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (*Response, error) {

	var rpcCtx context.Context
	if overrideSession {
		rpcCtx = s.ctx.WithQuerySessionMetadataFor(ctx, sessionID)
	} else {
		rpcCtx = s.ctx.WithQuerySessionMetadata(ctx)
	}

	req, err := s.buildGqlRequest(rpcCtx, query, config, newParameter, getDefaultGraph, getTimeout)
	if err != nil {
		return nil, err
	}
	if overrideSession {
		req.SessionId = sessionID
	}

	rpcCtx, cancel := s.withQueryTimeout(rpcCtx, config, getTimeout)
	defer cancel()

	resp, err := qc.Gql(rpcCtx, req)
	if err != nil {
		// A result too large for Gql is fetched through GqlStream, but only
		// for a request that is safe to send again (streamFallbackAllowed).
		if streamFallbackAllowed(err, config) {
			return s.gqlStreamCollect(ctx, query, config, newParameter, getDefaultGraph, getTimeout)
		}
		return nil, err
	}

	s.ctx.UpdateActivity()

	if !overrideSession {
		s.syncCurrentGraph(query, resp.CurrentGraph)
	}

	return s.convertGqlResponse(resp)
}

// gqlStreamCollect runs GqlStream and aggregates chunks into a single Response.
// Used as fallback from Gql when the server rejects the result set as too large.
func (s *QueryService) gqlStreamCollect(ctx context.Context, query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (*Response, error) {

	collectCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	merged := &Response{}
	first := true
	err := s.GqlStream(collectCtx, query, config, func(chunk *Response) error {
		if first {
			merged.Columns = chunk.Columns
			first = false
		}
		merged.Rows = append(merged.Rows, chunk.Rows...)
		merged.Warnings = append(merged.Warnings, chunk.Warnings...)
		if chunk.RowsAffected != 0 {
			merged.RowsAffected = chunk.RowsAffected
		}
		// Server populates timing / current_graph only on the final
		// batch (has_more=false); take the latest non-zero value.
		if chunk.CurrentGraph != "" {
			merged.CurrentGraph = chunk.CurrentGraph
		}
		if chunk.TimeCostNs != 0 {
			merged.TimeCostNs = chunk.TimeCostNs
		}
		if chunk.DiskCostNs != 0 {
			merged.DiskCostNs = chunk.DiskCostNs
		}
		if chunk.ComputeCostNs != 0 {
			merged.ComputeCostNs = chunk.ComputeCostNs
		}
		// DmlStats arrives only on the final batch (has_more=false); take
		// the latest non-nil value (nil means the chunk carried no stats).
		if chunk.DmlStats != nil {
			merged.DmlStats = chunk.DmlStats
		}
		return nil
	}, newParameter, getDefaultGraph, getTimeout)
	if err != nil {
		return nil, err
	}
	merged.RowCount = int64(len(merged.Rows))
	return merged, nil
}

// GqlStream executes a GQL query and streams the results.
func (s *QueryService) GqlStream(ctx context.Context, query string, config *QueryConfig, callback func(*Response) error,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) error {

	baseCtx := s.ctx.WithQuerySessionMetadata(ctx)
	req, err := s.buildGqlRequest(baseCtx, query, config, newParameter, getDefaultGraph, getTimeout)
	if err != nil {
		return err
	}

	timeoutCtx, cancelTimeout := s.withQueryTimeout(baseCtx, config, getTimeout)
	defer cancelTimeout()
	streamCtx, cancel := context.WithCancel(timeoutCtx)
	defer cancel()

	stream, err := s.ctx.QueryClient.GqlStream(streamCtx, req)
	if err != nil {
		return err
	}

	for {
		resp, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		if !resp.HasMore {
			s.syncCurrentGraph(query, resp.CurrentGraph)
		}

		response, err := s.convertGqlResponse(resp)
		if err != nil {
			return err
		}

		if err := callback(response); err != nil {
			return err
		}
	}

	s.ctx.UpdateActivity()
	return nil
}

// Explain returns the execution plan for a query.
func (s *QueryService) Explain(ctx context.Context, query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (string, error) {
	res, err := s.ExplainWithResult(ctx, query, config, newParameter, getDefaultGraph, getTimeout)
	if err != nil {
		return "", err
	}
	return res.Plan, nil
}

// ExplainWithResult returns the execution plan, timing, and warnings for a query.
func (s *QueryService) ExplainWithResult(ctx context.Context, query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (*types.ExplainResult, error) {

	rpcCtx := s.ctx.WithSessionMetadata(ctx)

	req, err := s.buildGqlRequest(rpcCtx, query, config, newParameter, getDefaultGraph, getTimeout)
	if err != nil {
		return nil, err
	}

	rpcCtx, cancel := s.withQueryTimeout(rpcCtx, config, getTimeout)
	defer cancel()

	resp, err := s.ctx.QueryClient.Explain(rpcCtx, req)
	if err != nil {
		return nil, err
	}

	return &types.ExplainResult{
		Plan:          resp.Plan,
		Warnings:      append([]string(nil), resp.GetWarnings()...),
		TimeCostNs:    resp.GetTimeCostNs(),
		DiskCostNs:    resp.GetDiskCostNs(),
		ComputeCostNs: resp.GetComputeCostNs(),
	}, nil
}

// Profile executes a query with profiling and returns statistics.
func (s *QueryService) Profile(ctx context.Context, query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (string, error) {
	res, err := s.ProfileWithResult(ctx, query, config, newParameter, getDefaultGraph, getTimeout)
	if err != nil {
		return "", err
	}
	return res.Profile, nil
}

// ProfileWithResult executes a query with profiling and returns statistics, timing, and warnings.
func (s *QueryService) ProfileWithResult(ctx context.Context, query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (*types.ProfileResult, error) {

	rpcCtx := s.ctx.WithSessionMetadata(ctx)

	req, err := s.buildGqlRequest(rpcCtx, query, config, newParameter, getDefaultGraph, getTimeout)
	if err != nil {
		return nil, err
	}

	rpcCtx, cancel := s.withQueryTimeout(rpcCtx, config, getTimeout)
	defer cancel()

	resp, err := s.ctx.QueryClient.Profile(rpcCtx, req)
	if err != nil {
		return nil, err
	}

	return &types.ProfileResult{
		Profile:       resp.Profile,
		Warnings:      append([]string(nil), resp.GetWarnings()...),
		TimeCostNs:    resp.GetTimeCostNs(),
		DiskCostNs:    resp.GetDiskCostNs(),
		ComputeCostNs: resp.GetComputeCostNs(),
	}, nil
}

// buildGqlRequest builds a GQL request from query and config.
func (s *QueryService) buildGqlRequest(ctx context.Context, query string, config *QueryConfig,
	newParameter func(name string, value interface{}) (*Parameter, error),
	getDefaultGraph func() string, getTimeout func() int) (*pb.GqlRequest, error) {

	req := &pb.GqlRequest{
		Gql:       query,
		SessionId: s.ctx.GetSessionID(),
	}

	if config != nil {
		req.GraphName = config.GraphName
		req.TransactionId = config.TransactionID
		req.Timeout = int32(config.Timeout)
		req.ReadOnly = config.ReadOnly
		req.MaxPathResults = config.MaxPathResults

		if len(config.Parameters) > 0 {
			for name, value := range config.Parameters {
				param, err := newParameter(name, value)
				if err != nil {
					return nil, err
				}
				req.Parameters = append(req.Parameters, &pb.Parameter{
					Name: param.Name,
					Value: &pb.TypedValue{
						Type:   pb.PropertyType(param.Value.Type),
						Data:   param.Value.Data,
						IsNull: param.Value.IsNull,
					},
				})
			}
		}
	}

	// Use default graph if not specified
	if req.GraphName == "" {
		req.GraphName = getDefaultGraph()
	}

	// Use context deadline for timeout if not explicitly set. The field is
	// whole seconds: the time left is rounded UP, so the field is never
	// smaller than the context's deadline, which travels exactly in the gRPC
	// deadline header. Rounded down (11.003 s -> 11 s), the field became the
	// server's own limit, used exactly with no margin, and a write's
	// "partly stored" answer could arrive after the caller gave up; rounded
	// up, the caller's deadline binds on the server and a write gets the
	// margin before it.
	if req.Timeout == 0 {
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			if remaining > 0 {
				req.Timeout = int32((remaining + time.Second - 1) / time.Second)
			}
		}
	}

	// Fall back to client default timeout if still not set
	if req.Timeout == 0 {
		req.Timeout = int32(getTimeout())
	}

	return req, nil
}

// convertGqlResponse converts a proto response to a Response.
func (s *QueryService) convertGqlResponse(resp *pb.GqlResponse) (*Response, error) {
	wideCounts := resp.GetWideCounts()
	rows := make([]*Row, len(resp.Rows))
	for i, pbRow := range resp.Rows {
		values := make([]*TypedValue, len(pbRow.Values))
		for j, pbVal := range pbRow.Values {
			values[j] = &TypedValue{
				Type:       PropertyType(pbVal.Type),
				Data:       pbVal.Data,
				IsNull:     pbVal.IsNull,
				WideCounts: wideCounts,
			}
		}
		rows[i] = &Row{Values: values}
	}

	return &Response{
		Columns:       resp.Columns,
		Rows:          rows,
		RowCount:      resp.RowCount,
		HasMore:       resp.HasMore,
		Warnings:      resp.Warnings,
		RowsAffected:  resp.RowsAffected,
		CurrentGraph:  resp.CurrentGraph,
		TimeCostNs:    resp.TimeCostNs,
		DiskCostNs:    resp.DiskCostNs,
		ComputeCostNs: resp.ComputeCostNs,
		DmlStats:      convertDmlStats(resp.GetDmlStats()),
	}, nil
}

// convertDmlStats maps the proto DmlStats sub-message onto the package-level
// DmlStats. Returns nil when the sub-message is absent (pure read / old
// server) or all-zero, mirroring the server which omits the message for a
// non-data-modifying query — so callers can treat "absent" as "not a DML
// query", not "changed nothing".
func convertDmlStats(raw *pb.DmlStats) *DmlStats {
	if raw == nil {
		return nil
	}
	stats := &DmlStats{
		InsertedNodes: raw.GetInsertedNodes(),
		InsertedEdges: raw.GetInsertedEdges(),
		DeletedNodes:  raw.GetDeletedNodes(),
		DeletedEdges:  raw.GetDeletedEdges(),
		SetNodes:      raw.GetSetNodes(),
		SetEdges:      raw.GetSetEdges(),
	}
	total := stats.InsertedNodes + stats.InsertedEdges +
		stats.DeletedNodes + stats.DeletedEdges +
		stats.SetNodes + stats.SetEdges
	if total == 0 {
		return nil
	}
	return stats
}
