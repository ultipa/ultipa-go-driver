package gqldb

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func TestConfig_FlowControlWindows(t *testing.T) {
	for _, tc := range []struct {
		stream, conn int
		ws, wc       int32
		bad          bool
	}{
		{0, 0, DefaultInitialWindowSize, DefaultInitialConnWindowSize, false},
		{4 << 20, 32 << 20, 4 << 20, 32 << 20, false},
		{-1, -1, -1, -1, false},
		{-1, 0, 0, 0, true},
		{1024, 0, 0, 0, true},
		{0, 65535, 0, 0, true},
		{1 << 31, 0, 0, 0, true},
	} {
		c := DefaultConfig()
		c.InitialStreamWindowSize, c.InitialConnectionWindowSize = tc.stream, tc.conn
		ws, wc, err := c.flowControlWindows()
		if (err != nil) != tc.bad || (!tc.bad && (ws != tc.ws || wc != tc.wc)) {
			t.Errorf("windows %d/%d: got %d/%d, %v", tc.stream, tc.conn, ws, wc, err)
		}
		if verr := c.Validate(); (verr != nil) != tc.bad {
			t.Errorf("windows %d/%d: Validate = %v", tc.stream, tc.conn, verr)
		}
	}
	b := NewConfigBuilder().FlowControlWindows(2<<20, 8<<20).Build()
	if b.InitialStreamWindowSize != 2<<20 || b.InitialConnectionWindowSize != 8<<20 {
		t.Errorf("builder: %d/%d", b.InitialStreamWindowSize, b.InitialConnectionWindowSize)
	}
}

// frameProxy forwards one TCP connection and counts the HTTP/2 frames the
// client sends, and the settings it announces.
type frameProxy struct {
	mu       sync.Mutex
	frames   map[byte]int
	settings map[uint16]uint32
}

func (p *frameProxy) count(r io.Reader) {
	var buf []byte
	tmp := make([]byte, 32<<10)
	preface := 24
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			d := tmp[:n]
			if preface > 0 {
				k := min(preface, len(d))
				d, preface = d[k:], preface-k
			}
			buf = append(buf, d...)
			p.mu.Lock()
			for len(buf) >= 9 {
				l := int(buf[0])<<16 | int(buf[1])<<8 | int(buf[2])
				if len(buf) < 9+l {
					break
				}
				typ, flags := buf[3], buf[4]
				p.frames[typ]++
				if typ == 4 && flags&1 == 0 {
					for s := buf[9 : 9+l]; len(s) >= 6; s = s[6:] {
						p.settings[binary.BigEndian.Uint16(s)] = binary.BigEndian.Uint32(s[2:])
					}
				}
				buf = buf[9+l:]
			}
			p.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// TestConnection_FixedWindowsOnTheWire (F42): a client connection announces
// the 1 MiB call window and sends no PING for short calls, where gRPC's
// dynamic windows sent one with the first data of every call.
func TestConnection_FixedWindowsOnTheWire(t *testing.T) {
	srv := grpc.NewServer(grpc.StaticStreamWindowSize(1<<20), grpc.StaticConnWindowSize(16<<20))
	healthpb.RegisterHealthServer(srv, health.NewServer())
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(backend)
	defer srv.Stop()

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	p := &frameProxy{frames: map[byte]int{}, settings: map[uint16]uint32{}}
	go func() {
		for {
			in, err := front.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", backend.Addr().String())
			if err != nil {
				in.Close()
				return
			}
			go func() { io.Copy(in, out); in.Close() }()
			go func() { p.count(io.TeeReader(in, out)); out.Close() }()
		}
	}()

	cfg := DefaultConfig()
	cfg.Hosts = []string{front.Addr().String()}
	cfg.HealthCheckInterval = 0
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	pool, err := NewConnectionPool(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	cc, err := pool.GetConnection()
	if err != nil {
		t.Fatal(err)
	}
	hc := healthpb.NewHealthClient(cc)
	for i := 0; i < 100; i++ {
		if _, err := hc.Check(context.Background(), &healthpb.HealthCheckRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if got := p.settings[0x4]; got != DefaultInitialWindowSize {
		t.Errorf("client announced call window %d, want %d", got, DefaultInitialWindowSize)
	}
	if p.frames[6] != 0 {
		t.Errorf("client sent %d PING frames over 100 calls, want 0", p.frames[6])
	}
}
