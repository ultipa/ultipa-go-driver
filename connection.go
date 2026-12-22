package gqldb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
)

// Connection represents a single gRPC connection to a GQLDB server.
type Connection struct {
	host     string
	conn     *grpc.ClientConn
	healthy  bool
	lastPing time.Time
	// consecutiveUnhealthy counts how many consecutive health-check
	// ticks observed a non-READY state.  Reconnect is only triggered
	// after this reaches unhealthyReconnectThreshold, so a single
	// transient flicker during a busy in-flight RPC doesn't tear the
	// channel down and cancel every pending request.
	consecutiveUnhealthy int
	mu                   sync.RWMutex

	// created is when the pool built this connection: a failed call rebuilds
	// it only once it is older than minRebuildInterval.
	created time.Time
	// inflight counts the calls running on conn (hostConn), unary those of
	// them that are not streams, and waiting the sends and receives of
	// streams in progress. Once the pool has replaced the connection
	// (retired), the last call to end closes it. lastActive is when a call on
	// it last started, ended, sent or received (monoNow).
	inflight   atomic.Int64
	unary      atomic.Int64
	waiting    atomic.Int64
	lastActive atomic.Int64
	retired    atomic.Bool
	// failed is set when a call on the connection failed because the server
	// could not be reached (isUnreachable): reconnectAfterFailure replaces
	// that connection, not every lane.
	failed    atomic.Bool
	closeOnce sync.Once
	onClosed   func(*Connection)
	// idleCap is retiredCloseAfter as it was when the pool replaced the
	// connection.
	idleCap time.Duration
}

// acquire counts a call starting on the connection.
func (c *Connection) acquire() {
	c.inflight.Add(1)
	c.touch()
}

// release counts a call ending on it; the last call on a replaced connection
// closes it.
func (c *Connection) release() {
	c.touch()
	if c.inflight.Add(-1) == 0 && c.retired.Load() {
		c.close()
	}
}

// touch records activity on the connection.
func (c *Connection) touch() { c.lastActive.Store(monoNow()) }

// monoBase anchors monoNow: durations from it use the monotonic clock, so a
// jump of the system clock neither closes a moving stream early nor delays it.
var monoBase = time.Now()

func monoNow() int64 { return int64(time.Since(monoBase)) }

// closeWhenIdle closes a replaced connection once nothing on it moves: no
// call is running on it, or only streams whose callers stopped using them
// (none waiting in a send or receive, none of which sent or received for
// retiredCloseAfter) and never cancelled them. A unary call always ends (its
// reply, its deadline, or the connection's keepalive); a stream that is still
// moving, a long export, or whose caller waits for a slow first reply keeps
// it open.
func (c *Connection) closeWhenIdle() {
	if c.inflight.Load() == 0 {
		c.close()
		return
	}
	// The counts before the time: a send or receive ending in between records
	// its time before it lowers waiting (countedStream.done), so it is seen
	// either still waiting or as recent activity.
	busy := c.unary.Load() > 0 || c.waiting.Load() > 0
	idle := time.Duration(monoNow() - c.lastActive.Load())
	if !busy && idle >= c.idleCap {
		c.close()
		return
	}
	wait := c.idleCap - idle
	if wait <= 0 || busy {
		wait = c.idleCap
	}
	time.AfterFunc(wait, c.closeWhenIdle)
}

// close closes the connection once, whoever gets there first: its last call,
// the cap after it was replaced, or the pool's Close.
func (c *Connection) close() {
	c.closeOnce.Do(func() {
		c.conn.Close()
		if c.onClosed != nil {
			c.onClosed(c)
		}
	})
}

// retiredCloseAfter is how long the streams on a replaced connection may stand
// still before it is closed under them (closeWhenIdle): a stream its caller
// stopped reading and never cancelled would keep it open for good. A var so
// tests can shorten it.
var retiredCloseAfter = 2 * time.Minute

// minRebuildInterval is how soon after a connection was built a failed call
// may rebuild it again. While the server is down every call fails; rebuilding
// for each of them made one connection per failed call (527 for AICHAX after
// two restarts), and gRPC reconnects a connection by itself anyway.
var minRebuildInterval = 5 * time.Second

// unhealthyReconnectThreshold is the number of consecutive unhealthy
// health-check ticks required before the pool replaces the channel.
// Three ticks gives a busy channel time to recover on its own before
// we interrupt it.
const unhealthyReconnectThreshold = 3

// ConnectionPool manages a pool of connections to GQLDB servers.
type ConnectionPool struct {
	config *Config
	// connections holds, per host, Config.PoolSize connections (lanes). A
	// call goes over the lane with the fewest calls running, starting from
	// the next one in turn (pick). One connection per host put every call of
	// every worker through one reader and one writer goroutine on each side
	// (F42); the pool size was not used.
	connections map[string][]*Connection
	// next is the lane the next pick starts from.
	next atomic.Uint64
	// retired holds the connections the pool replaced that are still open for
	// calls running on them; Close closes them too.
	retired map[*Connection]struct{}
	// generation counts the pool's replacements: a failed call rebuilds only
	// if no replacement happened since it started (reconnectAfterFailure).
	generation atomic.Uint64
	mu         sync.RWMutex
	closed     bool
	stopCh     chan struct{}
	wg         sync.WaitGroup
}

// NewConnectionPool creates a new connection pool.
func NewConnectionPool(config *Config) (*ConnectionPool, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}

	pool := &ConnectionPool{
		config:      config,
		connections: make(map[string][]*Connection),
		retired:     make(map[*Connection]struct{}),
		stopCh:      make(chan struct{}),
	}

	// Initialize connections to all hosts
	lanes := min(max(config.PoolSize, 1), MaxPoolSize)
	for _, host := range config.Hosts {
		var conns []*Connection
		for i := 0; i < lanes; i++ {
			conn, err := pool.createConnection(host)
			if err != nil {
				break
			}
			conns = append(conns, conn)
		}
		if len(conns) == 0 {
			// Log error but continue with other hosts
			continue
		}
		pool.connections[host] = conns
	}

	if len(pool.connections) == 0 {
		return nil, ErrAllHostsFailed
	}

	// Start health check goroutine
	if config.HealthCheckInterval > 0 {
		pool.wg.Add(1)
		go pool.healthCheckLoop()
	}

	return pool, nil
}

// createConnection creates a new gRPC connection to a host.
func (p *ConnectionPool) createConnection(host string) (*Connection, error) {
	var opts []grpc.DialOption

	// Set up credentials
	if p.config.TLSConfig != nil {
		opts = append(opts, grpc.WithTransportCredentials(credentials.NewTLS(p.config.TLSConfig)))
	} else {
		opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}

	// Set max receive message size
	opts = append(opts, grpc.WithDefaultCallOptions(
		grpc.MaxCallRecvMsgSize(p.config.MaxRecvSize),
	))

	// Every call says which driver sends it (ClientHeader).
	opts = append(opts, clientHeaderDialOptions()...)

	// Fixed HTTP/2 windows, so gRPC does not probe the link with PING frames
	// on every call (Config.InitialStreamWindowSize). Validate checked the values.
	if stream, conn, err := p.config.flowControlWindows(); err != nil {
		return nil, err
	} else if stream > 0 {
		opts = append(opts, grpc.WithStaticStreamWindowSize(stream), grpc.WithStaticConnWindowSize(conn))
	}

	// Set keepalive parameters
	opts = append(opts, grpc.WithKeepaliveParams(keepalive.ClientParameters{
		Time:                30 * time.Second,
		Timeout:             10 * time.Second,
		PermitWithoutStream: true,
	}))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, err := grpc.DialContext(ctx, host, opts...)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	return &Connection{
		host:     host,
		conn:     conn,
		healthy:  true,
		lastPing: now,
		created:  now,
	}, nil
}

// GetConnection returns a healthy connection from the pool.
//
// The connection is the pool's as it is now: when the pool replaces it (its
// health check, or a call that found the server unreachable), it closes it
// once no call it counted runs on it, which does not count calls made
// directly on what this returns. The client makes its calls through the pool.
func (p *ConnectionPool) GetConnection() (*grpc.ClientConn, error) {
	conn, err := p.healthyConnection()
	if err != nil {
		return nil, err
	}
	return conn.conn, nil
}

// healthyConnection returns a healthy pool entry.
func (p *ConnectionPool) healthyConnection() (*Connection, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	if p.closed {
		return nil, ErrConnectionClosed
	}

	// Find a healthy connection
	for _, lanes := range p.connections {
		for _, conn := range lanes {
			conn.mu.RLock()
			healthy := conn.healthy
			conn.mu.RUnlock()

			if healthy {
				return conn, nil
			}
		}
	}

	return nil, ErrNoConnection
}

// acquireConn returns the pool's connection to host with a call counted on it
// (Connection.acquire), or nil when the pool has none. Counted under the
// pool's lock, so the pool cannot replace and close it between the two.
func (p *ConnectionPool) acquireConn(host string) *Connection {
	p.mu.RLock()
	defer p.mu.RUnlock()
	lanes := p.connections[host]
	if len(lanes) == 0 {
		return nil
	}
	conn := p.pick(lanes)
	conn.acquire()
	return conn
}

// pick returns the lane with the fewest calls running, looking from the next
// lane in turn, so idle lanes are used in rotation and a lane held by a long
// call or stream is passed over. A lane that is not READY or IDLE is passed
// over while a readier one exists: a failing lane has no calls, so it would
// look least loaded and fail every call sent to it.
func (p *ConnectionPool) pick(lanes []*Connection) *Connection {
	n := len(lanes)
	if n == 1 {
		return lanes[0]
	}
	start := int(p.next.Add(1) % uint64(n))
	best := lanes[start]
	least := best.inflight.Load()
	for i := 1; i < n && least > 0; i++ {
		c := lanes[(start+i)%n]
		if l := c.inflight.Load(); l < least {
			best, least = c, l
		}
	}
	if laneRank(best) == laneReady {
		return best
	}
	// Prefer a ready lane, then one still connecting (its call waits for the
	// connection), over one that is failing; among equals the fewest calls.
	pick, rank := best, laneRank(best)
	for i := 0; i < n; i++ {
		c := lanes[(start+i)%n]
		if c == best {
			continue
		}
		r := laneRank(c)
		if r > rank || (r == rank && c.inflight.Load() < pick.inflight.Load()) {
			pick, rank = c, r
		}
	}
	return pick
}

const (
	laneFailing = iota
	laneConnecting
	laneReady
)

// laneRank tells how ready a lane is for a call: READY or IDLE (it connects on
// the call), CONNECTING, or failing (TRANSIENT_FAILURE, SHUTDOWN).
func laneRank(c *Connection) int {
	switch c.conn.GetState() {
	case connectivity.Ready, connectivity.Idle:
		return laneReady
	case connectivity.Connecting:
		return laneConnecting
	}
	return laneFailing
}

// isUnreachable reports whether err says the server could not be reached:
// the failures after which the pool replaces the connection.
func isUnreachable(err error) bool {
	if err == nil {
		return false
	}
	if s, ok := grpcStatusOf(err); ok && s.Code() == codes.Unavailable {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection reset by peer") ||
		strings.Contains(msg, "socket closed") ||
		strings.Contains(msg, "transport is closing")
}

// Generation returns how many times the pool has replaced a connection; pass
// it to reconnectAfterFailure from before the call that failed.
func (p *ConnectionPool) Generation() uint64 { return p.generation.Load() }

// hostConn sends each call over the pool's connection to one host as the pool
// holds it when the call starts. The pool replaces that connection when its
// health check finds it failing and on ForceReconnectAll; service clients
// built on a hostConn send their next call over the new connection, rather
// than staying on the one the pool let go of until the next Login.
type hostConn struct {
	pool *ConnectionPool
	host string
}

func (h *hostConn) Invoke(ctx context.Context, method string, args, reply interface{}, opts ...grpc.CallOption) error {
	conn := h.pool.acquireConn(h.host)
	if conn == nil {
		return ErrNoConnection
	}
	conn.unary.Add(1)
	defer func() {
		conn.unary.Add(-1)
		conn.release()
	}()
	err := conn.conn.Invoke(ctx, method, args, reply, opts...)
	conn.noteOutcome(err)
	return err
}

// noteOutcome records whether a call on c reached the server: a failure to
// reach it marks c for reconnectAfterFailure, a success clears the mark (the
// connection recovered on its own and is not rebuilt for another lane's
// failure). The flag is written only when it changes, so concurrent calls do
// not contend on it.
func (c *Connection) noteOutcome(err error) {
	switch {
	case err == nil:
		if c.failed.Load() {
			c.failed.Store(false)
		}
	case isUnreachable(err):
		if !c.failed.Load() {
			c.failed.Store(true)
		}
	}
}

func (h *hostConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	conn := h.pool.acquireConn(h.host)
	if conn == nil {
		return nil, ErrNoConnection
	}
	// The stream counts on the connection until gRPC finishes it: read to the
	// end or to an error, or its context ended. (Not through the stream's
	// Context(): asking for it commits the stream, and gRPC then no longer
	// retries it transparently on a connection the server is closing.)
	var once sync.Once
	done := func(error) { once.Do(conn.release) }
	stream, err := conn.conn.NewStream(ctx, desc, method, append(opts, grpc.OnFinish(done))...)
	conn.noteOutcome(err)
	if err != nil {
		done(err)
		return nil, err
	}
	return &countedStream{ClientStream: stream, conn: conn}, nil
}

// countedStream records each send and receive on its connection, while it
// waits and when it ends (Connection.closeWhenIdle).
type countedStream struct {
	grpc.ClientStream
	conn *Connection
}

func (s *countedStream) SendMsg(m interface{}) error {
	s.conn.waiting.Add(1)
	defer s.done()
	return s.ClientStream.SendMsg(m)
}

func (s *countedStream) RecvMsg(m interface{}) error {
	s.conn.waiting.Add(1)
	defer s.done()
	return s.ClientStream.RecvMsg(m)
}

// Header waits for the server's headers, as a receive waits for a reply.
func (s *countedStream) Header() (metadata.MD, error) {
	s.conn.waiting.Add(1)
	defer s.done()
	return s.ClientStream.Header()
}

func (s *countedStream) done() {
	s.conn.touch()
	s.conn.waiting.Add(-1)
}

// GetConnectionForHost returns a connection to a specific host. As with
// GetConnection, calls made directly on it are not counted: the pool may close
// it under them when it replaces it.
func (p *ConnectionPool) GetConnectionForHost(host string) (*grpc.ClientConn, error) {
	p.mu.RLock()
	lanes := p.connections[host]
	p.mu.RUnlock()

	if len(lanes) == 0 {
		return nil, ErrNoConnection
	}

	for _, conn := range lanes {
		conn.mu.RLock()
		healthy := conn.healthy
		conn.mu.RUnlock()
		if healthy {
			return conn.conn, nil
		}
	}
	return nil, ErrConnectionFailed
}

// healthCheckLoop periodically checks the health of all connections.
func (p *ConnectionPool) healthCheckLoop() {
	defer p.wg.Done()

	ticker := time.NewTicker(p.config.HealthCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			p.checkHealth()
		}
	}
}

// checkHealth checks the health of all connections.
//
// Connectivity-state semantics:
//   - READY / IDLE        — healthy; reset the unhealthy counter.
//   - CONNECTING          — transient; leave the counter alone, don't
//     reconnect (the channel is healing itself).
//   - SHUTDOWN            — terminal; reconnect immediately.
//   - TRANSIENT_FAILURE   — count toward unhealthy; reconnect only after
//     unhealthyReconnectThreshold consecutive ticks.
//
// Replacing a connection (replace) keeps the old one open for the calls
// running on it, and closes it when they end.
func (p *ConnectionPool) checkHealth() {
	p.mu.RLock()
	hosts := make([]string, 0, len(p.connections))
	for host := range p.connections {
		hosts = append(hosts, host)
	}
	p.mu.RUnlock()

	for _, host := range hosts {
		for _, conn := range p.lanes(host) {
			p.checkLane(host, conn)
		}
	}
}

// checkLane checks one connection to host (see checkHealth).
func (p *ConnectionPool) checkLane(host string, conn *Connection) {
	{
		state := conn.conn.GetState().String()

		switch state {
		case "READY", "IDLE":
			conn.mu.Lock()
			conn.healthy = true
			conn.consecutiveUnhealthy = 0
			conn.lastPing = time.Now()
			conn.mu.Unlock()

		case "CONNECTING":
			// Transient — let the channel heal itself.

		case "SHUTDOWN":
			conn.mu.Lock()
			conn.healthy = false
			conn.consecutiveUnhealthy = unhealthyReconnectThreshold
			conn.mu.Unlock()
			p.replace(host, conn)

		default:
			// TRANSIENT_FAILURE or any other non-READY state.
			conn.mu.Lock()
			conn.consecutiveUnhealthy++
			shouldReconnect := conn.consecutiveUnhealthy >= unhealthyReconnectThreshold
			if shouldReconnect {
				conn.healthy = false
			}
			conn.mu.Unlock()
			if shouldReconnect {
				p.replace(host, conn)
			}
		}
	}
}

// ForceReconnectAll rebuilds every host's gRPC connection in the pool now, so
// the next call gets a fresh one. Each replaced connection stays open for the
// calls still running on it and is closed when the last of them ends (at most
// retiredCloseAfter later).
func (p *ConnectionPool) ForceReconnectAll() {
	for _, host := range p.Hosts() {
		for _, conn := range p.lanes(host) {
			p.replace(host, conn)
		}
	}
}

// reconnectAfterFailure rebuilds the connections on which the last call failed
// because the server could not be reached (Connection.failed), once per burst
// of failures: not when the pool replaced a connection since the call started
// (gen, from Generation), and not a connection built less than
// minRebuildInterval ago. During a restart every call fails; each one
// rebuilding left one open connection per failed call. A lane on which no
// call failed is left alone: one failing lane rebuilt every lane.
func (p *ConnectionPool) reconnectAfterFailure(gen uint64) {
	if p.generation.Load() != gen {
		return // another failed call already rebuilt
	}
	for _, host := range p.Hosts() {
		for _, conn := range p.lanes(host) {
			if !conn.failed.Load() || time.Since(conn.created) < minRebuildInterval {
				continue
			}
			p.replace(host, conn)
		}
	}
}

// entry returns the pool's first connection to host, or nil.
func (p *ConnectionPool) entry(host string) *Connection {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if lanes := p.connections[host]; len(lanes) > 0 {
		return lanes[0]
	}
	return nil
}

// lanes returns a copy of the pool's connections to host.
func (p *ConnectionPool) lanes(host string) []*Connection {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append([]*Connection(nil), p.connections[host]...)
}

// replace replaces the pool's connection to host, when it is still stale (the
// one the caller found failing; another caller may have replaced it already),
// with a fresh one, and retires the old one.
//
// The old connection is not closed at once, so calls still running on it
// finish there (closing it at once cancelled every pending call with a
// "Channel closed!"-style error); the next call goes over the new one
// (hostConn). It is closed when its last call ends, or when only streams
// that stopped moving are left (closeWhenIdle). It used to be left open
// until the process ended: one open, self-reconnecting connection per
// replacement.
func (p *ConnectionPool) replace(host string, stale *Connection) {
	p.mu.Lock()
	lane := -1
	for i, c := range p.connections[host] {
		if c == stale {
			lane = i
		}
	}
	if p.closed || lane < 0 {
		p.mu.Unlock()
		return
	}

	// Build a new connection up-front; only swap if it succeeds.
	newConn, err := p.createConnection(host)
	if err != nil {
		p.mu.Unlock()
		return
	}
	// A new slice: lanes copies handed out earlier stay as they were.
	lanes := append([]*Connection(nil), p.connections[host]...)
	lanes[lane] = newConn
	p.connections[host] = lanes
	p.generation.Add(1)
	p.retired[stale] = struct{}{}
	stale.onClosed = p.forgetRetired
	stale.idleCap = retiredCloseAfter
	stale.retired.Store(true)
	p.mu.Unlock()

	stale.closeWhenIdle()
}

// forgetRetired drops a retired connection once it is closed.
func (p *ConnectionPool) forgetRetired(c *Connection) {
	p.mu.Lock()
	delete(p.retired, c)
	p.mu.Unlock()
}

// RetiredConnections returns how many replaced connections are still open for
// calls running on them.
func (p *ConnectionPool) RetiredConnections() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.retired)
}

// Close closes all connections in the pool.
func (p *ConnectionPool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}

	p.closed = true
	close(p.stopCh)

	// Close all connections, and the replaced ones still open for their calls
	for _, lanes := range p.connections {
		for _, conn := range lanes {
			conn.conn.Close()
		}
	}
	retired := make([]*Connection, 0, len(p.retired))
	for conn := range p.retired {
		retired = append(retired, conn)
	}
	p.mu.Unlock()
	for _, conn := range retired {
		conn.close()
	}

	// Wait for the health check only after letting go of the lock: a tick
	// that is running takes it to read the pool, and Close waiting for that
	// tick while holding it never returned.
	p.wg.Wait()
	return nil
}

// HealthyHostCount returns the number of healthy hosts.
func (p *ConnectionPool) HealthyHostCount() int {
	p.mu.RLock()
	defer p.mu.RUnlock()

	count := 0
	for _, lanes := range p.connections {
		for _, conn := range lanes {
			conn.mu.RLock()
			healthy := conn.healthy
			conn.mu.RUnlock()
			if healthy {
				count++
				break
			}
		}
	}
	return count
}

// Hosts returns the list of configured hosts.
func (p *ConnectionPool) Hosts() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	hosts := make([]string, 0, len(p.connections))
	for host := range p.connections {
		hosts = append(hosts, host)
	}
	return hosts
}

// TLSConfigFromFiles creates a TLS configuration from certificate files.
//
// Either or both client credentials (certFile + keyFile) and a custom CA bundle
// (caFile) may be supplied:
//   - Server-only TLS with custom CA: certFile == "", keyFile == "", caFile != ""
//   - Mutual TLS (mTLS): certFile != "", keyFile != "", caFile != "" (or "" for system roots)
//   - Supplying only one of certFile or keyFile returns an error.
func TLSConfigFromFiles(certFile, keyFile, caFile string) (*tls.Config, error) {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}

	if certFile != "" || keyFile != "" {
		if certFile == "" || keyFile == "" {
			return nil, fmt.Errorf("both certFile and keyFile must be provided when configuring a client certificate")
		}
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("failed to load client key pair: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}

	if caFile != "" {
		caPEM, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("failed to read CA file %q: %w", caFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("failed to parse any valid CA certificates from %q", caFile)
		}
		cfg.RootCAs = pool
	}

	return cfg, nil
}
