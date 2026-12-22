package gqldb

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/protobuf/types/known/emptypb"
)

// When the server goes away, every call fails as unreachable and the driver
// rebuilds its connection so the next call gets a fresh one. It rebuilt once
// per failed call and never closed the connection it replaced, which kept
// reconnecting by itself: AICHAX's server held 627 connections to GQLDB after
// two restarts instead of 1. The driver now rebuilds once per burst of
// failures and closes a replaced connection when its last call ends.

// countingListener counts the server's open connections.
type countingListener struct {
	net.Listener
	open atomic.Int64
}

type countedConn struct {
	net.Conn
	l    *countingListener
	once sync.Once
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.open.Add(1)
	return &countedConn{Conn: c, l: l}, nil
}

func (c *countedConn) Close() error {
	c.once.Do(func() { c.l.open.Add(-1) })
	return c.Conn.Close()
}

// serveAt serves handler at addr ("127.0.0.1:0" for any port) and returns the
// server, its listener and its address.
func serveAt(t *testing.T, addr string, handler grpc.StreamHandler) (*grpc.Server, *countingListener, string) {
	t.Helper()
	var lis net.Listener
	var err error
	for i := 0; i < 50; i++ { // the port of a stopped server comes free shortly
		if lis, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	cl := &countingListener{Listener: lis}
	srv := grpc.NewServer(grpc.UnknownServiceHandler(handler))
	go func() { _ = srv.Serve(cl) }()
	t.Cleanup(srv.Stop)
	return srv, cl, lis.Addr().String()
}

func TestReconnect_FailedCallsDuringARestartLeaveOneConnection(t *testing.T) {
	restore := minRebuildInterval
	minRebuildInterval = 200 * time.Millisecond
	defer func() { minRebuildInterval = restore }()

	rec := &callRecorder{}
	srv, _, addr := serveAt(t, "127.0.0.1:0", rec.handle)
	client, err := NewClient(NewConfigBuilder().Hosts(addr).HealthCheckInterval(0).Build())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := client.Login(ctx, "u", "p"); err != nil {
		t.Fatalf("login: %v", err)
	}

	// The server restarts; calls keep coming and fail meanwhile, 200 at once
	// and then one after another for a second.
	srv.Stop()
	time.Sleep(300 * time.Millisecond)
	failed := 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			callCtx, callCancel := context.WithTimeout(ctx, 2*time.Second)
			defer callCancel()
			if _, err := client.Gql(callCtx, "RETURN 1", nil); err != nil {
				mu.Lock()
				failed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for end := time.Now().Add(time.Second); time.Now().Before(end); {
		callCtx, callCancel := context.WithTimeout(ctx, 200*time.Millisecond)
		if _, err := client.Gql(callCtx, "RETURN 1", nil); err != nil {
			failed++
		}
		callCancel()
	}
	if failed < 200 {
		t.Fatalf("only %d calls failed while the server was down", failed)
	}

	_, back, _ := serveAt(t, addr, rec.handle)
	// One call over the pool's connection; every connection the driver keeps
	// open finds the server again within its reconnect backoff.
	for {
		callCtx, callCancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := client.Gql(callCtx, "RETURN 1", nil)
		callCancel()
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("no call succeeded after the restart: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(5 * time.Second)
	// One connection per pool lane (PoolSize), not one per failed call.
	if open := back.open.Load(); open > int64(client.config.PoolSize) {
		t.Fatalf("after %d failed calls the server holds %d connections from one client, want at most PoolSize = %d", failed, open, client.config.PoolSize)
	}
	if n := client.pool.RetiredConnections(); n != 0 {
		t.Errorf("%d replaced connections still open with no call on them", n)
	}
}

// holdingServer answers Gql only once released, and GqlStream with one reply
// followed by nothing until released; every other call at once.
type holdingServer struct {
	rec     callRecorder
	started chan string
	release chan struct{}
	// ticks, when set, makes GqlStream send that many replies 50 ms apart
	// and end, holding nothing. firstAfter delays the first of them.
	ticks      int
	firstAfter time.Duration
}

func (h *holdingServer) handle(srv interface{}, stream grpc.ServerStream) error {
	method, _ := grpc.MethodFromServerStream(stream)
	switch {
	case strings.HasSuffix(method, "/Gql"):
		if err := stream.RecvMsg(new(emptypb.Empty)); err != nil {
			return err
		}
		h.started <- "Gql"
		<-h.release
		return stream.SendMsg(new(emptypb.Empty))
	case strings.HasSuffix(method, "/GqlStream"):
		if err := stream.RecvMsg(new(emptypb.Empty)); err != nil {
			return err
		}
		if h.ticks > 0 {
			h.started <- "GqlStream"
			time.Sleep(h.firstAfter)
			for i := 0; i < h.ticks; i++ {
				if err := stream.SendMsg(new(emptypb.Empty)); err != nil {
					return err
				}
				time.Sleep(50 * time.Millisecond)
			}
			return nil
		}
		if err := stream.SendMsg(new(emptypb.Empty)); err != nil {
			return err
		}
		h.started <- "GqlStream"
		select {
		case <-h.release:
		case <-stream.Context().Done():
		}
		return nil
	}
	return h.rec.handle(srv, stream)
}

func newHoldingClient(t *testing.T, ticks ...int) (*Client, *holdingServer, string) {
	t.Helper()
	h := &holdingServer{started: make(chan string, 4), release: make(chan struct{})}
	if len(ticks) > 0 {
		h.ticks = ticks[0]
	}
	_, _, addr := serveAt(t, "127.0.0.1:0", h.handle)
	// One lane, so the call held below runs on the connection entry returns.
	client, err := NewClient(NewConfigBuilder().Hosts(addr).HealthCheckInterval(0).PoolSize(1).Build())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := client.Login(ctx, "u", "p"); err != nil {
		t.Fatalf("login: %v", err)
	}
	return client, h, addr
}

func waitShutdown(t *testing.T, cc *grpc.ClientConn, within time.Duration, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for s := cc.GetState(); s != connectivity.Shutdown; s = cc.GetState() {
		if !cc.WaitForStateChange(ctx, s) {
			t.Fatalf("%s: the replaced connection is still open (%v) after %v", what, s, within)
		}
	}
}

func TestReconnect_ACallRunningOnTheReplacedConnectionFinishesThenItCloses(t *testing.T) {
	client, h, addr := newHoldingClient(t)
	defer client.Close()
	old := client.pool.entry(addr)

	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := client.svcs().queryClient.Gql(ctx, &pb.GqlRequest{})
		done <- err
	}()
	<-h.started
	client.pool.ForceReconnectAll()
	if client.pool.entry(addr) == old {
		t.Fatal("ForceReconnectAll kept the old connection")
	}
	time.Sleep(200 * time.Millisecond)
	if s := old.conn.GetState(); s == connectivity.Shutdown {
		t.Fatal("the replaced connection was closed under a running call")
	}
	if n := client.pool.RetiredConnections(); n != 1 {
		t.Fatalf("retired connections %d, want 1", n)
	}
	close(h.release)
	if err := <-done; err != nil {
		t.Fatalf("the call running on the replaced connection failed: %v", err)
	}
	waitShutdown(t, old.conn, 5*time.Second, "after its last call")
	if n := client.pool.RetiredConnections(); n != 0 {
		t.Errorf("retired connections %d after the close, want 0", n)
	}
}

func TestReconnect_AStreamNeverReadToTheEndIsClosedAfterTheCap(t *testing.T) {
	restore := retiredCloseAfter
	retiredCloseAfter = 300 * time.Millisecond
	defer func() { retiredCloseAfter = restore }()

	client, h, addr := newHoldingClient(t)
	defer client.Close()
	defer close(h.release)
	old := client.pool.entry(addr)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := client.svcs().queryClient.GqlStream(ctx, &pb.GqlRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	<-h.started
	// The caller neither reads the stream to the end nor cancels it.
	client.pool.ForceReconnectAll()
	if s := old.conn.GetState(); s == connectivity.Shutdown {
		t.Fatal("closed at once under an open stream")
	}
	waitShutdown(t, old.conn, 5*time.Second, "after the cap")
}

func TestReconnect_CloseClosesReplacedConnections(t *testing.T) {
	client, h, addr := newHoldingClient(t)
	defer close(h.release)
	old := client.pool.entry(addr)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = client.svcs().queryClient.Gql(ctx, &pb.GqlRequest{})
	}()
	<-h.started
	client.pool.ForceReconnectAll()
	client.Close()
	waitShutdown(t, old.conn, 5*time.Second, "after Close")
}

// A stream read to the end on a replaced connection closes it then, not at
// the cap; one that keeps receiving keeps it open past the cap (a long export
// on a connection replaced after another call failed ran to its end before).
func TestReconnect_StreamsOnTheReplacedConnection(t *testing.T) {
	t.Run("ReadToTheEndClosesIt", func(t *testing.T) {
		restore := retiredCloseAfter
		retiredCloseAfter = time.Hour
		defer func() { retiredCloseAfter = restore }()
		client, h, addr := newHoldingClient(t, 6)
		defer client.Close()
		old := client.pool.entry(addr)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		stream, err := client.svcs().queryClient.GqlStream(ctx, &pb.GqlRequest{})
		if err != nil {
			t.Fatal(err)
		}
		<-h.started
		client.pool.ForceReconnectAll()
		n := 0
		for ; err == nil; n++ {
			_, err = stream.Recv()
		}
		if err != io.EOF || n != 7 {
			t.Fatalf("the stream on the replaced connection: %d receives, ended with %v", n, err)
		}
		waitShutdown(t, old.conn, 5*time.Second, "after the stream's end")
	})
	t.Run("AMovingStreamOutlivesTheCap", func(t *testing.T) {
		restore := retiredCloseAfter
		retiredCloseAfter = 200 * time.Millisecond
		defer func() { retiredCloseAfter = restore }()
		client, h, addr := newHoldingClient(t, 20) // 1 s of replies
		defer client.Close()
		old := client.pool.entry(addr)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		stream, err := client.svcs().queryClient.GqlStream(ctx, &pb.GqlRequest{})
		if err != nil {
			t.Fatal(err)
		}
		<-h.started
		client.pool.ForceReconnectAll()
		n := 0
		for ; err == nil; n++ {
			_, err = stream.Recv()
		}
		if err != io.EOF || n != 21 {
			t.Fatalf("a stream receiving every 50 ms on a connection replaced with a 200 ms cap: %d receives, ended with %v", n, err)
		}
		waitShutdown(t, old.conn, 5*time.Second, "after the stream's end")
	})
}

// A stream whose caller waits for a slow first reply on a replaced connection
// is not taken for one its caller stopped reading: the server takes three
// times the cap to answer, and the stream ends normally.
func TestReconnect_AStreamWaitingForASlowFirstReplyIsNotCut(t *testing.T) {
	restore := retiredCloseAfter
	retiredCloseAfter = 200 * time.Millisecond
	defer func() { retiredCloseAfter = restore }()
	client, h, addr := newHoldingClient(t, 2)
	h.firstAfter = 600 * time.Millisecond
	defer client.Close()
	old := client.pool.entry(addr)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := client.svcs().queryClient.GqlStream(ctx, &pb.GqlRequest{})
	if err != nil {
		t.Fatal(err)
	}
	<-h.started
	client.pool.ForceReconnectAll()
	n := 0
	for ; err == nil; n++ {
		_, err = stream.Recv()
	}
	if err != io.EOF || n != 3 {
		t.Fatalf("a stream waiting 600 ms for its first reply on a connection replaced with a 200 ms cap: %d receives, ended with %v", n, err)
	}
	waitShutdown(t, old.conn, 5*time.Second, "after the stream's end")
}

// A follower read (HA) runs over the pool's connection as counted per call: a
// rebuild of every host while it runs (a failover) leaves it to finish. It
// took the raw connection, which the pool, counting no call on it, closed at
// once: "the client connection is closing".
func TestReconnect_AFollowerReadRunningDuringARebuildFinishes(t *testing.T) {
	leader := &frNode{id: "leader", isLeader: true, applied: 100}
	follower := &frNode{id: "follower", applied: 100, hold: make(chan struct{}), holding: make(chan struct{}, 1)}
	client := frClient(t, startFRNode(t, leader), startFRNode(t, follower))
	done := make(chan error, 1)
	go func() {
		_, err := client.Gql(context.Background(), "MATCH (n) RETURN n", &QueryConfig{ReadPreference: ReadPreferenceFollower})
		done <- err
	}()
	select {
	case <-follower.holding:
	case <-time.After(10 * time.Second):
		t.Fatal("the follower read never reached the follower")
	}
	client.pool.ForceReconnectAll()
	close(follower.hold)
	if err := <-done; err != nil {
		t.Fatalf("the follower read running during the rebuild failed: %v", err)
	}
	if follower.gqlCalls.Load() != 1 || leader.gqlCalls.Load() != 0 {
		t.Fatalf("served by the follower %d times, the leader %d", follower.gqlCalls.Load(), leader.gqlCalls.Load())
	}
}
