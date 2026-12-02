// Package limbo_test carries the wake-limbo engine's full-session
// integration check (Task E7). Unlike session_test.go/play_test.go/
// limbo_test.go (package limbo, phase-level, net.Pipe, drive the session
// through its own sendPacket/awaitPacket helpers), this file is a SEPARATE,
// independently re-implemented Minecraft client walking a REAL loopback TCP
// connection (net.Listen("tcp","127.0.0.1:0") — never net.Pipe) end to end:
// handshake -> login -> configuration -> play join -> wait loop -> Transfer
// or Disconnect. It is built only from gen.IDs(769) (the generated
// packet-id table) plus internal/protocol's VarInt/String/ReadPacket/
// WritePacket primitives — it does not call session.go's sendPacket, or
// reuse session_test.go's readPacket/writePacket/writeLoginStart helpers.
// The point is catching wire-framing bugs an existing-helper-reusing test
// would paper over: if this client's from-scratch encoding of Login
// Start/Known Packs/keepalive-ack disagrees with what session.go actually
// expects on the wire, or its decoding of Login Success/Registry
// Data/Transfer/Disconnect disagrees with what session.go actually sends,
// this test fails where a same-helpers test could not.
//
// Living in package limbo_test (not limbo) is deliberate on top of that:
// it can only see limbo's exported surface (New/Config/Engine.Start), so
// there is no accidental import of an internal helper undermining the
// independence this test exists to provide.
package limbo_test

import (
	"bytes"
	"net"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/limbo"
	"mchost/internal/limbo/gen"
	"mchost/internal/protocol"
	"mchost/internal/proxy"
)

// e2eProtocol is the one QA-pinned protocol (gen.Supported(769) == true;
// see internal/limbo/gen/gen.go) — the only protocol Engine.Start will
// actually run a session for.
const e2eProtocol = 769

// e2eDeadline bounds every individual client-side read/write and every
// dial, so a hung server side fails this test with a clear timeout instead
// of hanging the suite.
const e2eDeadline = 5 * time.Second

// e2eUpdateTagsID is the configuration-state Update Tags packet id for
// e2eProtocol (769 / MC 1.21.4). gen.PacketIDs does not carry it — the limbo
// never builds one, it replays the captured bytes — so the walker pins it here.
const e2eUpdateTagsID = 0x0D

// e2eUUID is a fixed, arbitrary 16-byte player uuid — deterministic so a
// failure's diff is reproducible instead of depending on a random seed.
var e2eUUID = [16]byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10}

// --- independent wire primitives -------------------------------------
//
// Re-derived from internal/protocol's VarInt/String/ReadPacket/WritePacket
// only — deliberately NOT the session_test.go helpers of the same shape.

// e2eWritePacket frames id/body (protocol.WritePacket's own framing: VarInt
// total-length, VarInt id, body) and puts it on the wire in one call.
func e2eWritePacket(t *testing.T, conn net.Conn, id int, body []byte) {
	t.Helper()
	if err := conn.SetWriteDeadline(time.Now().Add(e2eDeadline)); err != nil {
		t.Fatalf("SetWriteDeadline: %v", err)
	}
	if err := protocol.WritePacket(conn, id, body); err != nil {
		t.Fatalf("WritePacket(id=%#x): %v", id, err)
	}
}

// e2eReadPacket reads one length-prefixed packet and splits its leading
// VarInt id from the remaining payload. protocol.ReadPacket only hands back
// the whole body (id+payload together, matching the wire) — every wire
// reader in this codebase (including session.go's own phases) peels the id
// off manually the same way.
func e2eReadPacket(t *testing.T, conn net.Conn) (id int, payload []byte) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(e2eDeadline)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	_, body, err := protocol.ReadPacket(conn)
	if err != nil {
		t.Fatalf("ReadPacket: %v", err)
	}
	r := bytes.NewReader(body)
	id, _, err = protocol.ReadVarInt(r)
	if err != nil {
		t.Fatalf("ReadVarInt(packet id): %v", err)
	}
	payload = body[len(body)-r.Len():]
	return id, payload
}

// e2eHandshakeBody builds a handshake packet-0x00 body: VarInt protocol,
// String address, u16 port (big-endian, vanilla's own wire order), VarInt
// next-state. This is re-derived directly from what
// internal/protocol.ParseHandshake decodes (packet.go), not copied from any
// existing handshake-building test helper (protocol/packet_test.go,
// proxy_test.go).
func e2eHandshakeBody(t *testing.T, proto int, addr string, port uint16, nextState int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := protocol.WriteVarInt(&b, proto); err != nil {
		t.Fatal(err)
	}
	if err := protocol.WriteString(&b, addr); err != nil {
		t.Fatal(err)
	}
	b.WriteByte(byte(port >> 8))
	b.WriteByte(byte(port))
	if err := protocol.WriteVarInt(&b, nextState); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// e2eLoginStartBody builds the Login Start payload session.go's loginPhase
// expects: a String name followed by 16 raw uuid bytes (no "has uuid"
// boolean — this engine's limbo Login Start is always uuid-present, unlike
// vanilla's optional form; session.go's loginPhase reads the 16 bytes
// unconditionally).
func e2eLoginStartBody(t *testing.T, name string, uuid [16]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := protocol.WriteString(&b, name); err != nil {
		t.Fatal(err)
	}
	b.Write(uuid[:])
	return b.Bytes()
}

// e2eConfig is the wait-loop timing shared by the happy-path and deny
// scenarios: long enough that no keepalive/tick fires during the short walk
// to the outcome packet, so the walker below never has to skip one (it
// still could — see e2eAwaitOutcome — this just keeps those two scenarios'
// packet sequences deterministic and short).
func e2eConfig() limbo.Config {
	return limbo.Config{
		Enabled:        true,
		MaxWait:        time.Minute,
		KeepAliveEvery: time.Minute,
		TickEvery:      time.Minute,
		ReadyPause:     10 * time.Millisecond,
	}
}

// e2eDialAndJoin spins up a fresh loopback TCP listener, hands its accepted
// conn to e.Start once a handshake has been read off it (mirroring
// proxy.Handle's real contract: Engine.Start receives conn with the
// handshake already consumed, Login Start unread — session.go's loginPhase
// doc comment), and independently walks the from-scratch client through
// handshake(769, "srv.test", 25565, intent 2) -> Login Start -> Login
// Success -> Login Ack -> configuration (Select Known Packs -> empty
// response -> N>5 Registry Data packets -> Finish Configuration -> ack) ->
// the exact 8-packet play-join sequence. It returns the still-open client
// conn (positioned right after play-join, ready to read whatever the wait
// loop produces next), the id table used to interpret further reads, and a
// channel that receives Engine.Start's return value once the session ends.
func e2eDialAndJoin(t *testing.T, e *limbo.Engine, res chan proxy.EnsureResult) (conn net.Conn, ids gen.PacketIDs, startDone <-chan bool) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	done := make(chan bool, 1)
	go func() {
		serverConn, err := ln.Accept()
		if err != nil {
			done <- false
			return
		}
		defer serverConn.Close()
		if err := serverConn.SetReadDeadline(time.Now().Add(e2eDeadline)); err != nil {
			t.Errorf("server: SetReadDeadline: %v", err)
			done <- false
			return
		}
		_, hsBody, err := protocol.ReadPacket(serverConn)
		if err != nil {
			t.Errorf("server: read handshake packet: %v", err)
			done <- false
			return
		}
		hs, err := protocol.ParseHandshake(hsBody)
		if err != nil {
			t.Errorf("server: ParseHandshake: %v", err)
			done <- false
			return
		}
		done <- e.Start(serverConn, hs, proxy.Target{ID: "srv1", LimboOK: true}, res, "127.0.0.1")
	}()

	clientConn, err := net.DialTimeout("tcp", ln.Addr().String(), e2eDeadline)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { clientConn.Close() })

	ids, ok := gen.IDs(e2eProtocol)
	if !ok {
		t.Fatalf("gen.IDs(%d): not generated", e2eProtocol)
	}

	// --- handshake ---
	e2eWritePacket(t, clientConn, 0x00, e2eHandshakeBody(t, e2eProtocol, "srv.test", 25565, 2))

	// --- login ---
	e2eWritePacket(t, clientConn, ids.SbLoginStart, e2eLoginStartBody(t, "steve", e2eUUID))
	id, body := e2eReadPacket(t, clientConn)
	if id != ids.LoginSuccess {
		t.Fatalf("login: got id=%#x, want LoginSuccess=%#x", id, ids.LoginSuccess)
	}
	if len(body) < 16 || !bytes.Equal(body[:16], e2eUUID[:]) {
		t.Fatalf("Login Success uuid = % x, want % x", body[:min(len(body), 16)], e2eUUID)
	}
	name, err := protocol.ReadString(bytes.NewReader(body[16:]))
	if err != nil || name != "steve" {
		t.Fatalf("Login Success name = %q, err=%v, want %q", name, err, "steve")
	}
	e2eWritePacket(t, clientConn, ids.SbLoginAck, nil)

	// --- configuration ---
	// The limbo first replays what a real server says before Select Known Packs
	// (server brand, feature flags) — read past those.
	preCount := 0
	for {
		id, _ = e2eReadPacket(t, clientConn)
		if id == ids.CfgSelectKnownPacks {
			break
		}
		preCount++
		if preCount > 8 {
			t.Fatalf("config: no Select Known Packs after %d packets (last id=%#x)", preCount, id)
		}
	}
	if id != ids.CfgSelectKnownPacks {
		t.Fatalf("config: got id=%#x, want CfgSelectKnownPacks=%#x", id, ids.CfgSelectKnownPacks)
	}
	var kp bytes.Buffer
	_ = protocol.WriteVarInt(&kp, 0) // we know zero packs -> respond empty
	e2eWritePacket(t, clientConn, ids.SbCfgKnownPacks, kp.Bytes())

	regCount := 0
	tagPackets := 0
	for {
		id, _ = e2eReadPacket(t, clientConn)
		switch id {
		case ids.CfgRegistryData:
			regCount++
		case e2eUpdateTagsID:
			// Update Tags: the rest of the captured config stream. A client that
			// never gets it cannot finish building its registries — a real 1.21.11
			// client dropped us with "Network Protocol Error" when we skipped it.
			tagPackets++
		case ids.CfgFinish:
			if tagPackets == 0 {
				t.Fatal("config: server never sent Update Tags")
			}
			goto configDone
		default:
			t.Fatalf("config: unexpected packet id=%#x while waiting for Finish Configuration", id)
		}
	}
configDone:
	if regCount <= 5 {
		t.Fatalf("registry data packet count = %d, want > 5", regCount)
	}
	e2eWritePacket(t, clientConn, ids.SbCfgFinishAck, nil)

	// --- play join: exact 8-packet sequence, order asserted ---
	wantJoin := []struct {
		name string
		id   int
	}{
		{"PlayLogin", ids.PlayLogin},
		{"PlayGameEvent", ids.PlayGameEvent},
		{"PlayChunkCenter", ids.PlayChunkCenter},
		{"PlayChunkData", ids.PlayChunkData},
		{"PlaySyncPos", ids.PlaySyncPos},
		{"PlayTitle", ids.PlayTitle},
		{"PlaySubtitle", ids.PlaySubtitle},
		{"PlayBossBar", ids.PlayBossBar},
	}
	for i, want := range wantJoin {
		id, _ = e2eReadPacket(t, clientConn)
		if id != want.id {
			t.Fatalf("play join packet %d: got id=%#x, want %s=%#x", i, id, want.name, want.id)
		}
	}

	return clientConn, ids, done
}

// e2eAwaitOutcome walks packets past the play-join sequence until either a
// Transfer or a Disconnect arrives — the only two ways waitLoop's ready/deny
// paths end a session (the third, maxWait, is also a Disconnect). Along the
// way it skips the decorative wait-loop heartbeat (boss-bar pulse, sound,
// actionbar tick) and answers every keepalive by echoing its 8-byte body
// back on ids.SbPlayKeepAlive — a well-behaved real client would, even
// though session.go's reader goroutine (waitLoop's readErr case) never
// actually checks for an answer, only conn death. Any other packet id is a
// test failure: an unrecognized packet here would mean either this test's
// packet-id table is wrong or the engine sent something undocumented.
func e2eAwaitOutcome(t *testing.T, conn net.Conn, ids gen.PacketIDs) (transferHost string, transferPort int, disconnectBody []byte) {
	t.Helper()
	for {
		id, body := e2eReadPacket(t, conn)
		switch id {
		case ids.PlayKeepAlive:
			e2eWritePacket(t, conn, ids.SbPlayKeepAlive, body)
		case ids.PlayBossBar, ids.PlaySound, ids.PlayActionBar:
			// decorative wait-loop heartbeat, not an outcome -- keep reading.
		case ids.PlayTransfer:
			r := bytes.NewReader(body)
			host, err := protocol.ReadString(r)
			if err != nil {
				t.Fatalf("Transfer: ReadString host: %v", err)
			}
			port, _, err := protocol.ReadVarInt(r)
			if err != nil {
				t.Fatalf("Transfer: ReadVarInt port: %v", err)
			}
			return host, port, nil
		case ids.PlayDisconnect:
			return "", 0, body
		default:
			t.Fatalf("wait loop: unexpected packet id=%#x", id)
		}
	}
}

// awaitStart blocks for e's Start return value with a hard bound, so a
// wedged engine fails this test instead of hanging the suite.
func awaitStart(t *testing.T, startDone <-chan bool) bool {
	t.Helper()
	select {
	case got := <-startDone:
		return got
	case <-time.After(e2eDeadline):
		t.Fatal("Engine.Start did not return within the deadline")
		return false
	}
}

// TestE2EHappyPathTransfer is the wake-limbo engine's full-session
// integration check (Task E7, scenario 1): a from-scratch client walks
// handshake -> login -> configuration -> play join over a real loopback TCP
// conn, feeds a successful EnsureResult, and asserts the resulting Transfer
// packet names the original handshake's target (srv.test:25565) and that
// Engine.Start only returns (true) once the whole session has ended.
func TestE2EHappyPathTransfer(t *testing.T) {
	e := limbo.New(e2eConfig())
	res := make(chan proxy.EnsureResult, 1)
	conn, ids, startDone := e2eDialAndJoin(t, e, res)

	res <- proxy.EnsureResult{Addr: "10.0.0.1:40001"}

	host, port, disconnectBody := e2eAwaitOutcome(t, conn, ids)
	if disconnectBody != nil {
		t.Fatalf("got Disconnect on the happy path: %s", disconnectBody)
	}
	if host != "srv.test" || port != 25565 {
		t.Fatalf("Transfer target = %s:%d, want srv.test:25565", host, port)
	}

	if !awaitStart(t, startDone) {
		t.Fatal("Engine.Start must return true after running a full session to Transfer")
	}
}

// TestE2EDenyDisconnect is Task E7 scenario 2: the same from-scratch walk to
// play join, then a failed EnsureResult (lifecycle.ErrFreeGrantExhausted) —
// asserts the resulting play-state Disconnect's NBT text contains
// proxy.WakeDenyMessage's mapping for that error ("Free hours used up for
// this month...", proxy/denytext.go).
func TestE2EDenyDisconnect(t *testing.T) {
	e := limbo.New(e2eConfig())
	res := make(chan proxy.EnsureResult, 1)
	conn, ids, startDone := e2eDialAndJoin(t, e, res)

	res <- proxy.EnsureResult{Err: lifecycle.ErrFreeGrantExhausted}

	_, _, disconnectBody := e2eAwaitOutcome(t, conn, ids)
	if disconnectBody == nil {
		t.Fatal("got Transfer, want a deny Disconnect")
	}
	want := proxy.WakeDenyMessage(lifecycle.ErrFreeGrantExhausted)
	if !bytes.Contains(disconnectBody, []byte(want)) {
		t.Fatalf("Disconnect body = %q, want it to contain %q", disconnectBody, want)
	}

	if !awaitStart(t, startDone) {
		t.Fatal("Engine.Start must return true after running a full session to a deny kick")
	}
}

// TestE2EMaxWaitDisconnect is Task E7 scenario 3: MaxWait is cut down to
// 100ms (with KeepAliveEvery/TickEvery both left at 1s — deliberately larger
// than MaxWait, so neither a keepalive nor an actionbar tick fires before the
// deadline does; this keeps the walk deterministic without the walker having
// to skip one, at the cost of not exercising that skip path here — happy/deny
// above don't exercise it either, for the same reason; e2eAwaitOutcome
// still handles it correctly if a future timing change makes one race in).
// No res is ever sent, so the wait loop must end via cfg.MaxWait — asserts
// the Disconnect's NBT text contains proxy.SlowWakeMsg.
func TestE2EMaxWaitDisconnect(t *testing.T) {
	e := limbo.New(limbo.Config{
		Enabled:        true,
		MaxWait:        100 * time.Millisecond,
		KeepAliveEvery: time.Second,
		TickEvery:      time.Second,
		ReadyPause:     10 * time.Millisecond,
	})
	res := make(chan proxy.EnsureResult, 1)
	conn, ids, startDone := e2eDialAndJoin(t, e, res)

	_, _, disconnectBody := e2eAwaitOutcome(t, conn, ids)
	if disconnectBody == nil {
		t.Fatal("got Transfer, want a maxWait Disconnect")
	}
	if !bytes.Contains(disconnectBody, []byte(proxy.SlowWakeMsg)) {
		t.Fatalf("Disconnect body = %q, want it to contain %q", disconnectBody, proxy.SlowWakeMsg)
	}

	if !awaitStart(t, startDone) {
		t.Fatal("Engine.Start must return true after running a full session to a maxWait kick")
	}

	// res was never consumed by waitLoop -- Engine.Start's own res-drain
	// goroutine owns it now (limbo.go's doc comment); a late send here must
	// not block, mirroring limbo_test.go's TestStartLateResSendNeverBlocks.
	select {
	case res <- proxy.EnsureResult{Addr: "1.2.3.4:1"}:
	case <-time.After(e2eDeadline):
		t.Fatal("late send on res after Start returned blocked")
	}
}

// TestE2EFillsWriteBufferBeyondPreplayDeadline is the Fix 1 regression test
// (final-review fix wave, 2026-07-14, SECURITY/DoS): before this fix, NO
// clientbound write anywhere in the session carried a deadline. A client
// that completes Login Start and Configuration's Known Packs exchange
// honestly, then simply stops reading (e.g. advertising a zero TCP window),
// would block configPhase's raw ~230KB RegistryBlob write forever — holding
// a per-IP session slot, a MaxConns slot, and the woken server's Track(+1)
// open indefinitely, i.e. unbounded metered billing on the victim owner.
//
// This deliberately does NOT use net.Pipe (unlike every other test in this
// package): net.Pipe has no real buffer to fill — every Write blocks on a
// reader rendezvous regardless of size, which would "pass" this test for
// the wrong reason (any write, not specifically the large one, would hang).
// A genuine loopback TCP conn has real OS send/receive buffers that must
// actually fill before a Write blocks, which is the real attack's mechanism
// (TCP flow control, not a synchronous pipe). Both ends' socket buffers are
// explicitly shrunk (SetWriteBuffer/SetReadBuffer) so the ~230KB blob write
// is guaranteed to need more buffered/in-flight bytes than fit, forcing a
// real block once the client stops reading — this was verified against the
// pre-fix code (armReadDeadline set only the read deadline): with the fix
// reverted, this test hangs past its bound (goroutine dump shows the block
// sitting in configPhase's raw s.conn.Write of the registry blob).
func TestE2EFillsWriteBufferBeyondPreplayDeadline(t *testing.T) {
	const preplayDeadline = 200 * time.Millisecond
	e := limbo.New(limbo.Config{
		Enabled:         true,
		PreplayDeadline: preplayDeadline,
		MaxWait:         time.Minute, // never reached -- the session must die in configPhase
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer ln.Close()

	res := make(chan proxy.EnsureResult, 1)
	done := make(chan bool, 1)
	go func() {
		serverConn, acceptErr := ln.Accept()
		if acceptErr != nil {
			done <- false
			return
		}
		defer serverConn.Close()
		if tc, ok := serverConn.(*net.TCPConn); ok {
			_ = tc.SetWriteBuffer(2048) // shrink the server's send buffer
		}
		if err := serverConn.SetReadDeadline(time.Now().Add(e2eDeadline)); err != nil {
			done <- false
			return
		}
		_, hsBody, err := protocol.ReadPacket(serverConn)
		if err != nil {
			done <- false
			return
		}
		hs, err := protocol.ParseHandshake(hsBody)
		if err != nil {
			done <- false
			return
		}
		done <- e.Start(serverConn, hs, proxy.Target{ID: "srv-fill", LimboOK: true}, res, "127.0.0.1")
	}()

	clientConn, err := net.DialTimeout("tcp", ln.Addr().String(), e2eDeadline)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer clientConn.Close()
	if tc, ok := clientConn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(2048) // shrink the client's receive window
	}

	ids, ok := gen.IDs(e2eProtocol)
	if !ok {
		t.Fatalf("gen.IDs(%d): not generated", e2eProtocol)
	}

	e2eWritePacket(t, clientConn, 0x00, e2eHandshakeBody(t, e2eProtocol, "srv.test", 25565, 2))
	e2eWritePacket(t, clientConn, ids.SbLoginStart, e2eLoginStartBody(t, "steve", e2eUUID))
	if id, _ := e2eReadPacket(t, clientConn); id != ids.LoginSuccess {
		t.Fatalf("login: got id=%#x, want LoginSuccess", id)
	}
	e2eWritePacket(t, clientConn, ids.SbLoginAck, nil)
	skId, _ := e2eReadPacket(t, clientConn)
	for n := 0; skId != ids.CfgSelectKnownPacks && n < 8; n++ {
		skId, _ = e2eReadPacket(t, clientConn) // replayed brand/feature-flag packets
	}
	if id := skId; id != ids.CfgSelectKnownPacks {
		t.Fatalf("config: got id=%#x, want CfgSelectKnownPacks", id)
	}
	var kp bytes.Buffer
	_ = protocol.WriteVarInt(&kp, 0) // we know zero packs -> respond empty
	e2eWritePacket(t, clientConn, ids.SbCfgKnownPacks, kp.Bytes())

	// The client now stops reading entirely. session.go's configPhase tries
	// to write the ~230KB registry blob next (the raw s.conn.Write call,
	// which does not go through sendPacket) into a receiver that will never
	// drain it -- with both ends' buffers shrunk above, this write must
	// genuinely block on TCP flow control well before all 230KB are on the
	// wire.
	select {
	case got := <-done:
		if !got {
			t.Fatal("Start must return true -- it ran (and errored out mid-configPhase, on the blocked write timing out) the session")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return within bound after the client stopped reading mid-registry-blob-write -- write deadline is not being enforced (Fix 1 regression)")
	}
}
