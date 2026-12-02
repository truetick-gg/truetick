package frontproxy

import (
	"io"
	"log"
	"net"
	"time"

	"mchost/internal/protocol"
	"mchost/internal/proxy"
)

// FrontProxy is the per-region L4 router. It reads the handshake hostname,
// looks up the owning node's edge addr, replays the handshake, and splices.
type FrontProxy struct {
	table            *RouteTable
	dialTimeout      time.Duration
	handshakeTimeout time.Duration
}

// New constructs a FrontProxy.
func New(table *RouteTable, dialTimeout, handshakeTimeout time.Duration) *FrontProxy {
	return &FrontProxy{table: table, dialTimeout: dialTimeout, handshakeTimeout: handshakeTimeout}
}

// Serve accepts connections until ln is closed.
func (p *FrontProxy) Serve(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go p.Handle(c)
	}
}

// Handle routes one player connection to its server's node-edge. What it
// cannot route it answers instead of closing (B19), with the node edge's own
// texts: an address with no route is "no server found" (or the use-the-name
// hint for a bare IP) once the table has loaded; before the first successful
// fetch, and when the node's edge can't be dialed, it is "can't reach this
// server right now" — the server may well exist.
func (p *FrontProxy) Handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(p.handshakeTimeout))
	raw, body, err := protocol.ReadPacket(conn)
	if err != nil {
		return
	}
	hs, err := protocol.ParseHandshake(body)
	if err != nil {
		return
	}
	addr, ok := p.table.Lookup(hs.ServerAddress)
	if !ok {
		log.Printf("frontproxy: no route for %q", hs.ServerAddress)
		if !p.table.Loaded() {
			proxy.Refuse(conn, hs, proxy.UnreachableMsg)
			return
		}
		proxy.Refuse(conn, hs, proxy.UnroutedMsg(protocol.RoutingHost(hs.ServerAddress)))
		return
	}
	backend, err := net.DialTimeout("tcp", addr, p.dialTimeout)
	if err != nil {
		log.Printf("frontproxy: dial %s (%s): %v", hs.ServerAddress, addr, err)
		proxy.Refuse(conn, hs, proxy.UnreachableMsg)
		return
	}
	defer backend.Close()
	// Replay the full raw handshake bytes to the node-edge, then splice everything else.
	if _, err := backend.Write(raw); err != nil {
		return
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return
	}
	splice(conn, backend)
}

// splice bidirectionally copies until either side closes.
func splice(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(a, b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(b, a); done <- struct{}{} }()
	<-done
}
