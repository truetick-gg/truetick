package lifecycle

import (
	"context"
	"net"
	"testing"
	"time"

	"mchost/internal/protocol"
	"mchost/internal/proxyproto"
)

// fakeMCServer accepts one connection, consumes the handshake + status request,
// and replies with a valid Status Response.
func fakeMCServer(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _, _ = protocol.ReadPacket(c) // handshake
		_, _, _ = protocol.ReadPacket(c) // status request
		_ = protocol.WriteStatusResponse(c, "ready", 765, 20)
	}()
	return ln
}

func TestProberReadyOnMCStatusResponse(t *testing.T) {
	ln := fakeMCServer(t)
	defer ln.Close()

	p := NewMCStatusProber(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if !p.Ready(ctx, ln.Addr().String(), false) {
		t.Fatal("expected MC-responding server to be ready")
	}
}

// TestProberNotReadyOnAcceptThenClose reproduces the real-world failure mode:
// a published Docker host port (or TCP proxy) accepts the connection before the
// MC server is actually up. A bare TCP dial would falsely report ready; the
// status prober must report NOT ready.
func TestProberNotReadyOnAcceptThenClose(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close() // drop immediately — no MC status response
		}
	}()

	p := NewMCStatusProber(500 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if p.Ready(ctx, ln.Addr().String(), false) {
		t.Fatal("expected accept-then-close port to be NOT ready")
	}
	if p.Ready(ctx, "127.0.0.1:1", false) { // closed port
		t.Fatal("expected closed port to be not ready")
	}
}

// statusServer accepts one connection, optionally reads a PROXY v2 header,
// drains the handshake + status-request, then writes a minimal Status
// Response packet (payload id 0x00) that mcStatusProber accepts.
func statusServer(t *testing.T, expectHeader bool) (addr string, gotHeader chan bool) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gotHeader = make(chan bool, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		defer ln.Close()
		hdr := false
		if expectHeader {
			if _, err := proxyproto.ReadHeader(conn); err == nil {
				hdr = true
			}
		}
		gotHeader <- hdr
		_, _, _ = protocol.ReadPacket(conn) // handshake
		buf := make([]byte, 2)
		_, _ = conn.Read(buf)                // status request [0x01,0x00]
		_, _ = conn.Write([]byte{0x01, 0x00}) // Status Response: len=1, payload id 0x00
	}()
	return ln.Addr().String(), gotHeader
}

func TestProberSendsProxyHeaderWhenRequested(t *testing.T) {
	addr, got := statusServer(t, true)
	p := NewMCStatusProber(2 * time.Second)
	if !p.Ready(context.Background(), addr, true) {
		t.Fatal("expected ready=true with proxy header")
	}
	if !<-got {
		t.Fatal("backend did not receive a PROXY header")
	}
}

func TestProberNoHeaderByDefault(t *testing.T) {
	addr, got := statusServer(t, false)
	p := NewMCStatusProber(2 * time.Second)
	if !p.Ready(context.Background(), addr, false) {
		t.Fatal("expected ready=true without header")
	}
	if <-got {
		t.Fatal("backend unexpectedly saw a header")
	}
}
