package frontproxy

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net"
	"testing"
	"time"

	"mchost/internal/protocol"
)

// encodeHandshake produces a valid Minecraft handshake packet (id 0x00) that
// protocol.ReadPacket + protocol.ParseHandshake can round-trip. Wire format:
//
//	VarInt(body length) | VarInt(0x00) | VarInt(protoVer) | VarInt(len(addr)) | addr | uint16BE(port) | VarInt(nextState)
func encodeHandshake(addr string, port uint16, nextState, protoVer int) []byte {
	var body bytes.Buffer
	_ = protocol.WriteVarInt(&body, 0x00) // packet id
	_ = protocol.WriteVarInt(&body, protoVer)
	_ = protocol.WriteVarInt(&body, len(addr))
	body.WriteString(addr)
	p := make([]byte, 2)
	binary.BigEndian.PutUint16(p, port)
	body.Write(p)
	_ = protocol.WriteVarInt(&body, nextState)

	var pkt bytes.Buffer
	_ = protocol.WriteVarInt(&pkt, body.Len())
	pkt.Write(body.Bytes())
	return pkt.Bytes()
}

// startBackend accepts one connection, reads everything sent, and echoes a
// marker so the test can confirm the splice reached it.
func startBackend(t *testing.T) (addr string, got chan []byte) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	got = make(chan []byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 512)
		n, _ := c.Read(buf)
		got <- buf[:n]
		_, _ = c.Write([]byte("OK"))
	}()
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String(), got
}

func TestFrontProxyRoutesByHostname(t *testing.T) {
	backendAddr, got := startBackend(t)
	tb := NewRouteTable()
	tb.Set(map[string]string{"srv.eu.truetick.gg": backendAddr})

	p := New(tb, 2*time.Second, 2*time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(ln)
	t.Cleanup(func() { ln.Close() })

	// Player connects and sends a handshake for srv.eu.truetick.gg.
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	hsBytes := encodeHandshake("srv.eu.truetick.gg", 25565, 2, 770)
	if _, err := conn.Write(hsBytes); err != nil {
		t.Fatal(err)
	}

	select {
	case b := <-got:
		// The backend must have received the replayed handshake bytes.
		if len(b) == 0 {
			t.Fatal("backend got no bytes")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("front-proxy did not splice to backend")
	}
}

func TestFrontProxyUnknownHostnameCloses(t *testing.T) {
	tb := NewRouteTable() // empty
	p := New(tb, time.Second, time.Second)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go p.Serve(ln)
	t.Cleanup(func() { ln.Close() })

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write(encodeHandshake("nope.eu", 25565, 2, 770))
	// B19: the proxy now answers first — a login Disconnect saying why — and
	// only then closes. Read it and send the Login Start a real client queues,
	// so the close below is the one this test has always checked for.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := protocol.ReadPacket(conn); err != nil {
		t.Fatalf("expected a login Disconnect before the close, got %v", err)
	}
	_, _ = conn.Write(loginStartPacket("steve"))
	// The proxy should close the connection (no route). A read should hit EOF.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 8)
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("expected connection closed for unknown hostname")
	}
}

// --- B19: the front-proxy answers what it cannot route, like the node edge ---

// loginStartPacket frames a login-state Login Start (id 0x00) the way a
// client sends one right behind its handshake.
func loginStartPacket(name string) []byte {
	var body bytes.Buffer
	_ = protocol.WriteVarInt(&body, 0x00)
	_ = protocol.WriteVarInt(&body, len(name))
	body.WriteString(name)
	var pkt bytes.Buffer
	_ = protocol.WriteVarInt(&pkt, body.Len())
	pkt.Write(body.Bytes())
	return pkt.Bytes()
}

// textOf decodes a login Disconnect or a Status Response body (id + JSON) and
// returns its text: the Disconnect's "text", or the status "description".
func textOf(t *testing.T, body []byte) string {
	t.Helper()
	r := bytes.NewReader(body)
	if _, _, err := protocol.ReadVarInt(r); err != nil {
		t.Fatal(err)
	}
	js, err := protocol.ReadString(r)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Text        string `json:"text"`
		Description struct {
			Text string `json:"text"`
		} `json:"description"`
	}
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		t.Fatalf("not JSON: %v: %s", err, js)
	}
	if doc.Text != "" {
		return doc.Text
	}
	return doc.Description.Text
}

// refusal sends a handshake for host through p and returns the text the
// front-proxy answered with: next=2 reads the login Disconnect (then sends the
// Login Start the drain waits for), next=1 sends a Status Request and reads
// the status description.
func refusal(t *testing.T, p *FrontProxy, host string, next int) string {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() { p.Handle(server); close(done) }()
	if _, err := client.Write(encodeHandshake(host, 25565, next, 770)); err != nil {
		t.Fatal(err)
	}
	_ = client.SetDeadline(time.Now().Add(2 * time.Second))
	if next == 1 {
		var req bytes.Buffer
		_ = protocol.WriteVarInt(&req, 1)
		_ = protocol.WriteVarInt(&req, 0)
		if _, err := client.Write(req.Bytes()); err != nil {
			t.Fatalf("ping to %q: status request never read: %v", host, err)
		}
	}
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatalf("%q (next=%d): expected an answer, got %v — a silent close", host, next, err)
	}
	if next == 2 {
		if _, err := client.Write(loginStartPacket("steve")); err != nil {
			t.Fatalf("proxy closed without draining Login Start: %v", err)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Handle did not return after the refusal")
		}
	}
	return textOf(t, body)
}

func TestFrontProxyUnknownHostGetsText(t *testing.T) {
	tb := NewRouteTable()
	tb.Set(map[string]string{"srv.eu.truetick.gg": "127.0.0.1:1"})
	p := New(tb, time.Second, time.Second)
	const noServer = "No truetick.gg server found at this address. Check the address and try again."
	for _, next := range []int{1, 2} {
		if got := refusal(t, p, "nope.eu.truetick.gg", next); got != noServer {
			t.Fatalf("next=%d: got %q, want %q", next, got, noServer)
		}
	}
	const ipHint = "Join with the server's address (like yourserver.truetick.gg), not an IP address."
	if got := refusal(t, p, "198.51.100.2", 2); got != ipHint {
		t.Fatalf("IP join: got %q, want %q", got, ipHint)
	}
}

// Before its first successful fetch the table is empty because we don't know
// the routes yet, not because the host doesn't exist.
func TestFrontProxyWithoutRoutesYetSaysUnreachable(t *testing.T) {
	p := New(NewRouteTable(), time.Second, time.Second)
	const want = "truetick.gg can't reach this server right now. Try again shortly."
	if got := refusal(t, p, "srv.eu.truetick.gg", 2); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// The route exists but its node's edge is down: the server may be fine, we
// just can't get the player there.
func TestFrontProxyDialFailureGetsText(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := ln.Addr().String()
	_ = ln.Close()
	tb := NewRouteTable()
	tb.Set(map[string]string{"srv.eu.truetick.gg": dead})
	p := New(tb, 500*time.Millisecond, time.Second)
	const want = "truetick.gg can't reach this server right now. Try again shortly."
	if got := refusal(t, p, "srv.eu.truetick.gg", 2); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// wake-02: an SRV join's "Srv.EU.truetick.gg." reaches the node edge, and the
// node edge gets the client's handshake bytes untouched.
func TestFrontProxyRoutesSRVHandshakeHost(t *testing.T) {
	backendAddr, got := startBackend(t)
	tb := NewRouteTable()
	tb.Set(map[string]string{"srv.eu.truetick.gg": backendAddr})
	p := New(tb, 2*time.Second, 2*time.Second)
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	hs := encodeHandshake("Srv.EU.truetick.gg.", 25565, 2, 770)
	if _, err := client.Write(hs); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-got:
		if !bytes.Equal(b, hs) {
			t.Fatalf("node edge got %q, want the raw handshake %q", b, hs)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SRV-form host was not routed to the node edge")
	}
}
