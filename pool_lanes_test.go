package gqldb

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/stats"
)

// laneCounter counts the calls the server receives on each connection.
type laneCounter struct {
	mu    sync.Mutex
	calls map[int64]int
	seq   atomic.Int64
}

type laneKey struct{}

func (l *laneCounter) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return context.WithValue(ctx, laneKey{}, l.seq.Add(1))
}
func (l *laneCounter) HandleConn(context.Context, stats.ConnStats) {}
func (l *laneCounter) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}
func (l *laneCounter) HandleRPC(ctx context.Context, s stats.RPCStats) {
	if _, ok := s.(*stats.InHeader); !ok {
		return
	}
	id, _ := ctx.Value(laneKey{}).(int64)
	l.mu.Lock()
	l.calls[id]++
	l.mu.Unlock()
}

// TestPool_SpreadsCallsOverPoolSizeConnections (F42): the pool opens PoolSize
// connections to a host and spreads calls over all of them; it used to open
// one, whatever PoolSize said.
func TestPool_SpreadsCallsOverPoolSizeConnections(t *testing.T) {
	lc := &laneCounter{calls: map[int64]int{}}
	srv := grpc.NewServer(grpc.StatsHandler(lc))
	healthpb.RegisterHealthServer(srv, health.NewServer())
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(lis)
	defer srv.Stop()

	cfg := DefaultConfig()
	cfg.Hosts = []string{lis.Addr().String()}
	cfg.PoolSize = 4
	cfg.HealthCheckInterval = 0
	pool, err := NewConnectionPool(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	hc := healthpb.NewHealthClient(&hostConn{pool: pool, host: cfg.Hosts[0]})
	var wg sync.WaitGroup
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if _, err := hc.Check(context.Background(), &healthpb.HealthCheckRequest{}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if len(lc.calls) != 4 {
		t.Fatalf("calls arrived on %d connections, want 4: %v", len(lc.calls), lc.calls)
	}
	for id, n := range lc.calls {
		if n < 50 {
			t.Errorf("connection %d carried %d of 800 calls; the spread is uneven: %v", id, n, lc.calls)
		}
	}
	if n := DefaultConfig().PoolSize; n < 1 || n > 8 {
		t.Errorf("default PoolSize %d, want 1..8", n)
	}
}

// TestPool_PassesOverAFailingLane (review round 2 of F42): a lane that cannot
// reach the server has no calls running, so the least-loaded choice picked it
// first and every call sent there failed. It is passed over while another
// lane is ready.
func TestPool_PassesOverAFailingLane(t *testing.T) {
	srv := grpc.NewServer()
	healthpb.RegisterHealthServer(srv, health.NewServer())
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(lis)
	defer srv.Stop()

	cfg := DefaultConfig()
	cfg.Hosts = []string{lis.Addr().String()}
	cfg.PoolSize = 3
	cfg.HealthCheckInterval = 0
	pool, err := NewConnectionPool(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Lane 1 now points at a port nobody listens on.
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := dead.Addr().String()
	dead.Close()
	bad, err := pool.createConnection(deadAddr)
	if err != nil {
		t.Fatal(err)
	}
	pool.mu.Lock()
	lanes := pool.connections[cfg.Hosts[0]]
	lanes[1] = bad
	pool.mu.Unlock()
	bad.conn.Connect()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for s := bad.conn.GetState(); s != connectivity.TransientFailure; s = bad.conn.GetState() {
		if !bad.conn.WaitForStateChange(ctx, s) {
			t.Fatalf("the dead lane never failed (state %v)", s)
		}
	}
	hc := healthpb.NewHealthClient(&hostConn{pool: pool, host: cfg.Hosts[0]})
	for i := 0; i < 30; i++ {
		if _, err := hc.Check(context.Background(), &healthpb.HealthCheckRequest{}); err != nil {
			t.Fatalf("call %d went to the failing lane: %v", i, err)
		}
	}
}

// TestPool_ReconnectRebuildsOnlyTheFailedLane (review round 2 of F42): a call
// that could not reach the server rebuilds the connection it ran on; it used
// to rebuild every lane older than minRebuildInterval.
func TestPool_ReconnectRebuildsOnlyTheFailedLane(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Hosts = []string{"127.0.0.1:1"}
	cfg.PoolSize = 3
	cfg.HealthCheckInterval = 0
	pool, err := NewConnectionPool(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	before := pool.lanes(cfg.Hosts[0])
	for _, c := range before {
		c.created = time.Now().Add(-time.Minute)
	}
	before[1].failed.Store(true)
	pool.reconnectAfterFailure(pool.Generation())
	after := pool.lanes(cfg.Hosts[0])
	if after[0] != before[0] || after[2] != before[2] {
		t.Error("a lane on which no call failed was rebuilt")
	}
	if after[1] == before[1] {
		t.Error("the lane on which a call failed was not rebuilt")
	}
	if after[1].failed.Load() {
		t.Error("the rebuilt lane starts out marked failed")
	}
}

func TestConfig_PoolSizeIsCapped(t *testing.T) {
	cfg := DefaultConfig()
	cfg.PoolSize = 1000
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.PoolSize != MaxPoolSize {
		t.Errorf("PoolSize 1000 -> %d, want %d", cfg.PoolSize, MaxPoolSize)
	}
}

// TestPool_SuccessClearsTheFailedMark (review round 3 of F42): a connection on
// which a call failed and a later one succeeded has recovered; another lane's
// failure must not rebuild it.
func TestPool_SuccessClearsTheFailedMark(t *testing.T) {
	srv := grpc.NewServer()
	healthpb.RegisterHealthServer(srv, health.NewServer())
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(lis)
	defer srv.Stop()
	cfg := DefaultConfig()
	cfg.Hosts = []string{lis.Addr().String()}
	cfg.PoolSize = 2
	cfg.HealthCheckInterval = 0
	pool, err := NewConnectionPool(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	before := pool.lanes(cfg.Hosts[0])
	for _, c := range before {
		c.created = time.Now().Add(-time.Minute)
		c.failed.Store(true)
	}
	hc := healthpb.NewHealthClient(&hostConn{pool: pool, host: cfg.Hosts[0]})
	for i := 0; i < 20; i++ {
		if _, err := hc.Check(context.Background(), &healthpb.HealthCheckRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range before {
		if c.failed.Load() {
			t.Fatalf("lane %d still marked failed after successful calls", i)
		}
	}
	pool.reconnectAfterFailure(pool.Generation())
	if after := pool.lanes(cfg.Hosts[0]); after[0] != before[0] || after[1] != before[1] {
		t.Error("a recovered lane was rebuilt")
	}
}
