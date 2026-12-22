package gqldb

import (
	"crypto/tls"
	"fmt"
	"math"
	"runtime"
	"time"
)

// Config holds the configuration for connecting to GQLDB.
type Config struct {
	// Hosts is a list of server addresses in the format "host:port".
	Hosts []string

	// Username for authentication.
	Username string

	// Password for authentication.
	Password string

	// DefaultGraph is the default graph to use for queries.
	DefaultGraph string

	// Timeout is the default timeout for queries, used when no timeout is specified
	// in QueryConfig.Timeout and no context deadline is set.
	// When a context with a deadline (e.g., context.WithTimeout) is used, the context
	// deadline takes precedence over this default timeout.
	// Default is 30 seconds.
	Timeout time.Duration

	// MaxRecvSize is the maximum message size in bytes that the client can receive.
	// Default is 64MB.
	MaxRecvSize int

	// InitialStreamWindowSize is the HTTP/2 receive window, in bytes, the client
	// announces for each call: how much of a result the server may send before
	// the client acknowledges it. A fixed window turns off gRPC's window
	// probing, which sent two PING frames and a WINDOW_UPDATE each way on
	// every short call. 0 means the default, 1 MiB. A negative value hands the
	// sizing to gRPC (probing on; set InitialConnectionWindowSize negative too). A
	// positive value must be at least 64 KiB. A stream's throughput is at most
	// the window per round trip: 1 MiB over a 10 ms round trip is about
	// 100 MB/s; raise it for large results over a long link.
	InitialStreamWindowSize int

	// InitialConnectionWindowSize is the receive window, in bytes, for the whole
	// connection, shared by its calls. 0 means the default, 16 MiB; negative
	// hands the sizing to gRPC, with InitialStreamWindowSize; a positive value must
	// be at least 64 KiB.
	InitialConnectionWindowSize int

	// TLSConfig holds optional TLS configuration for secure connections.
	TLSConfig *tls.Config

	// PoolSize is how many connections the client opens to each host. Calls
	// go over the connection with the fewest calls running, so concurrent
	// callers do not all queue behind one connection's reader and writer.
	// 0 or less means the default: the number of CPUs, at most 8. One
	// connection carries any number of concurrent calls; more connections
	// help when many goroutines share one client. At most MaxPoolSize (64):
	// a larger value opens 64. Before this release the setting was not used
	// and every client opened one connection per host, so a large value set
	// then now opens that many connections, up to the cap.
	PoolSize int

	// HealthCheckInterval is the interval between health checks.
	// Default is 30 seconds.
	HealthCheckInterval time.Duration

	// RetryCount is how many times Gql and GqlStream send a read again when
	// it fails because a fulltext index is still loading (engine code 5020).
	// Only a read-only request (QueryConfig.ReadOnly) outside a transaction is
	// retried, so a retry never repeats a write; no other code is retried, a
	// write conflict (3011) included. 0 turns the retry off. Default is 3.
	RetryCount int

	// RetryDelay is the wait before the first such retry. It doubles for each
	// further retry, up to 2 seconds, and never goes past the context's
	// deadline. Default is 100ms (100, 200, 400 ms for the default 3 retries).
	RetryDelay time.Duration

	// SessionID is an optional stable per-client logical session id used
	// by the transaction-branch model (sent as `x-ultipa-session-id`
	// metadata when §2.1 opt-in is enabled in TRANSACTIONS_DRIVER_GUIDE.md).
	// Empty string (default) means the driver auto-generates one at
	// NewClient time. Override only when you need a stable id across
	// reconnects or for cross-channel session continuity.
	//
	// An id set here is never changed by the driver. When the sign-in expires
	// while a transaction is open, the driver signs in again and reports
	// TransactionSignInExpiredError for that transaction, but sends nothing
	// under this id to end it: other clients may share the id and have a live
	// transaction under it. A server without the session-binding fix keeps
	// the dead transaction open under the id until it times out; until then a
	// plain statement sent with the id can join it, and a new
	// BeginTransaction is refused ([3010]). Leave this empty unless you need
	// it: a generated id is replaced after such a re-login instead.
	SessionID string

	// DisableUseGraph rejects caller-supplied GQL whose leading
	// keyword is USE (with or without GRAPH), which switches the session
	// graph. For multi-tenant callers that pin each
	// request with QueryConfig.GraphName and embed end-user text in the
	// query.
	//
	// Defense-in-depth only - it inspects query text and cannot constrain
	// what the connected account may touch, and SHOW GRAPHS still
	// enumerates every graph. Use per-tenant users + RBAC for an actual
	// tenant boundary. Applies to Gql/GqlStream/Explain/Profile; GQL the
	// driver builds itself (convenience DDL, loaders) is unaffected.
	// Off by default.
	//
	// Graph-lifecycle DDL is NOT blocked: `DROP GRAPH <own>` followed by
	// `CREATE GRAPH <own> AS COPY OF <victim>` reaches another tenant with
	// no USE at all. Pair this with read_only, under which the server
	// rejects those writes ([4016]).
	//
	// INTERIM MEASURE. It filters query text, so it covers the forms known
	// when it shipped and silently stops covering any graph-selection
	// syntax the server adds later. It exists to bridge the gap until the
	// server can enforce this. Once server-side enforcement is available,
	// this flag is deprecated and removed at the next major version.
	DisableUseGraph bool

	// BulkImportWaitTimeout bounds how long EndBulkImport and AbortBulkImport
	// wait, all requests together, for the server to finish the End or the
	// discard (see BulkImportWaitOptions). 0, the default, means no limit:
	// they wait until the session reaches a final state (at LSQB SF10 an End
	// took 64 s and an Abort 19 minutes). The context's deadline, when set,
	// ends the wait. Past a limit they return a *BulkImportInProgressError:
	// the work still runs and has not failed.
	BulkImportWaitTimeout time.Duration
}

// DefaultConfig returns a Config with default values.
func DefaultConfig() *Config {
	return &Config{
		Hosts:               []string{"localhost:9000"},
		Timeout:             30 * time.Second,
		MaxRecvSize:         64 * 1024 * 1024, // 64MB
		PoolSize:            DefaultPoolSize(),
		HealthCheckInterval: 30 * time.Second,
		RetryCount:          3,
		RetryDelay:          100 * time.Millisecond,
	}
}

// ConfigBuilder provides a fluent interface for building Config.
type ConfigBuilder struct {
	config *Config
}

// NewConfigBuilder creates a new ConfigBuilder with default values.
func NewConfigBuilder() *ConfigBuilder {
	return &ConfigBuilder{
		config: DefaultConfig(),
	}
}

// Hosts sets the server hosts.
func (b *ConfigBuilder) Hosts(hosts ...string) *ConfigBuilder {
	b.config.Hosts = hosts
	return b
}

// Username sets the username for authentication.
func (b *ConfigBuilder) Username(username string) *ConfigBuilder {
	b.config.Username = username
	return b
}

// Password sets the password for authentication.
func (b *ConfigBuilder) Password(password string) *ConfigBuilder {
	b.config.Password = password
	return b
}

// DefaultGraph sets the default graph.
func (b *ConfigBuilder) DefaultGraph(graph string) *ConfigBuilder {
	b.config.DefaultGraph = graph
	return b
}

// Timeout sets the query timeout.
func (b *ConfigBuilder) Timeout(timeout time.Duration) *ConfigBuilder {
	b.config.Timeout = timeout
	return b
}

// TimeoutSeconds sets the query timeout in seconds (convenience method).
func (b *ConfigBuilder) TimeoutSeconds(seconds int) *ConfigBuilder {
	b.config.Timeout = time.Duration(seconds) * time.Second
	return b
}

// MaxRecvSize sets the maximum receive message size.
func (b *ConfigBuilder) MaxRecvSize(bytes int) *ConfigBuilder {
	b.config.MaxRecvSize = bytes
	return b
}

// FlowControlWindows sets the HTTP/2 receive windows per call and per
// connection, in bytes (see Config.InitialStreamWindowSize): 0 keeps a default,
// negative hands the sizing to gRPC.
func (b *ConfigBuilder) FlowControlWindows(stream, conn int) *ConfigBuilder {
	b.config.InitialStreamWindowSize = stream
	b.config.InitialConnectionWindowSize = conn
	return b
}

// TLS sets the TLS configuration.
func (b *ConfigBuilder) TLS(config *tls.Config) *ConfigBuilder {
	b.config.TLSConfig = config
	return b
}

// PoolSize sets the connection pool size per host.
func (b *ConfigBuilder) PoolSize(size int) *ConfigBuilder {
	b.config.PoolSize = size
	return b
}

// HealthCheckInterval sets the health check interval.
func (b *ConfigBuilder) HealthCheckInterval(interval time.Duration) *ConfigBuilder {
	b.config.HealthCheckInterval = interval
	return b
}

// RetryCount sets how many times a read-only request is sent again while a
// fulltext index is loading (engine code 5020). 0 turns it off.
func (b *ConfigBuilder) RetryCount(count int) *ConfigBuilder {
	b.config.RetryCount = count
	return b
}

// BulkImportWaitTimeout sets how long EndBulkImport and AbortBulkImport wait
// for the server to finish, all requests together (default 0: no limit).
func (b *ConfigBuilder) BulkImportWaitTimeout(d time.Duration) *ConfigBuilder {
	b.config.BulkImportWaitTimeout = d
	return b
}

// RetryDelay sets the wait before the first retry of a read-only request; it
// doubles for each further retry, up to 2 seconds.
func (b *ConfigBuilder) RetryDelay(delay time.Duration) *ConfigBuilder {
	b.config.RetryDelay = delay
	return b
}

// Build returns the configured Config.
func (b *ConfigBuilder) Build() *Config {
	return b.config
}

// Validate checks if the configuration is valid.
func (c *Config) Validate() error {
	if len(c.Hosts) == 0 {
		return ErrNoHosts
	}
	if c.Timeout < 0 || c.BulkImportWaitTimeout < 0 {
		return ErrInvalidTimeout
	}
	if c.MaxRecvSize <= 0 {
		c.MaxRecvSize = 64 * 1024 * 1024 // Default to 64MB
	}
	if c.PoolSize <= 0 {
		c.PoolSize = DefaultPoolSize()
	}
	if c.PoolSize > MaxPoolSize {
		c.PoolSize = MaxPoolSize
	}
	if _, _, err := c.flowControlWindows(); err != nil {
		return err
	}
	return nil
}

const (
	// DefaultInitialWindowSize is the per-call HTTP/2 receive window.
	DefaultInitialWindowSize = 1 << 20 // 1 MiB
	// DefaultInitialConnWindowSize is the per-connection HTTP/2 receive window.
	DefaultInitialConnWindowSize = 16 << 20 // 16 MiB
	minFlowControlWindow         = 64 << 10
)

// flowControlWindows resolves InitialStreamWindowSize and InitialConnectionWindowSize:
// the windows to set, or dynamic=true to leave the sizing to gRPC.
func (c *Config) flowControlWindows() (stream, conn int32, err error) {
	resolve := func(name string, v, def int) (int32, error) {
		switch {
		case v < 0:
			return -1, nil
		case v == 0:
			return int32(def), nil
		case v < minFlowControlWindow:
			return 0, fmt.Errorf("gqldb: %s %d is below HTTP/2's minimum window of 65536 bytes (0 = default, negative = dynamic)", name, v)
		case v > math.MaxInt32:
			return 0, fmt.Errorf("gqldb: %s %d is above the largest HTTP/2 window, %d bytes", name, v, math.MaxInt32)
		}
		return int32(v), nil
	}
	if stream, err = resolve("InitialStreamWindowSize", c.InitialStreamWindowSize, DefaultInitialWindowSize); err != nil {
		return 0, 0, err
	}
	if conn, err = resolve("InitialConnectionWindowSize", c.InitialConnectionWindowSize, DefaultInitialConnWindowSize); err != nil {
		return 0, 0, err
	}
	if (stream < 0) != (conn < 0) {
		return 0, 0, fmt.Errorf("gqldb: InitialStreamWindowSize and InitialConnectionWindowSize must both be fixed or both negative (dynamic): gRPC turns its window probing on or off for both together")
	}
	return stream, conn, nil
}

// MaxPoolSize is the most connections a client opens to one host.
const MaxPoolSize = 64

// DefaultPoolSize is the default number of connections per host: the number
// of CPUs the process may use, at most 8.
func DefaultPoolSize() int {
	return min(runtime.GOMAXPROCS(0), 8)
}

// TimeoutSeconds returns the timeout in seconds as int (for gRPC compatibility).
// Any positive sub-second timeout is rounded up to at least 1 second instead of
// truncating to 0 ("no timeout").
func (c *Config) TimeoutSeconds() int {
	if c.Timeout <= 0 {
		return 0
	}
	secs := (c.Timeout + time.Second - 1) / time.Second
	if secs < 1 {
		return 1
	}
	return int(secs)
}
