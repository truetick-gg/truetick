package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/protocol"
	"mchost/internal/proxyproto"
)

// helper: build a handshake the same way a client would (see protocol tests).
func handshake(addr string, next int) []byte {
	var body bytes.Buffer
	_ = protocol.WriteVarInt(&body, 0x00)
	_ = protocol.WriteVarInt(&body, 765)
	_ = protocol.WriteVarInt(&body, len(addr))
	body.WriteString(addr)
	body.Write([]byte{0x63, 0xDD}) // port 25565
	_ = protocol.WriteVarInt(&body, next)
	var pkt bytes.Buffer
	_ = protocol.WriteVarInt(&pkt, body.Len())
	pkt.Write(body.Bytes())
	return pkt.Bytes()
}

// helper: build a Login Start packet (login-state, id 0x00) the way a real
// client sends one immediately after the handshake. Content is irrelevant to
// the proxy's drain (it reads one length-prefixed packet); only the framing
// matters.
func loginStart(name string) []byte {
	var body bytes.Buffer
	_ = protocol.WriteVarInt(&body, 0x00)
	_ = protocol.WriteVarInt(&body, len(name))
	body.WriteString(name)
	var pkt bytes.Buffer
	_ = protocol.WriteVarInt(&pkt, body.Len())
	pkt.Write(body.Bytes())
	return pkt.Bytes()
}

func TestStatusPingDoesNotWake(t *testing.T) {
	woke := false
	p := New(Deps{
		Resolve: func(host string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:  func(id string) (string, error) { woke = true; return "", nil },
		Track:   func(id string, d int) {},
		MOTD:    "Sleeping",
	})

	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)

	if _, err := client.Write(handshake("a.host", 1)); err != nil {
		t.Fatal(err)
	}
	// client sends Status Request (empty packet id 0x00)
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1) // length
	_ = protocol.WriteVarInt(&req, 0) // id
	_, _ = client.Write(req.Bytes())

	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, _, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatalf("expected status response: %v", err)
	}
	if woke {
		t.Fatal("status ping must NOT wake the server")
	}
}

func TestLoginSplicesToBackend(t *testing.T) {
	// Backend echo server: reads handshake replay, then echoes payload.
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		bc, err := backend.Accept()
		if err != nil {
			return
		}
		defer bc.Close()
		_, _, _ = protocol.ReadPacket(bc) // consume replayed handshake
		io.Copy(bc, bc)                   // echo the rest
	}()

	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:  func(string) (string, error) { return backend.Addr().String(), nil },
		Track:   func(string, int) {},
	})

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	go func() { c, _ := front.Accept(); p.Handle(c) }()

	client, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.Write(handshake("a.host", 2)) // login
	_, _ = client.Write([]byte("ping"))

	buf := make([]byte, 4)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(client, buf); err != nil {
		t.Fatalf("expected echo: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("got %q, want ping", buf)
	}
}

// tcp4ProxyHeader returns a PROXY v2 TCP4 header for 9.9.9.9:5000 → 1.1.1.1:25565.
func tcp4ProxyHeader() []byte {
	return []byte{
		0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A,
		0x21, 0x11, 0x00, 0x0C,
		0x09, 0x09, 0x09, 0x09,
		0x01, 0x01, 0x01, 0x01,
		0x13, 0x88, // 5000
		0x63, 0xDD, // 25565
	}
}

func TestInboundProxyProtocolStrippedThenSplices(t *testing.T) {
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	gotAddr := make(chan string, 1)
	go func() {
		bc, err := backend.Accept()
		if err != nil {
			return
		}
		defer bc.Close()
		_, body, err := protocol.ReadPacket(bc)
		if err != nil {
			gotAddr <- "<read-error>"
			return
		}
		hs, err := protocol.ParseHandshake(body)
		if err != nil {
			gotAddr <- "<parse-error>"
			return
		}
		gotAddr <- hs.ServerAddress
		io.Copy(bc, bc)
	}()

	p := New(Deps{
		Resolve:         func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:          func(string) (string, error) { return backend.Addr().String(), nil },
		Track:           func(string, int) {},
		ProxyProtocolIn: true,
	})

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	go func() { c, _ := front.Accept(); p.Handle(c) }()

	client, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.Write(tcp4ProxyHeader())
	_, _ = client.Write(handshake("a.host", 2))
	_, _ = client.Write([]byte("ping"))

	buf := make([]byte, 4)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(client, buf); err != nil {
		t.Fatalf("expected echo after header strip: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("got %q, want ping", buf)
	}
	select {
	case addr := <-gotAddr:
		if addr != "a.host" {
			t.Fatalf("backend got handshake addr %q, want a.host (PROXY header not stripped?)", addr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("backend never reported a parsed handshake")
	}
}

func TestOutboundProxyProtocolToPaperBackend(t *testing.T) {
	gotHeader := make(chan *net.TCPAddr, 1)
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		bc, err := backend.Accept()
		if err != nil {
			return
		}
		defer bc.Close()
		src, err := proxyproto.ReadHeader(bc) // backend expects PROXY header first
		if err != nil {
			gotHeader <- nil
			return
		}
		gotHeader <- src
		_, _, _ = protocol.ReadPacket(bc) // then the replayed handshake
		io.Copy(bc, bc)
	}()

	p := New(Deps{
		Resolve:                  func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:                   func(string) (string, error) { return backend.Addr().String(), nil },
		Track:                    func(string, int) {},
		ProxyProtocolIn:          true,
		ProxyProtocolOut:         true,
		BackendAcceptsProxyProto: func(string) bool { return true },
	})

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	go func() { c, _ := front.Accept(); p.Handle(c) }()

	client, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.Write(tcp4ProxyHeader()) // src 9.9.9.9:5000
	_, _ = client.Write(handshake("a.host", 2))

	select {
	case src := <-gotHeader:
		if src == nil || src.IP.String() != "9.9.9.9" {
			t.Fatalf("backend got real-IP %v, want 9.9.9.9", src)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("backend never received PROXY header")
	}
}

func TestNoOutboundProxyHeaderForNonPaperBackend(t *testing.T) {
	gotAddr := make(chan string, 1)
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		bc, err := backend.Accept()
		if err != nil {
			return
		}
		defer bc.Close()
		// Non-Paper backend reads the handshake DIRECTLY — no PROXY header expected.
		_, body, err := protocol.ReadPacket(bc)
		if err != nil {
			gotAddr <- "<read-error>"
			return
		}
		hs, err := protocol.ParseHandshake(body)
		if err != nil {
			gotAddr <- "<parse-error>"
			return
		}
		gotAddr <- hs.ServerAddress
	}()

	p := New(Deps{
		Resolve:                  func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:                   func(string) (string, error) { return backend.Addr().String(), nil },
		Track:                    func(string, int) {},
		ProxyProtocolIn:          true,
		ProxyProtocolOut:         true,
		BackendAcceptsProxyProto: func(string) bool { return false }, // Fabric/Forge/Vanilla
	})

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	go func() { c, _ := front.Accept(); p.Handle(c) }()

	client, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.Write(tcp4ProxyHeader())
	_, _ = client.Write(handshake("a.host", 2))

	select {
	case addr := <-gotAddr:
		if addr != "a.host" {
			t.Fatalf("non-Paper backend got %q, want clean handshake a.host (spurious PROXY header emitted?)", addr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("backend never reported a parsed handshake")
	}
}

func TestHandleReservesConnBeforeWake(t *testing.T) {
	// Backend that consumes the replayed handshake so Handle reaches the splice.
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		bc, err := backend.Accept()
		if err != nil {
			return
		}
		defer bc.Close()
		_, _, _ = protocol.ReadPacket(bc)
		io.Copy(bc, bc)
	}()

	var mu sync.Mutex
	var order []string
	record := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}

	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure: func(id string) (string, error) {
			record("ensure")
			return backend.Addr().String(), nil
		},
		Track: func(id string, d int) {
			if d > 0 {
				record("track+")
			} else {
				record("track-")
			}
		},
	})

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	go func() { c, _ := front.Accept(); p.Handle(c) }()

	client, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.Write(handshake("a.host", 2)) // login
	_, _ = client.Write([]byte("ping"))

	buf := make([]byte, 4)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(client, buf); err != nil {
		t.Fatalf("expected echo: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(order) < 2 {
		t.Fatalf("expected track+ and ensure to be recorded, got %v", order)
	}
	if order[0] != "track+" || order[1] != "ensure" {
		t.Fatalf("connection slot must be reserved before wake: got %v, want [track+ ensure ...]", order)
	}
}

// Slow wake: Ensure дольше hold-таймаута → игроку уходит честный login-disconnect
// с брендом, хендлер возвращается, wake доигрывает в фоне и логируется.
func TestSlowWakeSendsHonestDisconnect(t *testing.T) {
	ensureDone := make(chan struct{})
	release := make(chan struct{})
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure: func(id string) (string, error) {
			<-release // блокируем дольше hold
			close(ensureDone)
			return "", context.DeadlineExceeded
		},
		Track:           func(string, int) {},
		WakeHoldTimeout: 50 * time.Millisecond,
	})
	client, server := net.Pipe()
	defer client.Close()
	handled := make(chan struct{})
	go func() { p.Handle(server); close(handled) }()

	if _, err := client.Write(handshake("a.host", 2)); err != nil { // login
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client) // login-disconnect packet
	if err != nil {
		t.Fatalf("expected slow-wake disconnect, read failed: %v", err)
	}
	if !bytes.Contains(body, []byte("Still waking up")) || !bytes.Contains(body, []byte("truetick.gg")) {
		t.Fatalf("disconnect body missing honest brand copy: %s", body)
	}
	// A real client has a Login Start queued; the proxy drains it before Close
	// (see TestSlowWakeDrainsLoginStart). Send it so the drain completes.
	if _, err := client.Write(loginStart("player")); err != nil {
		t.Fatalf("proxy closed without draining Login Start: %v", err)
	}
	select {
	case <-handled:
	case <-time.After(2 * time.Second):
		t.Fatal("Handle did not return after slow-wake disconnect")
	}
	// wake продолжается в фоне и завершается без паники после закрытия conn
	close(release)
	select {
	case <-ensureDone:
	case <-time.After(2 * time.Second):
		t.Fatal("background Ensure never finished")
	}
}

// A real MC client sends the handshake immediately followed by a Login Start,
// then waits. The slow-wake path MUST drain that Login Start before its deferred
// Close(): a close() on a socket with unread inbound data makes the OS send RST
// instead of FIN, so the client renders "SocketException: Connection reset" and
// never sees the honest "Still waking up" message we just wrote. (The status
// path drains its Status Request for exactly this reason.) On net.Pipe an
// undrained client write can never be consumed, so a proxy that closed without
// draining fails this write — mirroring the RST a real client would get.
func TestSlowWakeDrainsLoginStart(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure: func(id string) (string, error) {
			<-release // block past the hold
			return "", context.DeadlineExceeded
		},
		Track:           func(string, int) {},
		WakeHoldTimeout: 50 * time.Millisecond,
	})
	client, server := net.Pipe()
	defer client.Close()
	handled := make(chan struct{})
	go func() { p.Handle(server); close(handled) }()

	if _, err := client.Write(handshake("a.host", 2)); err != nil { // login
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client) // honest slow-wake disconnect
	if err != nil {
		t.Fatalf("expected slow-wake disconnect, read failed: %v", err)
	}
	if !bytes.Contains(body, []byte("Still waking up")) {
		t.Fatalf("disconnect body missing honest copy: %s", body)
	}
	// The client's already-queued Login Start must be drained before Close.
	_ = client.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Write(loginStart("player")); err != nil {
		t.Fatalf("proxy closed without draining Login Start (would RST a real client): %v", err)
	}
	select {
	case <-handled:
	case <-time.After(2 * time.Second):
		t.Fatal("Handle did not return after draining Login Start")
	}
}

// Fast wake: Ensure быстрее hold → сплайс как сегодня, никакого disconnect.
func TestFastWakeStillSplices(t *testing.T) {
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		bc, err := backend.Accept()
		if err != nil {
			return
		}
		defer bc.Close()
		_, _, _ = protocol.ReadPacket(bc) // consume replayed handshake
		_, _ = io.Copy(bc, bc)            // echo
	}()
	p := New(Deps{
		Resolve:         func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:          func(string) (string, error) { return backend.Addr().String(), nil },
		Track:           func(string, int) {},
		WakeHoldTimeout: 5 * time.Second,
	})
	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	go func() {
		c, err := front.Accept()
		if err != nil {
			return
		}
		p.Handle(c)
	}()
	client, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.Write(handshake("a.host", 2))
	_, _ = client.Write([]byte("ping"))
	buf := make([]byte, 4)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(client, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("splice broken after hold-wrapper: %q err=%v", buf, err)
	}
}

// Ошибка Ensure ДО hold-таймаута → существующие честные fail-тексты, без бренда.
func TestFastFailKeepsExistingCopy(t *testing.T) {
	p := New(Deps{
		Resolve:         func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:          func(string) (string, error) { return "", lifecycle.ErrStartFailedLatched },
		Track:           func(string, int) {},
		WakeHoldTimeout: 5 * time.Second,
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte("This server failed to start. Its owner can see why in the panel.")) {
		t.Fatalf("latched-fail copy changed: %s", body)
	}
	if bytes.Contains(body, []byte("truetick.gg")) {
		t.Fatalf("fail texts must NOT be branded: %s", body)
	}
	// B19 / wake-06: the latch kick used to promise "The owner has been
	// notified." — nothing notifies an owner on an agent node, and on the
	// control node only an owner-configured Discord webhook does.
	if bytes.Contains(body, []byte("notified")) {
		t.Fatalf("latched-fail copy claims a notification nothing sends: %s", body)
	}
}

// Free-tier monthly grant exhaustion (Task 6/8): honest copy — the real
// recovery path is the grant resetting on the 1st or switching the server to
// a paid plan in the panel. Must NOT claim topping up wakes a free server
// (the grant gate ignores balance) — that would be the same false-promise
// class the free-tier notify copy already had to avoid (see
// internal/email/freetier.go, internal/discordbot/render.go).
func TestFreeGrantExhaustedKeepsHonestCopy(t *testing.T) {
	p := New(Deps{
		Resolve:         func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:          func(string) (string, error) { return "", lifecycle.ErrFreeGrantExhausted },
		Track:           func(string, int) {},
		WakeHoldTimeout: 5 * time.Second,
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	want := "Free hours used up for this month. They reset on the 1st, or the owner can switch the server to a paid plan in the panel."
	if !bytes.Contains(body, []byte(want)) {
		t.Fatalf("free-grant-exhausted copy = %s, want to contain %q", body, want)
	}
	if bytes.Contains(body, []byte("top up")) {
		t.Fatalf("free-grant-exhausted copy must not promise a top-up wakes it (the grant gate ignores balance): %s", body)
	}
}

// Free pool contention (Task 6/8): transient, no false promise that topping
// up skips the pool — the pool is a shared node-capacity budget, not billing.
func TestFreePoolBusyKeepsHonestCopy(t *testing.T) {
	p := New(Deps{
		Resolve:         func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:          func(string) (string, error) { return "", lifecycle.ErrFreePoolBusy },
		Track:           func(string, int) {},
		WakeHoldTimeout: 5 * time.Second,
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	want := "Free pool is busy right now. Try again in a bit."
	if !bytes.Contains(body, []byte(want)) {
		t.Fatalf("free-pool-busy copy = %s, want to contain %q", body, want)
	}
	if bytes.Contains(body, []byte("top up")) {
		t.Fatalf("free-pool-busy copy must not promise a top-up skips the pool: %s", body)
	}
}

// Monthly spend-cap reached (spend-cap Task 4): honest copy — topping up does
// NOT lift a spend cap (it's a policy ceiling the owner set, not a balance
// gate). The two real recovery paths are raising the cap in the panel or the
// monthly reset on the 1st. Must NOT invent an ETA or promise a top-up helps.
func TestSpendCapReachedKeepsHonestCopy(t *testing.T) {
	p := New(Deps{
		Resolve:         func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:          func(string) (string, error) { return "", lifecycle.ErrSpendCapReached },
		Track:           func(string, int) {},
		WakeHoldTimeout: 5 * time.Second,
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	want := "Monthly spend cap reached. The owner can raise it, or the server wakes on the 1st."
	if !bytes.Contains(body, []byte(want)) {
		t.Fatalf("spend-cap-reached copy = %s, want to contain %q", body, want)
	}
	if bytes.Contains(body, []byte("top up")) {
		t.Fatalf("spend-cap-reached copy must not promise a top-up lifts the cap: %s", body)
	}
}

// Node-transfer gate (task 5 review finding 2): WakeDenyMessage had no case
// for lifecycle.ErrServerMoving and fell through to the generic default
// ("This server is currently unavailable. Try again shortly.") — wake-on-join
// is the most likely way to actually hit a move in flight (a player joining
// while the world is mid-copy), so the honest reason never reached the
// player. Own tailored kick copy (proxy audience, not the panel's), no
// invented duration.
//
// Generalized to "moved or renamed" (ADR-0083, Task 17, fix round 1 item 1):
// RenameServer latches an id on the SAME shared Inflight a move does, so
// ErrServerMoving fires for a rename exactly as it does for a move — a
// player joining a server stuck mid-rename was being told it was "moving to
// another node", which is false.
func TestServerMovingKeepsHonestKickCopy(t *testing.T) {
	p := New(Deps{
		Resolve:         func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:          func(string) (string, error) { return "", lifecycle.ErrServerMoving },
		Track:           func(string, int) {},
		WakeHoldTimeout: 5 * time.Second,
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	want := "This server is being moved or renamed. Try again shortly."
	if !bytes.Contains(body, []byte(want)) {
		t.Fatalf("server-moving copy = %s, want to contain %q", body, want)
	}
	if bytes.Contains(body, []byte("to another node")) {
		t.Fatalf("server-moving copy still names only a move, not a rename: %s", body)
	}
	if bytes.ContainsAny(body, "0123456789") {
		t.Fatalf("server-moving copy contains a digit — no invented ETA allowed: %s", body)
	}
}

// --- Wake-on-join toggle tests ---

// Join to a sleeping server with wake-on-join off: honest kick, Ensure NEVER called.
func TestWakeOffJoinKickedWithoutWake(t *testing.T) {
	woke := false
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20, WakeBlocked: true}, nil }, // wakeBlocked=true
		Ensure:  func(string) (string, error) { woke = true; return "", nil },
		Track:   func(string, int) {},
		MOTD:    "Sleeping",
	})
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() { p.Handle(server); close(done) }()
	if _, err := client.Write(handshake("a.host", 2)); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatalf("expected a login disconnect: %v", err)
	}
	if !bytes.Contains(body, []byte("auto-wake is off")) {
		t.Fatalf("disconnect must carry the honest manual-start text, got %q", body)
	}
	// A real client has a Login Start queued right behind the handshake; the
	// proxy drains it before Close so the message renders instead of an RST.
	// On unbuffered net.Pipe the client must send it after reading the
	// disconnect (same order as TestSlowWakeSendsHonestDisconnect) — writing
	// it earlier deadlocks both sides in blocking pipe writes.
	_ = client.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Write(loginStart("steve")); err != nil {
		t.Fatalf("proxy closed without draining Login Start: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Handle did not return after the wake-off kick")
	}
	if woke {
		t.Fatal("wake-off join must NOT call Ensure")
	}
}

// Status ping with wake off: the sleep line must not promise join-to-wake.
func TestWakeOffPingShowsManualSleepLine(t *testing.T) {
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20, WakeBlocked: true}, nil },
		Ensure:  func(string) (string, error) { return "", nil },
		Track:   func(string, int) {},
		MOTD:    "Sleeping — join to wake",
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 1))
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_, _ = client.Write(req.Bytes())
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte("auto-wake off")) {
		t.Fatalf("sleep line must say auto-wake is off, got %q", body)
	}
	if bytes.Contains(body, []byte("join to wake")) {
		t.Fatalf("sleep line must NOT promise join-to-wake, got %q", body)
	}
}

// Depth path: a stale edge that missed the fast path still shows the honest
// text when Ensure returns the sentinel (wake_off deny_reason reverse-mapped).
// Structure is a full copy of TestSpendCapReachedKeepsHonestCopy — only the
// sentinel and expected substring change. Resolve reports wakeBlocked=false
// (a stale edge cache that missed the flag), so the fast-kick path above does
// NOT fire and the depth-path errors.Is case in the deny-switch must.
func TestWakeOffDenyFromEnsureKeepsHonestCopy(t *testing.T) {
	p := New(Deps{
		Resolve:         func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:          func(string) (string, error) { return "", lifecycle.ErrWakeOnJoinDisabled },
		Track:           func(string, int) {},
		WakeHoldTimeout: 5 * time.Second,
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	want := "auto-wake is off"
	if !bytes.Contains(body, []byte(want)) {
		t.Fatalf("wake-off deny copy = %s, want to contain %q", body, want)
	}
}

// --- Cold-wake rate-limit tests (ADR-0036 layer B, H-1 wake-bomb) ---

// A throttled cold wake (server sleeping, per-IP limit exceeded) must NOT wake
// the server: Ensure is never called and the connection is dropped.
func TestColdWakeThrottledDoesNotWake(t *testing.T) {
	ensured := false
	p := New(Deps{
		Resolve:   func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:    func(string) (string, error) { ensured = true; return "", nil },
		Track:     func(string, int) {},
		AllowWake: func(string) bool { return false }, // over the limit
		// StatusBackend nil → server treated as not running (cold wake)
	})
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() { p.Handle(server); close(done) }()
	_, _ = client.Write(handshake("a.host", 2)) // login
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Handle did not return on a throttled wake")
	}
	if ensured {
		t.Fatal("a throttled cold wake must not call Ensure")
	}
}

// A cold wake under the limit proceeds to wake the server.
func TestColdWakeUnderLimitWakes(t *testing.T) {
	ensured := make(chan struct{}, 1)
	p := New(Deps{
		Resolve:   func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:    func(string) (string, error) { ensured <- struct{}{}; return "", nil },
		Track:     func(string, int) {},
		AllowWake: func(string) bool { return true },
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	select {
	case <-ensured:
	case <-time.After(2 * time.Second):
		t.Fatal("a permitted cold wake must call Ensure")
	}
}

// A join to an already-RUNNING server must never be throttled (warm join is
// cheap; per-IP cold-wake limits must not block legit reconnects / shared NAT).
func TestRunningServerJoinNotThrottled(t *testing.T) {
	ensured := make(chan struct{}, 1)
	p := New(Deps{
		Resolve:       func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:        func(string) (string, error) { ensured <- struct{}{}; return "", nil },
		Track:         func(string, int) {},
		AllowWake:     func(string) bool { return false },                         // would deny if consulted
		StatusBackend: func(string) (string, bool) { return "127.0.0.1:1", true }, // running
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	select {
	case <-ensured:
	case <-time.After(2 * time.Second):
		t.Fatal("a join to a running server must not be throttled")
	}
}

// --- Listener resilience (M-10) ---

// errListener returns its queued errors on successive Accepts, then net.ErrClosed.
type errListener struct {
	errs []error
	i    int
}

func (l *errListener) Accept() (net.Conn, error) {
	if l.i < len(l.errs) {
		e := l.errs[l.i]
		l.i++
		return nil, e
	}
	return nil, net.ErrClosed
}
func (l *errListener) Close() error   { return nil }
func (l *errListener) Addr() net.Addr { return &net.TCPAddr{} }

type tempAcceptErr struct{}

func (tempAcceptErr) Error() string   { return "temporary accept error" }
func (tempAcceptErr) Timeout() bool   { return false }
func (tempAcceptErr) Temporary() bool { return true }

// Serve must NOT die on a transient Accept error (e.g. EMFILE under FD pressure):
// it backs off and keeps serving, returning only when the listener is closed.
// Without this, an attacker who exhausts FDs permanently kills the public port.
func TestServeSurvivesTransientAcceptError(t *testing.T) {
	p := New(Deps{})
	ln := &errListener{errs: []error{tempAcceptErr{}, tempAcceptErr{}}}
	done := make(chan error, 1)
	go func() { done <- p.Serve(ln) }()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Serve returned %v, want net.ErrClosed — it must survive transient Accept errors", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve hung after a transient Accept error")
	}
}

func TestHandleTimesOutSilentClient(t *testing.T) {
	srv, cli := net.Pipe()
	p := New(Deps{
		Resolve:          func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		HandshakeTimeout: 50 * time.Millisecond,
	})
	done := make(chan struct{})
	go func() { p.Handle(srv); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Handle hung on a silent client (no read deadline)")
	}
	_ = cli.Close()
}

func TestStatusForwardsToRunningBackend(t *testing.T) {
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		bc, err := backend.Accept()
		if err != nil {
			return
		}
		defer bc.Close()
		_, _, _ = protocol.ReadPacket(bc) // consume replayed handshake
		// The client already wrote its Status Request packet before the proxy
		// even dialed the backend, so splice() forwards it right behind the
		// handshake. Drain it here too — otherwise it can still be in flight
		// (unread) when this goroutine returns and closes bc, and closing a
		// TCP conn with unread data queues an RST instead of a graceful FIN,
		// which can race the in-flight "REAL-STATUS" write and surface as a
		// client-side EOF (observed ~1/5 under -race before this fix).
		_, _, _ = protocol.ReadPacket(bc) // consume replayed Status Request
		_, _ = bc.Write([]byte("REAL-STATUS"))
	}()

	p := New(Deps{
		Resolve:       func(string) (Target, error) { return Target{ID: "s1", MOTD: "should-not-be-used", MaxPlayers: 20}, nil },
		Ensure:        func(string) (string, error) { t.Fatal("status must not wake"); return "", nil },
		Track:         func(string, int) {},
		MOTD:          "Sleeping",
		StatusBackend: func(string) (string, bool) { return backend.Addr().String(), true },
	})

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	go func() { c, _ := front.Accept(); p.Handle(c) }()

	client, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.Write(handshake("a.host", 1)) // status
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_, _ = client.Write(req.Bytes())

	buf := make([]byte, len("REAL-STATUS"))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(client, buf); err != nil {
		t.Fatalf("expected forwarded backend status: %v", err)
	}
	if string(buf) != "REAL-STATUS" {
		t.Fatalf("got %q, want REAL-STATUS", buf)
	}
}

func TestStatusFallsBackToSyntheticWhenBackendDown(t *testing.T) {
	p := New(Deps{
		Resolve:       func(string) (Target, error) { return Target{ID: "s1", MOTD: "My server", MaxPlayers: 7}, nil },
		Ensure:        func(string) (string, error) { return "", nil },
		Track:         func(string, int) {},
		MOTD:          "Sleeping — join to wake",
		StatusBackend: func(string) (string, bool) { return "127.0.0.1:1", true }, // unreachable
		DialTimeout:   200 * time.Millisecond,
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)

	_, _ = client.Write(handshake("a.host", 1))
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_, _ = client.Write(req.Bytes())

	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatalf("expected synthetic fallback status: %v", err)
	}
	if !bytes.Contains(body, []byte(`My server\n§7Sleeping — join to wake`)) {
		t.Fatalf("synthetic fallback missing sleep line: %s", body)
	}
}

func TestStatusShowsPerServerMotdWithSleepLine(t *testing.T) {
	p := New(Deps{
		Resolve: func(host string) (Target, error) { return Target{ID: "s1", MOTD: "My cool server", MaxPlayers: 7}, nil },
		Ensure:  func(id string) (string, error) { return "", nil },
		Track:   func(id string, d int) {},
		MOTD:    "Sleeping — join to wake",
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)

	if _, err := client.Write(handshake("a.host", 1)); err != nil {
		t.Fatal(err)
	}
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_, _ = client.Write(req.Bytes())

	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	// owner's line + grey sleep line in one description (JSON-escaped \n)
	if !bytes.Contains(body, []byte(`My cool server\n§7Sleeping — join to wake`)) {
		t.Fatalf("per-server motd + sleep line not in response: %s", body)
	}
	// the handshake helper sends protocol 765 — the response must echo it
	if !bytes.Contains(body, []byte(`"protocol":765`)) {
		t.Fatalf("client protocol not echoed by proxy: %s", body)
	}
	// the resolved server's max-players (7) must surface in the sleeping ping
	if !bytes.Contains(body, []byte(`"max":7`)) {
		t.Fatalf("resolved max-players not in response: %s", body)
	}
}

func TestStatusSleepLineCarriesBrandSuffix(t *testing.T) {
	p := New(Deps{
		Resolve: func(host string) (Target, error) { return Target{ID: "s1", MOTD: "My cool server", MaxPlayers: 7}, nil },
		Ensure:  func(id string) (string, error) { return "", nil },
		Track:   func(id string, d int) {},
		MOTD:    "Sleeping — join to wake",
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)

	if _, err := client.Write(handshake("a.host", 1)); err != nil {
		t.Fatal(err)
	}
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_, _ = client.Write(req.Bytes())

	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	// owner line first, then grey sleep line with the brand suffix appended
	if !bytes.Contains(body, []byte(`My cool server\n§7Sleeping — join to wake · truetick.gg`)) {
		t.Fatalf("brand suffix missing from sleep line: %s", body)
	}
}

func TestStatusSleepLineBrandSuffixNoOwnerMotd(t *testing.T) {
	p := New(Deps{
		Resolve: func(host string) (Target, error) { return Target{ID: "s1", MaxPlayers: 7}, nil },
		Ensure:  func(id string) (string, error) { return "", nil },
		Track:   func(id string, d int) {},
		MOTD:    "Sleeping — join to wake",
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 1))
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_, _ = client.Write(req.Bytes())
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`Sleeping — join to wake · truetick.gg`)) {
		t.Fatalf("brand suffix missing (no owner motd): %s", body)
	}
}

// sleepPing runs one status ping against a proxy resolving to t and returns
// the decoded status JSON.
func sleepPing(t *testing.T, target Target) map[string]any {
	t.Helper()
	p := New(Deps{
		Resolve: func(string) (Target, error) { return target, nil },
		Ensure:  func(string) (string, error) { return "", nil },
		Track:   func(string, int) {},
		MOTD:    "Sleeping — join to wake",
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 1))
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_, _ = client.Write(req.Bytes())
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(body)
	_, _, _ = protocol.ReadVarInt(r)
	js, err := protocol.ReadString(r)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		t.Fatalf("not JSON: %v: %s", err, js)
	}
	return doc
}

func descOf(doc map[string]any) string {
	return doc["description"].(map[string]any)["text"].(string)
}

func sampleOf(t *testing.T, doc map[string]any) []string {
	t.Helper()
	raw, ok := doc["players"].(map[string]any)["sample"].([]any)
	if !ok {
		t.Fatalf("players.sample missing: %v", doc["players"])
	}
	var out []string
	for _, e := range raw {
		out = append(out, e.(map[string]any)["name"].(string))
	}
	return out
}

func TestStatusTwoLineMotdStaysWholeAsleep(t *testing.T) {
	doc := sleepPing(t, Target{ID: "s1", MOTD: `Line one\nLine two`, MaxPlayers: 7})
	if got := descOf(doc); got != "Line one\nLine two" {
		t.Fatalf("description = %q, want both owner lines", got)
	}
	if s := sampleOf(t, doc); len(s) != 1 || s[0] != "§7Sleeping — join to wake · truetick.gg" {
		t.Fatalf("sleep hint must ride in the tooltip, sample = %q", s)
	}
}

func TestStatusOneLineMotdKeepsSleepLineAndTooltip(t *testing.T) {
	doc := sleepPing(t, Target{ID: "s1", MOTD: "Solo", MaxPlayers: 7})
	if got := descOf(doc); got != "Solo\n§7Sleeping — join to wake · truetick.gg" {
		t.Fatalf("description = %q", got)
	}
	if s := sampleOf(t, doc); len(s) != 1 {
		t.Fatalf("sample = %q", s)
	}
}

func TestStatusWakeBlockedTooltipSaysAutoWakeOff(t *testing.T) {
	doc := sleepPing(t, Target{ID: "s1", MOTD: `a\nb`, MaxPlayers: 7, WakeBlocked: true})
	if s := sampleOf(t, doc); len(s) != 1 || !bytes.Contains([]byte(s[0]), []byte("auto-wake off")) {
		t.Fatalf("wake-off tooltip = %q", s)
	}
}

func TestStatusCarriesFaviconWhenAsleep(t *testing.T) {
	icon := []byte{0x89, 'P', 'N', 'G', 9, 9}
	doc := sleepPing(t, Target{ID: "s1", MaxPlayers: 7, FaviconPNG: icon})
	fav, _ := doc["favicon"].(string)
	if fav != "data:image/png;base64,iVBORwkJ" {
		t.Fatalf("favicon = %q", fav)
	}
}

func TestStatusNoFaviconWithoutBytes(t *testing.T) {
	doc := sleepPing(t, Target{ID: "s1", MaxPlayers: 7})
	if _, ok := doc["favicon"]; ok {
		t.Fatal("no icon bytes must mean no favicon key")
	}
}

func TestStatusSleepLineBrandSuffixIdempotent(t *testing.T) {
	p := New(Deps{
		Resolve: func(host string) (Target, error) { return Target{ID: "s1", MaxPlayers: 7}, nil },
		Ensure:  func(id string) (string, error) { return "", nil },
		Track:   func(id string, d int) {},
		MOTD:    "Sleeping — join to wake · truetick.gg", // the config already carries the brand
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 1))
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_, _ = client.Write(req.Bytes())
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(body)
	_, _, _ = protocol.ReadVarInt(r)
	js, _ := protocol.ReadString(r)
	var doc map[string]any
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count([]byte(descOf(doc)), []byte("truetick.gg")); n != 1 {
		t.Fatalf("brand suffix duplicated in the description (%d): %s", n, js)
	}
}

// TestWakeHoldTimeoutDefault pins the documented default (Deps.WakeHoldTimeout
// doc comment + New()'s zero-value fallback): a joining player on a sleeping
// server is held for 20s before the honest "still waking" disconnect, kept
// below the vanilla client's own ~30s opaque timeout so the message arrives.
func TestWakeHoldTimeoutDefault(t *testing.T) {
	if got := New(Deps{}).d.WakeHoldTimeout; got != 20*time.Second {
		t.Fatalf("WakeHoldTimeout default = %v, want 20s", got)
	}
}

// --- StartLimbo gate tests ---

func TestLimboTakeoverSkipsHold(t *testing.T) {
	started := make(chan struct{})
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", LimboOK: true}, nil },
		Ensure:  func(string) (string, error) { time.Sleep(time.Hour); return "", nil },
		Track:   func(string, int) {},
		StartLimbo: func(conn net.Conn, hs *protocol.Handshake, tg Target, res <-chan EnsureResult, ip string) bool {
			close(started)
			return true // block-free fake: claims the conn and returns
		},
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("eligible login must be handed to StartLimbo")
	}
}

func TestLimboDeclinedFallsBackToHold(t *testing.T) {
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", LimboOK: true}, nil },
		Ensure:  func(string) (string, error) { return "", lifecycle.ErrStartFailedLatched },
		Track:   func(string, int) {},
		StartLimbo: func(net.Conn, *protocol.Handshake, Target, <-chan EnsureResult, string) bool {
			return false
		},
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host", 2))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte("This server failed to start.")) {
		t.Fatalf("declined limbo must fall through to hold path: %s", body)
	}
}

func TestLimboNotOfferedWhenRunning(t *testing.T) {
	// StatusBackend says running → straight splice path, StartLimbo untouched.
	called := false
	p := New(Deps{
		Resolve:       func(string) (Target, error) { return Target{ID: "s1", LimboOK: true}, nil },
		Ensure:        func(string) (string, error) { return "127.0.0.1:1", nil },
		Track:         func(string, int) {},
		StatusBackend: func(string) (string, bool) { return "127.0.0.1:1", true },
		StartLimbo: func(net.Conn, *protocol.Handshake, Target, <-chan EnsureResult, string) bool {
			called = true
			return true
		},
	})
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() { p.Handle(server); close(done) }()
	_, _ = client.Write(handshake("a.host", 2))
	<-done
	if called {
		t.Fatal("running server must never enter limbo")
	}
}

func TestLimboNotOfferedForModdedHandshake(t *testing.T) {
	// handshake with FML NUL-tail → AddressExtra != "" → hold path.
	called := false
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", LimboOK: true}, nil },
		Ensure:  func(string) (string, error) { return "", lifecycle.ErrStartCoolingDown },
		Track:   func(string, int) {},
		StartLimbo: func(net.Conn, *protocol.Handshake, Target, <-chan EnsureResult, string) bool {
			called = true
			return true
		},
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host\x00FML3\x00", 2))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, _ = protocol.ReadPacket(client)
	if called {
		t.Fatal("modded handshake must not enter limbo")
	}
}

// TestLimboOfferedToModdedHandshakeWhenAllowed is the other half of
// TestLimboNotOfferedForModdedHandshake: with limbo.allowModdedClients on, a
// Forge/NeoForge join (FML tail in the handshake address) IS handed to the
// limbo. The exclusion was an assumption — the limbo speaks plain vanilla and
// modern Forge joins vanilla servers — and this flag exists so a live client can
// settle it. Live QA 2026-07-14: the founder's Forge 1.21.11 client hit the hold
// path and the "rejoin shortly" kick, which is what the default still does.
func TestLimboOfferedToModdedHandshakeWhenAllowed(t *testing.T) {
	started := make(chan struct{})
	p := New(Deps{
		Resolve:          func(string) (Target, error) { return Target{ID: "s1", LimboOK: true}, nil },
		Ensure:           func(string) (string, error) { time.Sleep(time.Hour); return "", nil },
		Track:            func(string, int) {},
		LimboAllowModded: true,
		StartLimbo: func(conn net.Conn, hs *protocol.Handshake, tg Target, res <-chan EnsureResult, ip string) bool {
			if hs.AddressExtra == "" {
				t.Error("expected the FML tail to survive into AddressExtra")
			}
			close(started)
			return true
		},
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	_, _ = client.Write(handshake("a.host\x00FML3\x00", 2))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("with allowModdedClients on, a modded join must be handed to the limbo")
	}
}

// --- HandleFixed (server-networks phase 1b, ADR-0050): network-port listener
// dispatch. The point of the whole phase (verdict S2): a connection accepted
// on a network-port listener must be routed by the LISTENER's fixed server id,
// never by anything the client's own handshake claims — Velocity forwards the
// player's original virtual host verbatim into the handshake it replays here,
// so trusting hs.ServerAddress would let a connection on one server's network
// port reach a completely different server's forwarding-secret handshake path.

// TestHandleFixedIgnoresHandshakeHostnameUsesListenerID is the key test of
// the whole phase: the handshake carries a hostname belonging to some OTHER
// (or entirely nonexistent) server, and HandleFixed must still route strictly
// by the serverID it was called with — never falling back to Resolve.
func TestHandleFixedIgnoresHandshakeHostnameUsesListenerID(t *testing.T) {
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		bc, err := backend.Accept()
		if err != nil {
			return
		}
		defer bc.Close()
		_, _, _ = protocol.ReadPacket(bc) // consume replayed handshake
		io.Copy(bc, bc)                   // echo
	}()

	var gotEnsureID string
	p := New(Deps{
		Resolve: func(host string) (Target, error) {
			t.Fatalf("HandleFixed must NEVER call Resolve (hostname path); got hostname %q", host)
			return Target{}, ErrNoServer
		},
		ResolveID: func(id string) (Target, error) {
			return Target{ID: id, MaxPlayers: 20}, nil
		},
		Ensure: func(id string) (string, error) {
			gotEnsureID = id
			return backend.Addr().String(), nil
		},
		Track: func(string, int) {},
	})

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	go func() { c, _ := front.Accept(); p.HandleFixed(c, "s-fixed") }()

	client, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	// The handshake deliberately claims a hostname belonging to a DIFFERENT,
	// unrelated server — HandleFixed must ignore it entirely.
	_, _ = client.Write(handshake("stolen-neighbor.host", 2)) // login
	_, _ = client.Write([]byte("ping"))

	buf := make([]byte, 4)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(client, buf); err != nil {
		t.Fatalf("expected echo via fixed target: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("got %q, want ping", buf)
	}
	if gotEnsureID != "s-fixed" {
		t.Fatalf("Ensure called with id %q, want the listener's fixed id \"s-fixed\" (hostname must be ignored)", gotEnsureID)
	}
}

// TestHandleFixedStatusPingForwardsToRunningBackend mirrors
// TestStatusForwardsToRunningBackend but through HandleFixed with a hostile
// hostname in the handshake — status forwarding must still work off the fixed
// id, and must not wake.
func TestHandleFixedStatusPingForwardsToRunningBackend(t *testing.T) {
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		bc, err := backend.Accept()
		if err != nil {
			return
		}
		defer bc.Close()
		_, _, _ = protocol.ReadPacket(bc) // replayed handshake
		_, _, _ = protocol.ReadPacket(bc) // replayed Status Request
		_, _ = bc.Write([]byte("REAL-STATUS"))
	}()

	p := New(Deps{
		Resolve: func(host string) (Target, error) {
			t.Fatalf("HandleFixed must never call Resolve, got hostname %q", host)
			return Target{}, ErrNoServer
		},
		ResolveID: func(id string) (Target, error) {
			return Target{ID: id, MOTD: "should-not-be-used", MaxPlayers: 20}, nil
		},
		Ensure:        func(string) (string, error) { t.Fatal("status must not wake"); return "", nil },
		Track:         func(string, int) {},
		MOTD:          "Sleeping",
		StatusBackend: func(string) (string, bool) { return backend.Addr().String(), true },
	})

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	go func() { c, _ := front.Accept(); p.HandleFixed(c, "s-fixed") }()

	client, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.Write(handshake("stolen-neighbor.host", 1)) // status
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_, _ = client.Write(req.Bytes())

	buf := make([]byte, len("REAL-STATUS"))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(client, buf); err != nil {
		t.Fatalf("expected forwarded backend status: %v", err)
	}
	if string(buf) != "REAL-STATUS" {
		t.Fatalf("got %q, want REAL-STATUS", buf)
	}
}

// TestHandleFixedWakeBlockedDeniesWithHonestText: ResolveID reports
// WakeBlocked (owner turned wake-on-join off) — HandleFixed must send the
// same honest deny text as the hostname path and never call Ensure.
func TestHandleFixedWakeBlockedDeniesWithHonestText(t *testing.T) {
	woke := false
	p := New(Deps{
		ResolveID: func(id string) (Target, error) {
			return Target{ID: id, MaxPlayers: 20, WakeBlocked: true}, nil
		},
		Ensure: func(string) (string, error) { woke = true; return "", nil },
		Track:  func(string, int) {},
		MOTD:   "Sleeping",
	})
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() { p.HandleFixed(server, "s-fixed"); close(done) }()
	if _, err := client.Write(handshake("stolen-neighbor.host", 2)); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatalf("expected a login disconnect: %v", err)
	}
	if !bytes.Contains(body, []byte("auto-wake is off")) {
		t.Fatalf("disconnect must carry the honest manual-start text, got %q", body)
	}
	_ = client.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Write(loginStart("steve")); err != nil {
		t.Fatalf("proxy closed without draining Login Start: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("HandleFixed did not return after the wake-off kick")
	}
	if woke {
		t.Fatal("wake-off join must NOT call Ensure")
	}
}

// TestHandleFixedForwardsSecretToLimbo proves the server-networks phase 1c
// wiring: a forwarded Target's ForwardingSecret (set by ResolveID on the
// network-port path — cmd/controlplane's resolveID/targetFromResolveResponse,
// Task 2) survives unmodified all the way to the Target StartLimbo receives.
// serve() (shared by Handle and HandleFixed) passes t straight through to
// StartLimbo with no copying/stripping in between, so this pins that the
// HandleFixed → serve → StartLimbo(…, t, …) chain — which limbo.Engine.Start
// stores on session.t and loginPhase reads via len(s.t.ForwardingSecret) > 0
// (Task 3) — never drops the secret on the port-routed path. Ensure blocks
// forever so the wake never resolves and StartLimbo is the only way this test
// can complete; a lost secret would still make it here (limbo has no OTHER
// gate on ForwardingSecret) but with gotSecret nil/empty, which the assertion
// below catches.
func TestHandleFixedForwardsSecretToLimbo(t *testing.T) {
	secret := []byte("test-forwarding-secret-32-bytes")
	var gotSecret []byte
	var gotID string
	captured := make(chan struct{})
	p := New(Deps{
		ResolveID: func(id string) (Target, error) {
			return Target{ID: id, LimboOK: true, ForwardingSecret: secret}, nil
		},
		Ensure: func(string) (string, error) { time.Sleep(time.Hour); return "", nil }, // never resolves in time
		Track:  func(string, int) {},
		StartLimbo: func(conn net.Conn, hs *protocol.Handshake, tg Target, res <-chan EnsureResult, ip string) bool {
			gotSecret = tg.ForwardingSecret
			gotID = tg.ID
			close(captured)
			return true // block-free fake: claims the conn and returns
		},
	})
	client, server := net.Pipe()
	defer client.Close()
	go func() { p.HandleFixed(server, "s-fixed") }()
	// Hostile hostname, same as the other HandleFixed tests: proves the secret
	// reaches limbo via the LISTENER's fixed id, not anything the client claims.
	_, _ = client.Write(handshake("stolen-neighbor.host", 2))
	select {
	case <-captured:
	case <-time.After(2 * time.Second):
		t.Fatal("eligible forwarded join on the network-port path must be handed to StartLimbo")
	}
	if gotID != "s-fixed" {
		t.Fatalf("StartLimbo got Target.ID %q, want the listener's fixed id \"s-fixed\"", gotID)
	}
	if !bytes.Equal(gotSecret, secret) {
		t.Fatalf("StartLimbo got Target.ForwardingSecret = %x, want %x (secret lost between ResolveID and limbo.Start)", gotSecret, secret)
	}
}

// TestHandleFixedColdWakeStillThrottled proves AllowWake (denial-of-wallet
// protection, Global Constraints of the server-networks phase 1b plan: a
// sibling container reachable on docker0 must not be able to freely cold-wake
// a neighbor's server through its network port) is still consulted on the
// HandleFixed path exactly like the hostname path.
func TestHandleFixedColdWakeStillThrottled(t *testing.T) {
	ensured := false
	p := New(Deps{
		ResolveID: func(id string) (Target, error) { return Target{ID: id, MaxPlayers: 20}, nil },
		Ensure:    func(string) (string, error) { ensured = true; return "", nil },
		Track:     func(string, int) {},
		AllowWake: func(string) bool { return false }, // over the limit
	})
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() { p.HandleFixed(server, "s-fixed"); close(done) }()
	_, _ = client.Write(handshake("stolen-neighbor.host", 2)) // login
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("HandleFixed did not return on a throttled wake")
	}
	if ensured {
		t.Fatal("a throttled cold wake must not call Ensure, even via HandleFixed")
	}
}

// --- B19: an unroutable join or ping is answered, never silently closed ---
//
// A bare close reads to the player as "Can't connect to server" (list) or
// "Connection lost" (join) — indistinguishable from the host being down, so
// a typo, a join by IP and our own lookup failing all looked the same.

// kickText decodes a login-state Disconnect body (packet id + JSON chat
// component) into its text.
func kickText(t *testing.T, body []byte) string {
	t.Helper()
	r := bytes.NewReader(body)
	if id, _, err := protocol.ReadVarInt(r); err != nil || id != 0x00 {
		t.Fatalf("not a login Disconnect (id=%d err=%v): %q", id, err, body)
	}
	js, err := protocol.ReadString(r)
	if err != nil {
		t.Fatalf("disconnect reason: %v", err)
	}
	var doc struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		t.Fatalf("disconnect reason not JSON: %v: %s", err, js)
	}
	return doc.Text
}

// loginRefusal joins host through handle the way a real client does and
// returns the Disconnect's text. It sends the Login Start a real client
// queues behind its handshake after reading the kick (net.Pipe is
// unbuffered): a refusal that closed without draining it — an RST on a real
// socket, which hides the message — fails the write.
func loginRefusal(t *testing.T, handle func(net.Conn), host string) string {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() { handle(server); close(done) }()
	if _, err := client.Write(handshake(host, 2)); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatalf("join to %q: expected a login Disconnect, got %v", host, err)
	}
	_ = client.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Write(loginStart("steve")); err != nil {
		t.Fatalf("join to %q: proxy closed without draining Login Start: %v", host, err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("join to %q: handler did not return after the refusal", host)
	}
	return kickText(t, body)
}

// pingRefusal pings host through handle and returns the status description.
func pingRefusal(t *testing.T, handle func(net.Conn), host string) string {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	go handle(server)
	if _, err := client.Write(handshake(host, 1)); err != nil {
		t.Fatal(err)
	}
	var req bytes.Buffer
	_ = protocol.WriteVarInt(&req, 1)
	_ = protocol.WriteVarInt(&req, 0)
	_ = client.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Write(req.Bytes()); err != nil {
		t.Fatalf("ping to %q: status request never read: %v", host, err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatalf("ping to %q: expected a status response, got %v", host, err)
	}
	r := bytes.NewReader(body)
	_, _, _ = protocol.ReadVarInt(r)
	js, err := protocol.ReadString(r)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		t.Fatalf("not JSON: %v: %s", err, js)
	}
	return descOf(doc)
}

// noWake is an Ensure that records a call instead of failing from the
// proxy's goroutine (t.Fatal must run on the test goroutine).
func noWake(called chan<- string) func(string) (string, error) {
	return func(id string) (string, error) {
		select {
		case called <- id:
		default:
		}
		return "", nil
	}
}

// TestUnknownHostGetsStatusAndDisconnect: an address nothing routes to — a
// typo, a deleted server, or a private network member (registry.Resolve
// answers for a private backend exactly like a missing one, so the edge sees
// the same ErrNoServer and the reply cannot enumerate private hosts) — is
// answered in the state the client asked for.
func TestUnknownHostGetsStatusAndDisconnect(t *testing.T) {
	const want = "No truetick.gg server found at this address. Check the address and try again."
	woke := make(chan string, 1)
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{}, ErrNoServer },
		Ensure:  noWake(woke),
		Track:   func(string, int) {},
	})
	if got := pingRefusal(t, p.Handle, "cedarffa.truetick.gg"); got != want {
		t.Fatalf("status description = %q, want %q", got, want)
	}
	if got := loginRefusal(t, p.Handle, "cedarffa.truetick.gg"); got != want {
		t.Fatalf("login kick = %q, want %q", got, want)
	}
	select {
	case id := <-woke:
		t.Fatalf("an unknown host must not wake anything, woke %q", id)
	default:
	}
}

// A bare IP routes nowhere on the hostname port — every server on a node
// shares its IP — so the player is told to use the name instead.
func TestIPJoinGetsAddressHint(t *testing.T) {
	const want = "Join with the server's address (like yourserver.truetick.gg), not an IP address."
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{}, ErrNoServer },
		Ensure:  func(string) (string, error) { return "", nil },
		Track:   func(string, int) {},
	})
	for _, ip := range []string{"198.51.100.2", "2001:db8::1"} {
		if got := pingRefusal(t, p.Handle, ip); got != want {
			t.Fatalf("status description for %s = %q, want %q", ip, got, want)
		}
		if got := loginRefusal(t, p.Handle, ip); got != want {
			t.Fatalf("login kick for %s = %q, want %q", ip, got, want)
		}
	}
}

// Our own lookup failing (the node's EdgeService unreachable, e.g. mid-deploy)
// must not tell the player the server doesn't exist — it may well exist.
func TestResolveFailureGetsUnreachableText(t *testing.T) {
	const want = "truetick.gg can't reach this server right now. Try again shortly."
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{}, errors.New("rpc error: code = Unavailable") },
		Ensure:  func(string) (string, error) { return "", nil },
		Track:   func(string, int) {},
	})
	if got := pingRefusal(t, p.Handle, "oaksmp.truetick.gg"); got != want {
		t.Fatalf("status description = %q, want %q", got, want)
	}
	if got := loginRefusal(t, p.Handle, "oaksmp.truetick.gg"); got != want {
		t.Fatalf("login kick = %q, want %q", got, want)
	}
}

// wake-02: a join through an SRV record sends the FQDN form of the target,
// trailing dot included, in whatever case the record was written. The edge
// must look up the routing host, not the raw address.
func TestSRVJoinResolvesTheRoutingHost(t *testing.T) {
	asked := make(chan string, 1)
	p := New(Deps{
		Resolve: func(h string) (Target, error) {
			asked <- h
			return Target{}, ErrNoServer
		},
		Ensure: func(string) (string, error) { return "", nil },
		Track:  func(string, int) {},
	})
	_ = loginRefusal(t, p.Handle, "Oaksmp.truetick.gg.")
	if got := <-asked; got != "oaksmp.truetick.gg" {
		t.Fatalf("Resolve asked for %q, want %q", got, "oaksmp.truetick.gg")
	}
}

// The network-port path answers too: its client is a Velocity proxy, which
// shows the backend's kick reason to the player.
func TestHandleFixedResolveMissGetsText(t *testing.T) {
	gone := New(Deps{
		ResolveID: func(string) (Target, error) { return Target{}, ErrNoServer },
		Ensure:    func(string) (string, error) { return "", nil },
		Track:     func(string, int) {},
	})
	fixedGone := func(c net.Conn) { gone.HandleFixed(c, "s-gone") }
	if got, want := loginRefusal(t, fixedGone, "stolen-neighbor.host"), "No truetick.gg server found at this address. Check the address and try again."; got != want {
		t.Fatalf("deleted server kick = %q, want %q", got, want)
	}
	down := New(Deps{
		ResolveID: func(string) (Target, error) { return Target{}, errors.New("rpc error: code = Unavailable") },
		Ensure:    func(string) (string, error) { return "", nil },
		Track:     func(string, int) {},
	})
	fixedDown := func(c net.Conn) { down.HandleFixed(c, "s-fixed") }
	if got, want := loginRefusal(t, fixedDown, "stolen-neighbor.host"), "truetick.gg can't reach this server right now. Try again shortly."; got != want {
		t.Fatalf("lookup failure kick = %q, want %q", got, want)
	}
}

// wake-08: Ensure said the server is up, but its port refused the connection
// (it crashed or stopped moments ago, or is mid-restart). The proxy used to
// log and close; the player saw a bare "Connection lost".
func TestDialFailureKicksWithText(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := ln.Addr().String()
	_ = ln.Close() // nothing listens there any more: dial is refused
	p := New(Deps{
		Resolve:     func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:      func(string) (string, error) { return dead, nil },
		Track:       func(string, int) {},
		DialTimeout: 500 * time.Millisecond,
	})
	if got, want := loginRefusal(t, p.Handle, "a.host"), "This server didn't answer. Try again shortly."; got != want {
		t.Fatalf("dial-failure kick = %q, want %q", got, want)
	}
}

// wake-08: a join refused by the per-IP cold-wake limit used to be dropped
// with no text at all — to a player behind a shared (CGNAT) address that is
// indistinguishable from the host being down.
func TestColdWakeThrottledKicksWithText(t *testing.T) {
	woke := make(chan string, 1)
	p := New(Deps{
		Resolve:   func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure:    noWake(woke),
		Track:     func(string, int) {},
		AllowWake: func(string) bool { return false }, // over the limit
	})
	if got, want := loginRefusal(t, p.Handle, "a.host"), "Too many joins to sleeping servers from your IP address recently. Try again later."; got != want {
		t.Fatalf("throttle kick = %q, want %q", got, want)
	}
	select {
	case id := <-woke:
		t.Fatalf("a throttled cold wake must not call Ensure, woke %q", id)
	default:
	}
}

// On a network port the address the cold-wake limiter counts is the proxy
// that dialed the port — the network's Velocity, or the owner's own proxy on
// an external backend port — never the player's: the port is not where
// players connect. "From your IP address" would pin every other player's
// joins through that proxy on the one who got the kick.
func TestHandleFixedThrottleKickNamesTheProxy(t *testing.T) {
	woke := make(chan string, 1)
	p := New(Deps{
		ResolveID: func(id string) (Target, error) { return Target{ID: id, MaxPlayers: 20}, nil },
		Ensure:    noWake(woke),
		Track:     func(string, int) {},
		AllowWake: func(string) bool { return false }, // the proxy's address is over the limit
	})
	fixed := func(c net.Conn) { p.HandleFixed(c, "s-fixed") }
	got := loginRefusal(t, fixed, "stolen-neighbor.host")
	if want := "Too many joins to sleeping servers came through this network's proxy recently. Try again later."; got != want {
		t.Fatalf("network-port throttle kick = %q, want %q", got, want)
	}
	if bytes.Contains(bytes.ToLower([]byte(got)), []byte("your ip")) {
		t.Fatalf("network-port throttle kick %q blames the player's IP; the limiter counted the proxy's", got)
	}
	select {
	case id := <-woke:
		t.Fatalf("a throttled cold wake must not call Ensure, woke %q", id)
	default:
	}
}

// wake-04 (verifier's corrected recommendation): every rejoin while a server
// was still waking spent the joiner's per-IP cold-wake budget, although it
// starts no new wake — this edge is already waking that server, and the join
// rides that wake (one Ensure for all of them, see
// TestJoinsDuringAWakeShareOneEnsure). A modded server that boots for
// minutes, rejoined after each 20-second hold kick, could burn through the
// budget of a whole group of friends behind one shared address.
func TestInFlightEnsureDoesNotSpendLimit(t *testing.T) {
	var allowCalls atomic.Int32
	ensured := make(chan string, 8)
	tracked := make(chan string, 8)
	release := make(chan struct{})
	p := New(Deps{
		Resolve: func(h string) (Target, error) {
			if h == "b.host" {
				return Target{ID: "s2", MaxPlayers: 20}, nil
			}
			return Target{ID: "s1", MaxPlayers: 20}, nil
		},
		Ensure: func(id string) (string, error) {
			ensured <- id
			<-release // still booting while the other joins arrive
			return "", lifecycle.ErrStartCoolingDown
		},
		// Track(+1) comes right after the cold-wake decision: the sync
		// point for a join that calls no Ensure of its own.
		Track: func(id string, d int) {
			if d > 0 {
				tracked <- id
			}
		},
		AllowWake:       func(string) bool { allowCalls.Add(1); return true },
		WakeHoldTimeout: 10 * time.Second,
	})
	defer close(release)

	join := func(host string) {
		client, server := net.Pipe()
		t.Cleanup(func() { _ = client.Close() })
		go p.Handle(server)
		if _, err := client.Write(handshake(host, 2)); err != nil {
			t.Fatal(err)
		}
	}
	waitEnsure := func(want string) {
		t.Helper()
		select {
		case id := <-ensured:
			if id != want {
				t.Fatalf("Ensure(%q), want Ensure(%q)", id, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no Ensure call for %s", want)
		}
	}

	waitTracked := func(want string) {
		t.Helper()
		select {
		case id := <-tracked:
			if id != want {
				t.Fatalf("Track(%q, +1), want Track(%q, +1)", id, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("a join to %s never got past the cold-wake decision", want)
		}
	}

	join("a.host") // cold wake of s1: spends one unit
	waitEnsure("s1")
	waitTracked("s1")
	join("a.host") // s1 already waking on this edge: free, and it rides that Ensure
	waitTracked("s1")
	if n := allowCalls.Load(); n != 1 {
		t.Fatalf("AllowWake consulted %d times, want 1: a join to a server this edge is already waking must not spend the budget", n)
	}
	join("b.host") // a different sleeping server: spends one unit
	waitEnsure("s2")
	if n := allowCalls.Load(); n != 2 {
		t.Fatalf("AllowWake consulted %d times, want 2: the exemption is per server, not per IP", n)
	}
}

// wake-04, fix round 1: the exemption above is free only if the joins it lets
// through cost nothing. Each used to start its own Ensure — an EnsureRunning
// RPC the node parks on the server's start lock for the whole boot (up to
// StartTimeoutModded), outliving the 20-second hold that freed the joiner's
// connection slot — so one budget unit could park an RPC on the edge and a
// goroutine on the node per join. Joins to a server this proxy is already
// waking now ride the Ensure in flight: one call, and its result reaches
// every one of them.
func TestJoinsDuringAWakeShareOneEnsure(t *testing.T) {
	const joins = 5
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	tracked := make(chan struct{}, joins)
	release := make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	defer finish()
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure: func(string) (string, error) {
			calls.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			<-release // still booting while the other joins arrive
			return "", lifecycle.ErrStartCoolingDown
		},
		Track: func(_ string, d int) {
			if d > 0 {
				tracked <- struct{}{}
			}
		},
		AllowWake:       func(string) bool { return true },
		WakeHoldTimeout: 10 * time.Second,
	})
	within := func(ch <-chan struct{}, failure string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal(failure)
		}
	}

	type kick struct {
		body []byte
		err  error
	}
	kicks := make(chan kick, joins)
	for i := 0; i < joins; i++ {
		client, server := net.Pipe()
		t.Cleanup(func() { _ = client.Close() })
		go p.Handle(server)
		if _, err := client.Write(handshake("a.host", 2)); err != nil {
			t.Fatal(err)
		}
		within(tracked, "a join never got past the cold-wake decision")
		if i == 0 {
			within(started, "the first join started no wake")
		}
		go func() { // already reading when the result lands
			_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, body, err := protocol.ReadPacket(client)
			kicks <- kick{body, err}
		}()
	}
	finish() // the one wake is refused: every joiner must hear why

	want := WakeDenyMessage(lifecycle.ErrStartCoolingDown)
	for i := 0; i < joins; i++ {
		select {
		case k := <-kicks:
			if k.err != nil {
				t.Fatalf("a joiner never got the wake's result: %v", k.err)
			}
			if got := kickText(t, k.body); got != want {
				t.Fatalf("joiner's kick = %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d joiners got the wake's result", i, joins)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("Ensure called %d times for %d joins during one wake, want 1", n, joins)
	}
}

// A join the hold timeout released is taken off the wake it rode, so the wake
// only ever holds joins that still wait — at most one per connection slot,
// however many come and go during one long boot — and nothing is left behind
// per released join to wait the boot out.
func TestReleasedJoinsLeaveTheWake(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	defer close(release)
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure: func(string) (string, error) {
			calls.Add(1)
			<-release // a boot longer than every hold below
			return "", lifecycle.ErrStartCoolingDown
		},
		Track:           func(string, int) {},
		WakeHoldTimeout: 50 * time.Millisecond,
	})
	for i := 0; i < 3; i++ {
		if got := loginRefusal(t, p.Handle, "a.host"); got != SlowWakeMsg {
			t.Fatalf("join %d = %q, want the hold kick %q", i+1, got, SlowWakeMsg)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("Ensure called %d times for 3 joins during one boot, want 1", n)
	}
	p.wakeMu.Lock()
	f := p.waking["s1"]
	var waiting int
	var released bool
	if f != nil {
		waiting, released = len(f.subs), f.released
	}
	p.wakeMu.Unlock()
	if f == nil {
		t.Fatal("the wake is no longer recorded in flight while its Ensure still runs")
	}
	if waiting != 0 {
		t.Fatalf("the wake still holds %d released joins, want 0", waiting)
	}
	if !released {
		t.Fatal("the wake does not know a player was released, so its outcome would go unlogged")
	}
}

// A limbo session that ends before the wake does leaves its res-drain parked
// on the result channel. Leaving the wake closes that channel, so the drain
// ends at once instead of living as long as the boot.
func TestLeavingAWakeLetsTheLimboDrainGo(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	drained := make(chan bool, 1)
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", LimboOK: true}, nil },
		Ensure: func(string) (string, error) {
			<-release // still booting after the limbo session is over
			return "", lifecycle.ErrStartCoolingDown
		},
		Track: func(string, int) {},
		StartLimbo: func(_ net.Conn, _ *protocol.Handshake, _ Target, res <-chan EnsureResult, _ string) bool {
			go func() { // limbo's res-drain after a session that ended early
				_, got := <-res
				drained <- got
			}()
			return true
		},
	})
	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	if _, err := client.Write(handshake("a.host", 2)); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-drained:
		if got {
			t.Fatal("the drain received a result although the wake is still running")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the limbo drain still waits on a wake its join has left")
	}
}

// The exemption lasts exactly as long as the wake it rides. Once that Ensure
// has returned, the next join is a cold wake again: counted against the
// joiner's IP and, over the limit, refused with the throttle kick. A flight
// record that outlived its Ensure would exempt the server from the per-IP
// limit for good, and every test above would still pass.
func TestWakeExemptionEndsWithTheEnsure(t *testing.T) {
	var allowCalls atomic.Int32
	var overLimit atomic.Bool
	ensured := make(chan struct{}, 4)
	release := make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	defer finish()
	p := New(Deps{
		Resolve: func(string) (Target, error) { return Target{ID: "s1", MaxPlayers: 20}, nil },
		Ensure: func(string) (string, error) {
			ensured <- struct{}{}
			<-release
			return "", lifecycle.ErrStartCoolingDown
		},
		Track: func(string, int) {},
		AllowWake: func(string) bool {
			allowCalls.Add(1)
			return !overLimit.Load()
		},
		WakeHoldTimeout: 10 * time.Second,
	})

	client, server := net.Pipe()
	defer client.Close()
	go p.Handle(server)
	if _, err := client.Write(handshake("a.host", 2)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ensured:
	case <-time.After(2 * time.Second):
		t.Fatal("the first join started no wake")
	}
	if !p.ensureInFlight("s1") {
		t.Fatal("no wake recorded in flight while its Ensure runs")
	}
	finish() // the wake ends (here: refused)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, body, err := protocol.ReadPacket(client)
	if err != nil {
		t.Fatalf("the first joiner got no kick: %v", err)
	}
	if got, want := kickText(t, body), WakeDenyMessage(lifecycle.ErrStartCoolingDown); got != want {
		t.Fatalf("first joiner's kick = %q, want %q", got, want)
	}
	// A joiner hears the result only after the flight record is gone.
	if p.ensureInFlight("s1") {
		t.Fatal("the wake is still recorded in flight after its Ensure returned")
	}

	overLimit.Store(true) // this IP has used up its cold-wake budget
	if got := loginRefusal(t, p.Handle, "a.host"); got != ColdWakeThrottledMsg {
		t.Fatalf("join after the wake ended = %q, want the throttle kick %q", got, ColdWakeThrottledMsg)
	}
	if n := allowCalls.Load(); n != 2 {
		t.Fatalf("AllowWake consulted %d times, want 2: once the wake is over, a join is a cold wake again", n)
	}
	select {
	case <-ensured:
		t.Fatal("a throttled join started a wake")
	default:
	}
}
