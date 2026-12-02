package lifecycle

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"strconv"
	"time"

	"mchost/internal/protocol"
	"mchost/internal/proxyproto"
)

// Prober tests whether a server is ready to accept players.
type Prober interface {
	Ready(ctx context.Context, addr string, proxyHeader bool) bool
}

// mcStatusProber checks readiness via a real Minecraft status (server-list) ping.
// A bare TCP dial is insufficient: a published Docker host port (or a TCP proxy)
// accepts the connection before the in-container server actually listens, which
// causes a false-positive readiness and a dropped player. Requiring a valid
// status response confirms the MC server itself is accepting connections.
type mcStatusProber struct {
	timeout time.Duration
}

// NewMCStatusProber returns a Prober that performs a Minecraft status handshake.
func NewMCStatusProber(timeout time.Duration) *mcStatusProber {
	return &mcStatusProber{timeout: timeout}
}

// Ready dials addr and performs a status (next-state 1) handshake + request,
// returning true only if the server replies with a Status Response packet.
func (p *mcStatusProber) Ready(ctx context.Context, addr string, proxyHeader bool) bool {
	d := net.Dialer{Timeout: p.timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(p.timeout))

	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	port, _ := strconv.Atoi(portStr)

	// A proxy-protocol backend expects a PROXY v2 header on every connection,
	// status pings included; send one for a synthetic loopback client so the
	// readiness probe isn't rejected (ADR-0023, toBackend).
	if proxyHeader {
		dstIP := net.ParseIP(host)
		if dstIP == nil {
			dstIP = net.IPv4(127, 0, 0, 1)
		}
		src := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
		dst := &net.TCPAddr{IP: dstIP, Port: port}
		if err := proxyproto.WriteHeader(conn, src, dst); err != nil {
			return false
		}
	}

	// Handshake packet (id 0x00), next state = 1 (status).
	var hs bytes.Buffer
	_ = protocol.WriteVarInt(&hs, 0x00)
	_ = protocol.WriteVarInt(&hs, 765) // protocol 765 = MC 1.20.4
	_ = protocol.WriteVarInt(&hs, len(host))
	hs.WriteString(host)
	_ = binary.Write(&hs, binary.BigEndian, uint16(port))
	_ = protocol.WriteVarInt(&hs, 1)

	var frame bytes.Buffer
	_ = protocol.WriteVarInt(&frame, hs.Len())
	frame.Write(hs.Bytes())
	if _, err := conn.Write(frame.Bytes()); err != nil {
		return false
	}
	// Status Request packet: [len=1][id=0x00].
	if _, err := conn.Write([]byte{0x01, 0x00}); err != nil {
		return false
	}
	// Expect a Status Response (packet id 0x00) back.
	_, body, err := protocol.ReadPacket(conn)
	if err != nil || len(body) == 0 {
		return false
	}
	return body[0] == 0x00
}
