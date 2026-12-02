package main

import (
	"net"
	"strings"
	"testing"
	"time"

	"mchost/internal/protocol"
)

// fakeMCStatusServer accepts one connection, consumes handshake + status request,
// and replies with a valid status response.
func fakeMCStatusServer(t *testing.T) net.Listener {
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
		_ = protocol.WriteStatusResponse(c, "ok", 765, 20)
	}()
	return ln
}

func TestPingReadyAndNotReady(t *testing.T) {
	ln := fakeMCStatusServer(t)
	defer ln.Close()
	if !ping(ln.Addr().String(), time.Second) {
		t.Fatal("expected ready against fake MC status server")
	}
	if ping("127.0.0.1:1", 200*time.Millisecond) {
		t.Fatal("expected not-ready against closed port")
	}
}

func TestStatusReturnsJSON(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _, _ = protocol.ReadPacket(c) // handshake
		_, _, _ = protocol.ReadPacket(c) // status request
		_ = protocol.WriteStatus(c, protocol.Status{Description: "zz", Protocol: 765, MaxPlayers: 20, FaviconPNG: []byte{1}})
	}()
	js, err := status(ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(js, `"favicon":"data:image/png;base64,AQ=="`) || !strings.Contains(js, `"zz"`) {
		t.Fatalf("status JSON = %s", js)
	}
}
