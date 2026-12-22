package types

// GraphHealth describes a graph that is not fully healthy (degraded or unavailable).
type GraphHealth struct {
	Graph  string
	Reason string
}

// HealthCheckResult contains the detailed result of a health check.
type HealthCheckResult struct {
	Status            HealthStatus
	DegradedGraphs    []GraphHealth
	UnavailableGraphs []GraphHealth
	Message           string
}

// ExplainResult is the server's answer to an Explain query, including warnings.
type ExplainResult struct {
	Plan          string
	Warnings      []string
	TimeCostNs    int64
	DiskCostNs    int64
	ComputeCostNs int64
}

// ProfileResult is the server's answer to a Profile query, including warnings.
type ProfileResult struct {
	Profile       string
	Warnings      []string
	TimeCostNs    int64
	DiskCostNs    int64
	ComputeCostNs int64
}

// UseGraphResult is the server's answer to a UseGraph RPC, including warnings.
type UseGraphResult struct {
	Success       bool
	Message       string
	Warnings      []string
	TimeCostNs    int64
	DiskCostNs    int64
	ComputeCostNs int64
}

// GraphInfo contains information about a graph.
type GraphInfo struct {
	Name        string
	GraphType   GraphType
	NodeCount   int64
	EdgeCount   int64
	Description string
	// BoundedGraphType is the server's bounded_graph_type column from
	// SHOW GRAPHS (new in 6.2.59), passed through as the raw string. It is
	// an empty string for normal graphs on 6.2.59, and is also empty when
	// the server does not report the column (older versions; Go has no null
	// string).
	BoundedGraphType string
	Warnings         []string
}

// TransactionInfo contains information about a transaction.
type TransactionInfo struct {
	TransactionID uint64
	SessionID     uint64
	GraphName     string
	ReadOnly      bool
	CreatedAt     int64
	DurationMs    int64
	InternalTxID  string
}

// TransactionRow is one row from the GQL admin DDL `SHOW TRANSACTIONS`
// (added by transaction-branch). SessionID is empty when the server has
// not auto-derived one from peer info and the driver has not surfaced an
// explicit `x-ultipa-session-id` metadata header — see
// TRANSACTIONS_DRIVER_GUIDE.md §3.1.
type TransactionRow struct {
	TransactionID string // 'tx_<uuid>' form
	Status        string // 'active' / etc
	ReadOnly      bool
	StartTime     string // ISO 8601
	SessionID     string
}

// ASTCacheStats contains AST cache statistics.
type ASTCacheStats struct {
	Hits      uint64
	Misses    uint64
	Evictions uint64
	Entries   int32
	HitRate   float64
}

// PlanCacheStats contains plan cache statistics.
type PlanCacheStats struct {
	Size     int32
	Capacity int32
	Hits     uint64
	Misses   uint64
	HitRate  float64
}

// CacheStats contains combined cache statistics.
type CacheStats struct {
	ASTStats  *ASTCacheStats
	PlanStats *PlanCacheStats
}

// Statistics contains database statistics.
type Statistics struct {
	NodeCount       uint64
	EdgeCount       uint64
	LabelCounts     map[string]uint64
	EdgeLabelCounts map[string]uint64
	Warnings        []string
}
