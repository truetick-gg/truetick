package limbo

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"math"
	"net"
	"regexp"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/limbo/gen"
	"mchost/internal/limbo/nbt"
	"mchost/internal/protocol"
	"mchost/internal/proxy"
)

// newTestSession builds a session wired to conn with the packet-id table for
// proto (the E2-generated gen.IDs), plus a bare Handshake carrying the
// protocol version (configPhase needs hs.ProtocolVersion to pick the right
// RegistryBlob). Deadlines are whatever loginPhase/configPhase/awaitPacket
// set internally (10s per read) — plenty of headroom for a scripted
// same-process net.Pipe client.
func newTestSession(conn net.Conn, proto int) *session {
	ids, ok := gen.IDs(proto)
	if !ok {
		panic("newTestSession: no gen.IDs for protocol")
	}
	return &session{
		conn: conn,
		hs:   &protocol.Handshake{ProtocolVersion: proto},
		ids:  ids,
	}
}

// writePacket frames one packet (id + body) into a buffer and writes it to w
// with a single Write, failing the test on error. Single-write framing
// matters on net.Pipe: protocol.WritePacket emits length/id/body as separate
// Writes, and a nil body ends in a zero-length Write, which net.Pipe blocks
// on a reader rendezvous — deadlocking the scripted client against a session
// that already consumed the whole packet (e.g. the nil-body acks below).
func writePacket(t *testing.T, w io.Writer, id int, body []byte) {
	t.Helper()
	var pkt bytes.Buffer
	if err := protocol.WritePacket(&pkt, id, body); err != nil {
		t.Fatalf("writePacket(id=%#x): frame: %v", id, err)
	}
	if _, err := w.Write(pkt.Bytes()); err != nil {
		t.Fatalf("writePacket(id=%#x): %v", id, err)
	}
}

// readPacket reads one length-prefixed packet from r and splits it into the
// leading packet-id VarInt and the remaining payload bytes.
func readPacket(t *testing.T, r io.Reader) (id int, payload []byte) {
	t.Helper()
	_, body, err := protocol.ReadPacket(r)
	if err != nil {
		t.Fatalf("readPacket: %v", err)
	}
	br := bytes.NewReader(body)
	id, _, err = protocol.ReadVarInt(br)
	if err != nil {
		t.Fatalf("readPacket: leading id varint: %v", err)
	}
	payload = make([]byte, br.Len())
	if _, err := io.ReadFull(br, payload); err != nil {
		t.Fatalf("readPacket: payload: %v", err)
	}
	return id, payload
}

// writeLoginStart writes a Login Start packet (id 0x00: VarInt-string name +
// 16-byte UUID) the way a real client does immediately after the handshake
// (see internal/proxy/proxy_test.go's loginStart, cmd/loadtest/main.go:32).
func writeLoginStart(t *testing.T, w io.Writer, name string) {
	t.Helper()
	var body bytes.Buffer
	_ = protocol.WriteString(&body, name)
	body.Write(make([]byte, 16)) // zero UUID — offline mode never checks it
	writePacket(t, w, 0x00, body.Bytes())
}

// readN reads exactly n raw bytes from r (used to read a pre-framed blob
// verbatim, not through the packet framing).
func readN(t *testing.T, r io.Reader, n int) []byte {
	t.Helper()
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		t.Fatalf("readN(%d): %v", n, err)
	}
	return buf
}

func TestLoginPhaseOfflineSuccess(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s := newTestSession(server, 769) // helper: session with gen.IDs(769), 5s deadlines
	done := make(chan error, 1)
	go func() { done <- s.loginPhase() }()
	writeLoginStart(t, client, "steve") // id SbLoginStart
	id, body := readPacket(t, client)   // expect LoginSuccess
	if id != s.ids.LoginSuccess {
		t.Fatalf("id=%#x", id)
	}
	// body: 16-byte uuid echoed, then VarInt-string name, then VarInt 0 properties
	if !bytes.Contains(body, []byte("steve")) {
		t.Fatal("name not echoed")
	}
	writePacket(t, client, s.ids.SbLoginAck, nil) // Login Acknowledged
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s.name != "steve" {
		t.Fatalf("name=%q", s.name)
	}
}

func TestConfigPhaseSendsRegistriesAfterKnownPacks(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s := newTestSession(server, 769)
	done := make(chan error, 1)
	go func() { done <- s.configPhase() }()
	// server -> the captured pre-known-packs packets (server brand, feature
	// flags), then our empty Select Known Packs.
	id, body := readPacket(t, client)
	for id != s.ids.CfgSelectKnownPacks && id != 0 {
		id, body = readPacket(t, client) // skip the replayed brand/feature-flag packets
	}
	if id != s.ids.CfgSelectKnownPacks {
		t.Fatalf("id=%#x", id)
	}
	if !bytes.Equal(body[len(body)-1:], []byte{0x00}) {
		t.Fatal("known-packs list must be empty (VarInt 0)")
	}
	// client answers: it knows nothing (VarInt 0) — plus noise packets that must be skipped
	writePacket(t, client, 0x00, []byte{0x01, 'x'}) // client information — skipped
	writePacket(t, client, s.ids.SbCfgKnownPacks, []byte{0x00})
	// server -> the verbatim registry blob, then Finish Configuration
	blob := gen.RegistryBlob(769)
	gotBlob := readN(t, client, len(blob))
	if !bytes.Equal(gotBlob, blob) {
		t.Fatal("registry blob must be written verbatim")
	}
	id, _ = readPacket(t, client)
	if id != s.ids.CfgFinish {
		t.Fatalf("finish id=%#x", id)
	}
	writePacket(t, client, s.ids.SbCfgFinishAck, nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestLoginPhaseWrongFirstPacketErrors is this task's required negative test:
// a joining connection whose first packet isn't Login Start (e.g. a client
// stuck mid-status or sending garbage) must make loginPhase return an error
// promptly, not hang waiting for a Login Start that will never come.
func TestLoginPhaseWrongFirstPacketErrors(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s := newTestSession(server, 769)
	done := make(chan error, 1)
	go func() { done <- s.loginPhase() }()
	writePacket(t, client, 0x7F, []byte("not a login start")) // id != SbLoginStart (0)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("loginPhase must return an error for a non-Login-Start first packet")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("loginPhase hung instead of returning an error for a bad first packet")
	}
}

// buildForwardingPayload builds Velocity's modern-forwarding payload
// ([varint version][string addr][16B uuid][string name][varint propsCount],
// spike journal 1c §129-146 / forwarding.go's parseForwardingPayload doc) for
// use as a synthetic Velocity proxy's response in the tests below. No
// properties: propsCount=0 is enough to exercise the identity-carrying
// fields loginPhase actually reads out.
func buildForwardingPayload(t *testing.T, version int, addr string, uuid [16]byte, name string) []byte {
	t.Helper()
	var b bytes.Buffer
	_ = protocol.WriteVarInt(&b, version)
	_ = protocol.WriteString(&b, addr)
	b.Write(uuid[:])
	_ = protocol.WriteString(&b, name)
	_ = protocol.WriteVarInt(&b, 0) // propsCount
	return b.Bytes()
}

// signForwardingPayload signs payload the way Velocity does
// (HMAC-SHA256(secret, payload), forwarding.go's verifyAndParse doc) and
// returns the wire "data" field: [sig 32B][payload].
func signForwardingPayload(secret, payload []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	return append(mac.Sum(nil), payload...)
}

// readLoginPluginRequest reads the Login Plugin Request loginPhase's
// forwarding branch must send first (session.go's forwardingExchange) and
// decodes its body ([varint msgID][string channel][varint requestedVersion],
// forwarding.go's buildPluginRequest doc). Fails the test if the packet id
// or channel don't match.
func readLoginPluginRequest(t *testing.T, r io.Reader) (msgID, requestedVersion int) {
	t.Helper()
	id, body := readPacket(t, r)
	if id != loginPluginRequestID {
		t.Fatalf("id=%#x, want loginPluginRequestID(%#x)", id, loginPluginRequestID)
	}
	br := bytes.NewReader(body)
	msgID, _, err := protocol.ReadVarInt(br)
	if err != nil {
		t.Fatalf("read msgID: %v", err)
	}
	channel, err := protocol.ReadString(br)
	if err != nil {
		t.Fatalf("read channel: %v", err)
	}
	if channel != velocityForwardingChannel {
		t.Fatalf("channel=%q, want %q", channel, velocityForwardingChannel)
	}
	requestedVersion, _, err = protocol.ReadVarInt(br)
	if err != nil {
		t.Fatalf("read requestedVersion: %v", err)
	}
	return msgID, requestedVersion
}

// writeLoginPluginResponse writes the serverbound Login Plugin Response
// loginPhase's forwarding branch reads ([varint msgID][bool
// understood][data...], forwarding.go's verifyAndParse doc / mcdata's
// packet_login_plugin_response {messageId,data:option<restBuffer>} — spike
// journal 1c §101-105): when understood is false, no data field follows at
// all (mcdata's "option" type: no bool-true, no payload).
func writeLoginPluginResponse(t *testing.T, w io.Writer, msgID int, understood bool, data []byte) {
	t.Helper()
	var b bytes.Buffer
	_ = protocol.WriteVarInt(&b, msgID)
	putBool(&b, understood)
	if understood {
		b.Write(data)
	}
	writePacket(t, w, loginPluginResponseID, b.Bytes())
}

// TestLoginPhaseForwardedUsesForwardedIdentity is this task's key test
// (task-3-brief.md): the joining connection's OWN Login Start claims one
// name ("PlayerA"); the synthetic Velocity peer's forwarding response
// carries a DIFFERENT identity ("PlayerB"). loginPhase's forwarded branch
// must send Login Success carrying "PlayerB" — proving the identity comes
// from the verified forwarding payload, never from the client's own
// (untrusted here) Login Start — and the session must still reach
// SbLoginAck normally, exactly like the non-forwarded path.
func TestLoginPhaseForwardedUsesForwardedIdentity(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	secret := []byte("test-secret-32-bytes-aaaaaaaaaaaa")
	s := newTestSession(server, 769)
	s.t = proxy.Target{ID: "srv-fwd", ForwardingSecret: secret}

	done := make(chan error, 1)
	go func() { done <- s.loginPhase() }()

	writeLoginStart(t, client, "PlayerA") // the client's own (untrusted) claim

	msgID, requestedVersion := readLoginPluginRequest(t, client)
	if requestedVersion != 1 {
		t.Fatalf("requestedVersion=%d, want 1", requestedVersion)
	}

	fwdUUID := [16]byte{0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb, 0xb}
	payload := buildForwardingPayload(t, 1, "172.17.0.1", fwdUUID, "PlayerB")
	writeLoginPluginResponse(t, client, msgID, true, signForwardingPayload(secret, payload))

	id, body := readPacket(t, client) // expect Login Success carrying the FORWARDED identity
	if id != s.ids.LoginSuccess {
		t.Fatalf("id=%#x, want LoginSuccess(%#x)", id, s.ids.LoginSuccess)
	}
	if !bytes.Equal(body[:16], fwdUUID[:]) {
		t.Fatalf("Login Success uuid = %x, want forwarded uuid %x", body[:16], fwdUUID)
	}
	if !bytes.Contains(body, []byte("PlayerB")) {
		t.Fatal("Login Success must carry the forwarded name \"PlayerB\"")
	}
	if bytes.Contains(body, []byte("PlayerA")) {
		t.Fatal("Login Success must NOT carry the client's own claimed name \"PlayerA\"")
	}

	writePacket(t, client, s.ids.SbLoginAck, nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s.name != "PlayerB" {
		t.Fatalf("s.name=%q, want %q", s.name, "PlayerB")
	}
	if s.uuid != fwdUUID {
		t.Fatalf("s.uuid=%x, want %x", s.uuid, fwdUUID)
	}
}

// TestLoginPhaseForwardedUnderstoodFalseCloses pins the refusal path: if the
// proxy answers understood=false (didn't recognize velocity:player_info —
// e.g. a misconfigured proxy with forwarding off), loginPhase must return an
// error and never send Login Success. A limbo that fell back to the client's
// own claimed identity here would let anyone bypass forwarding entirely by
// pointing a non-forwarding proxy (or no proxy at all) at a network member.
func TestLoginPhaseForwardedUnderstoodFalseCloses(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	secret := []byte("test-secret-32-bytes-aaaaaaaaaaaa")
	s := newTestSession(server, 769)
	s.t = proxy.Target{ID: "srv-fwd-refuse", ForwardingSecret: secret}

	done := make(chan error, 1)
	go func() { done <- s.loginPhase() }()

	writeLoginStart(t, client, "PlayerA")
	msgID, _ := readLoginPluginRequest(t, client)
	writeLoginPluginResponse(t, client, msgID, false, nil)

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("loginPhase must return an error when the proxy answers understood=false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("loginPhase hung instead of closing on understood=false")
	}
}

// TestLoginPhaseForwardedBadHMACCloses pins the spoofing barrier (spike
// journal 1c §170-192: Velocity itself never re-validates a backend's own
// Login Success against what it forwarded — this HMAC check is the ONLY
// barrier). A forwarding response signed with the wrong secret must close
// the session instead of falling through to Login Success with unverified
// identity fields.
func TestLoginPhaseForwardedBadHMACCloses(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	realSecret := []byte("real-secret-aaaaaaaaaaaaaaaaaaaa")
	wrongSecret := []byte("wrong-secret-bbbbbbbbbbbbbbbbbbb")
	s := newTestSession(server, 769)
	s.t = proxy.Target{ID: "srv-fwd-badhmac", ForwardingSecret: realSecret}

	done := make(chan error, 1)
	go func() { done <- s.loginPhase() }()

	writeLoginStart(t, client, "PlayerA")
	msgID, _ := readLoginPluginRequest(t, client)
	payload := buildForwardingPayload(t, 1, "172.17.0.1", [16]byte{0xc}, "SpoofedPlayer")
	writeLoginPluginResponse(t, client, msgID, true, signForwardingPayload(wrongSecret, payload))

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("loginPhase must return an error when the forwarding HMAC doesn't verify")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("loginPhase hung instead of closing on a bad HMAC")
	}
}

// TestLoginSuccessBodyStrictErrorHandlingBranch pins Fix 2's version boundary
// (final-review fix wave, 2026-07-14), mirroring play_test.go's
// TestPlayLoginBodySeaLevelBranch: Login Success (mcdata "packet_success")
// carries a trailing strictErrorHandling bool at protocols 766/767, dropped
// from 768 onward — confirmed by diffing limbogen-cache/protocol-1.21.1.json
// (766/767) against limbogen-cache/protocol-1.21.3.json (768+) directly (see
// session.go's loginSuccessBody doc). Only protocol 769 is QA-supported
// today (gen.Supported), but a future promotion of 766/767 must not ship a
// Login Success one byte short of what those clients expect.
func TestLoginSuccessBodyStrictErrorHandlingBranch(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	s767 := newTestSession(server, 767)
	s767.uuid = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	s767.name = "steve"
	body767 := s767.loginSuccessBody()

	s769 := newTestSession(server, 769)
	s769.uuid = s767.uuid
	s769.name = s767.name
	body769 := s769.loginSuccessBody()

	if len(body767) != len(body769)+1 {
		t.Fatalf("proto 767 body should be exactly 1 byte longer than 769 (trailing strictErrorHandling bool): %d vs %d", len(body767), len(body769))
	}
	if got := body767[len(body767)-1]; got != 0x00 {
		t.Fatalf("proto 767 trailing byte = %#x, want 0x00 (strictErrorHandling=false)", got)
	}
	if !bytes.Equal(body769, body767[:len(body767)-1]) {
		t.Fatalf("proto 769 body should equal proto 767's body minus the trailing byte: got % x, want % x", body769, body767[:len(body767)-1])
	}

	// 766 must match 767 exactly (both carry the trailing bool); 768 must
	// match 769 exactly (neither carries it) — the boundary is strictly
	// between 767 and 768.
	s766 := newTestSession(server, 766)
	s766.uuid, s766.name = s767.uuid, s767.name
	if body766 := s766.loginSuccessBody(); !bytes.Equal(body766, body767) {
		t.Fatalf("proto 766 body must equal proto 767's body: got % x, want % x", body766, body767)
	}
	s768 := newTestSession(server, 768)
	s768.uuid, s768.name = s767.uuid, s767.name
	if body768 := s768.loginSuccessBody(); !bytes.Equal(body768, body769) {
		t.Fatalf("proto 768 body must equal proto 769's body: got % x, want % x", body768, body769)
	}
}

// --- waitLoop tests (Task E5) -----------------------------------------------
//
// net.Pipe is synchronous: every packet waitLoop writes blocks until
// something reads it. Every test below runs a pump goroutine that drains the
// client end continuously for the test's duration, recording each packet
// onto a channel so assertions can happen without racing waitLoop's
// goroutine.

// recordedPacket is one packet the pump captured: its leading id VarInt and
// the remaining body bytes.
type recordedPacket struct {
	id   int
	body []byte
}

// pumpPackets continuously reads clientbound packets off r and forwards each
// onto pkts, closing pkts and returning on the first read error (conn
// closed, malformed packet). It never fails the test itself — callers assert
// on what they need to see arrive within a timeout, not on the pump
// surviving forever, so it deliberately does not use testing.T (t.Fatal from
// a non-test goroutine is a hang, not a failure).
func pumpPackets(r io.Reader, pkts chan<- recordedPacket) {
	defer close(pkts)
	for {
		_, raw, err := protocol.ReadPacket(r)
		if err != nil {
			return
		}
		br := bytes.NewReader(raw)
		id, _, err := protocol.ReadVarInt(br)
		if err != nil {
			return
		}
		body := make([]byte, br.Len())
		if _, err := io.ReadFull(br, body); err != nil {
			return
		}
		pkts <- recordedPacket{id: id, body: body}
	}
}

// expectPacket reads the next packet off pkts within `within` and fails the
// test if it doesn't match wantID (or the channel closed first — the pump
// hit a read error before the wanted packet arrived).
func expectPacket(t *testing.T, pkts <-chan recordedPacket, wantID int, within time.Duration) recordedPacket {
	t.Helper()
	select {
	case p, ok := <-pkts:
		if !ok {
			t.Fatalf("packet channel closed before id %#x arrived", wantID)
		}
		if p.id != wantID {
			t.Fatalf("packet id=%#x, want %#x (body=% x)", p.id, wantID, p.body)
		}
		return p
	case <-time.After(within):
		t.Fatalf("timed out waiting for packet id %#x", wantID)
	}
	return recordedPacket{}
}

// newWaitLoopSession builds a session ready to drive waitLoop directly (past
// login/config/play — those are E3/E4's own tests): a proto-769 session with
// a buffered EnsureResult channel the test controls, ms-scale Config knobs
// (KeepAliveEvery/TickEvery defaulted huge so they don't fire during
// ready/deny/maxWait tests that don't care about them — override cfg after
// this call for the ticker/keepalive test), and s.start set to "now" so the
// actionbar's elapsed-seconds math has a real baseline. playPhase is set true
// (final-review fix wave, 2026-07-14 — session.go's sendPacket doc): every
// waitLoop test drives a session that's logically past joinPlay, so its
// sends should arm the same play-phase write deadline production gives them
// (default 10s here, plenty for these ms-scale tests' pumped net.Pipe
// conns — see TestWaitLoopStalledReaderTimesOutWrite for the one test that
// deliberately does NOT pump, to exercise the deadline itself).
func newWaitLoopSession(conn net.Conn, id string) (*session, chan proxy.EnsureResult) {
	s := newTestSession(conn, 769)
	s.t = proxy.Target{ID: id}
	s.hs.ServerAddress = "elmsmp.truetick.gg"
	s.hs.ServerPort = 25566
	s.start = time.Now()
	s.cfg = Config{MaxWait: time.Minute, KeepAliveEvery: time.Minute, TickEvery: time.Minute}
	s.playPhase = true
	res := make(chan proxy.EnsureResult, 1) // buffered: a late send after return must not block
	s.res = res
	return s, res
}

// TestWaitLoopTransfersOnReady pins the ready path: EnsureResult with a real
// Addr produces a boss-bar title update ("Ready — moving you in…"), a
// boss-bar health update (1.0), a toast sound, then — after ReadyPause — a
// Transfer packet whose body is WriteString(hs.ServerAddress)+VarInt(hs.ServerPort).
func TestWaitLoopTransfersOnReady(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s, res := newWaitLoopSession(server, "srv-ready")
	s.cfg.ReadyPause = 20 * time.Millisecond

	pkts := make(chan recordedPacket, 64)
	go pumpPackets(client, pkts)

	done := make(chan error, 1)
	go func() { done <- s.waitLoop() }()

	res <- proxy.EnsureResult{Addr: "10.0.0.1:40001"}

	titlePkt := expectPacket(t, pkts, s.ids.PlayBossBar, 2*time.Second)
	if titlePkt.body[16] != bossBarActionUpdateTitle {
		t.Fatalf("first boss-bar update action = %d, want %d (Update Title)", titlePkt.body[16], bossBarActionUpdateTitle)
	}
	if !bytes.Contains(titlePkt.body, nbt.Text("Ready — moving you in…")) {
		t.Fatalf("boss-bar title update missing expected NBT text: % x", titlePkt.body)
	}

	healthPkt := expectPacket(t, pkts, s.ids.PlayBossBar, 2*time.Second)
	if healthPkt.body[16] != bossBarActionUpdateHealth {
		t.Fatalf("second boss-bar update action = %d, want %d (Update Health)", healthPkt.body[16], bossBarActionUpdateHealth)
	}
	if want := len(healthPkt.body); want != 16+1+4 {
		t.Fatalf("boss-bar health update body len = %d, want 21 (uuid+action+f32)", want)
	}
	if got := math.Float32frombits(binary.BigEndian.Uint32(healthPkt.body[17:21])); got != 1.0 {
		t.Fatalf("boss-bar health update = %v, want 1.0", got)
	}

	soundPkt := expectPacket(t, pkts, s.ids.PlaySound, 2*time.Second)
	if !bytes.Contains(soundPkt.body, []byte("minecraft:ui.toast.challenge_complete")) {
		t.Fatalf("sound body missing sound id: % x", soundPkt.body)
	}

	transferPkt := expectPacket(t, pkts, s.ids.PlayTransfer, 3*time.Second)
	r := bytes.NewReader(transferPkt.body)
	host, err := protocol.ReadString(r)
	if err != nil || host != s.hs.ServerAddress {
		t.Fatalf("transfer host = %q, err=%v, want %q", host, err, s.hs.ServerAddress)
	}
	port, _, err := protocol.ReadVarInt(r)
	if err != nil || port != int(s.hs.ServerPort) {
		t.Fatalf("transfer port = %d, err=%v, want %d", port, err, s.hs.ServerPort)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waitLoop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitLoop did not return after sending Transfer")
	}
}

// TestWaitLoopForwardedReadySendsReconnectKick pins task 4's handoff fix
// (spike journal 1c S1c-B, §240-337): for a forwarded session (t is a
// network member reached through the network's own Velocity —
// t.ForwardingSecret set, same signal loginPhase's forwarded branch checks),
// the ready case must NOT send PlayTransfer. The spike proved live that
// Velocity relays a backend's Transfer to the player byte-for-byte,
// unmodified — it would walk the player straight off the network's proxy
// onto the real backend's raw address, leaking that address and ending the
// player's Velocity session (losing every network feature: LuckPerms,
// /server navigation, the network itself). Instead, ready kicks with
// PlayDisconnect carrying readyReconnectMsg: an honest "you're done
// waiting, come back" that sends the player's own client through its normal
// reconnect flow — back through the SAME public entry (Velocity -> our
// resolve -> limbo) — keeping the backend address inside our own resolve,
// never the wire (spike's §5 privacy model). The boss-bar/sound "Ready"
// heartbeat plays exactly as it does on the non-forwarded path; only the
// final packet differs.
func TestWaitLoopForwardedReadySendsReconnectKick(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s, res := newWaitLoopSession(server, "srv-fwd-ready")
	s.t.ForwardingSecret = []byte("test-secret-32-bytes-aaaaaaaaaaaa")
	s.cfg.ReadyPause = 20 * time.Millisecond

	pkts := make(chan recordedPacket, 64)
	go pumpPackets(client, pkts)

	done := make(chan error, 1)
	go func() { done <- s.waitLoop() }()

	res <- proxy.EnsureResult{Addr: "10.0.0.1:40001"}

	titlePkt := expectPacket(t, pkts, s.ids.PlayBossBar, 2*time.Second)
	if titlePkt.body[16] != bossBarActionUpdateTitle {
		t.Fatalf("first boss-bar update action = %d, want %d (Update Title)", titlePkt.body[16], bossBarActionUpdateTitle)
	}
	_ = expectPacket(t, pkts, s.ids.PlayBossBar, 2*time.Second) // health update, same as non-forwarded path
	_ = expectPacket(t, pkts, s.ids.PlaySound, 2*time.Second)   // toast sound, same as non-forwarded path

	kickPkt := expectPacket(t, pkts, s.ids.PlayDisconnect, 3*time.Second)
	if !bytes.Contains(kickPkt.body, nbt.Text(readyReconnectMsg)) {
		t.Fatalf("forwarded ready kick body = % x, want to contain readyReconnectMsg %q", kickPkt.body, readyReconnectMsg)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waitLoop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitLoop did not return after forwarded ready kick")
	}

	select {
	case p, ok := <-pkts:
		if ok {
			t.Fatalf("unexpected packet after forwarded ready kick: id=%#x (must never be PlayTransfer=%#x — spike S1c-B)", p.id, s.ids.PlayTransfer)
		}
	case <-time.After(200 * time.Millisecond):
	}
}

// TestWaitLoopDenyDisconnects pins the deny path: an EnsureResult carrying an
// error (a spend-cap sentinel, chosen because it has honest, distinctive kick
// text — see proxy.WakeDenyMessage) must produce a play-state Disconnect
// carrying that exact text and no Transfer, ever.
func TestWaitLoopDenyDisconnects(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s, res := newWaitLoopSession(server, "srv-deny")

	pkts := make(chan recordedPacket, 64)
	go pumpPackets(client, pkts)

	done := make(chan error, 1)
	go func() { done <- s.waitLoop() }()

	res <- proxy.EnsureResult{Err: lifecycle.ErrSpendCapReached}

	denyPkt := expectPacket(t, pkts, s.ids.PlayDisconnect, 2*time.Second)
	want := nbt.Text(proxy.WakeDenyMessage(lifecycle.ErrSpendCapReached))
	if !bytes.Contains(denyPkt.body, want) {
		t.Fatalf("deny disconnect body = % x, want to contain % x", denyPkt.body, want)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waitLoop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitLoop did not return after deny disconnect")
	}

	select {
	case p, ok := <-pkts:
		if ok {
			t.Fatalf("unexpected packet after deny disconnect: id=%#x", p.id)
		}
	case <-time.After(200 * time.Millisecond):
	}
}

// TestWaitLoopMaxWaitKicks pins the maxWait path: no EnsureResult ever
// arrives, MaxWait elapses, waitLoop must Disconnect with proxy.SlowWakeMsg
// and return — and a late send on the now-abandoned res channel (mirroring
// Engine.Start's post-run drain goroutine, Task E6) must not block, proving
// the drain goroutine can't leak.
func TestWaitLoopMaxWaitKicks(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s, res := newWaitLoopSession(server, "srv-maxwait")
	s.cfg.MaxWait = 50 * time.Millisecond

	pkts := make(chan recordedPacket, 64)
	go pumpPackets(client, pkts)

	done := make(chan error, 1)
	go func() { done <- s.waitLoop() }()

	kickPkt := expectPacket(t, pkts, s.ids.PlayDisconnect, 2*time.Second)
	if !bytes.Contains(kickPkt.body, nbt.Text(proxy.SlowWakeMsg)) {
		t.Fatalf("maxWait disconnect body = % x, want to contain SlowWakeMsg", kickPkt.body)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waitLoop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitLoop did not return after maxWait kick")
	}

	select {
	case res <- proxy.EnsureResult{Addr: "1.2.3.4:1"}:
	default:
		t.Fatal("send on res after waitLoop returned would have blocked — drain goroutine would leak")
	}
}

// TestWaitLoopKeepaliveAndTicker pins the honest heartbeat: within a handful
// of TickEvery intervals (KeepAliveEvery=2xTickEvery in this test) waitLoop
// must have sent at least one PlayKeepAlive and at least two PlayActionBar
// packets whose text matches "Waiting \d+s" — real elapsed seconds, never a
// fake progress percentage (hard rule 5).
func TestWaitLoopKeepaliveAndTicker(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s, _ := newWaitLoopSession(server, "srv-tick")
	tickEvery := 20 * time.Millisecond
	s.cfg.TickEvery = tickEvery
	s.cfg.KeepAliveEvery = 2 * tickEvery

	pkts := make(chan recordedPacket, 256)
	go pumpPackets(client, pkts)

	done := make(chan error, 1)
	go func() { done <- s.waitLoop() }()

	actionBarText := regexp.MustCompile(`^Waiting \d+s$`)
	var keepAlives, actionBars int
	overall := time.After(3 * time.Second)
loop:
	for keepAlives < 1 || actionBars < 2 {
		select {
		case p, ok := <-pkts:
			if !ok {
				t.Fatal("packet channel closed before seeing the expected keepalive/actionbar counts")
			}
			switch p.id {
			case s.ids.PlayKeepAlive:
				keepAlives++
			case s.ids.PlayActionBar:
				actionBars++
				text := decodeNBTString(t, p.body)
				if !actionBarText.MatchString(text) {
					t.Fatalf("actionbar text %q does not match `Waiting \\d+s`", text)
				}
			}
		case <-overall:
			break loop
		}
	}
	if keepAlives < 1 {
		t.Fatalf("keepAlives = %d, want >= 1", keepAlives)
	}
	if actionBars < 2 {
		t.Fatalf("actionBars = %d, want >= 2", actionBars)
	}

	client.Close() // unblocks the reader goroutine's ReadPacket -> waitLoop returns
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("waitLoop did not return after the client conn closed")
	}
}

// TestWaitLoopStalledReaderTimesOutWrite pins Fix 1's play-phase half
// (final-review fix wave, 2026-07-14): before this fix, none of waitLoop's
// sends (keepalive/actionbar/bossbar/sound/Transfer/kicks) carried a write
// deadline at all, so a client that stops reading mid-wait could block a
// send forever, holding the session — and the woken server's Track(+1) —
// open indefinitely. Deliberately no pump goroutine here (unlike every other
// waitLoop test): net.Pipe's Write always blocks until a matching Read
// arrives, so with nothing draining the client side, the very first send
// (keepalive, cranked down to fire fast) must hit cfg.WriteTimeout and
// return an error, ending waitLoop, instead of hanging. This is a narrower,
// faster companion to the real-loopback-TCP regression test in
// e2e_test.go (TestE2EFillsWriteBufferBeyondPreplayDeadline), which proves
// the pre-play half of Fix 1 against genuine TCP buffering; net.Pipe's
// no-buffering rendezvous is sufficient (and much cheaper) to prove THIS
// half, because a play-phase send has to block on literally the very next
// write once the peer stops reading, so it doesn't need a large payload or a
// real socket to reproduce the stall.
func TestWaitLoopStalledReaderTimesOutWrite(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s, _ := newWaitLoopSession(server, "srv-stall")
	s.cfg.KeepAliveEvery = 5 * time.Millisecond
	s.cfg.TickEvery = time.Minute // keep the two send paths from racing each other
	s.cfg.WriteTimeout = 30 * time.Millisecond

	done := make(chan error, 1)
	go func() { done <- s.waitLoop() }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("waitLoop must return a write-timeout error when the client stops reading, not nil")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitLoop hung past cfg.WriteTimeout with a stalled reader — play-phase sends have no write deadline (Fix 1 regression)")
	}
}

// decodeNBTString extracts the UTF-8 payload of a bare TAG_String network
// text component (nbt.Text's output: id byte 0x08, u16 length, bytes — see
// internal/limbo/nbt's writeU16String) from a packet body that IS that
// component (the action-bar packet's whole body).
func decodeNBTString(t *testing.T, body []byte) string {
	t.Helper()
	if len(body) < 3 || body[0] != 0x08 {
		t.Fatalf("not a TAG_String network text component: % x", body)
	}
	n := int(body[1])<<8 | int(body[2])
	if len(body) < 3+n {
		t.Fatalf("TAG_String length %d exceeds body: % x", n, body)
	}
	return string(body[3 : 3+n])
}

// TestWaitLoopBossBarSweepsMonotonically pins the wait-loop's indeterminate
// sweep (live QA 2026-07-14: the old two-value pulse read as a broken progress
// bar, "20% then 80%"). Within one sweep cycle the bar must rise, and it must
// never claim to know how far along the wake is — the only honest number here is
// the elapsed time, which the actionbar carries.
func TestWaitLoopBossBarSweepsMonotonically(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	s, _ := newWaitLoopSession(server, "srv-sweep")
	s.cfg.MaxWait = 900 * time.Millisecond

	done := make(chan error, 1)
	go func() { done <- s.waitLoop() }()

	var healths []float32
	deadline := time.Now().Add(3 * time.Second)
	for len(healths) < 5 && time.Now().Before(deadline) {
		_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
		id, body := readPacket(t, client)
		if id != s.ids.PlayBossBar || len(body) < 21 {
			continue // keepalive / actionbar / the final kick
		}
		// uuid(16) + action varint(1) + health float32 for action 2
		if body[16] != bossBarActionUpdateHealth {
			continue
		}
		healths = append(healths, float32frombytes(body[17:21]))
	}
	if len(healths) < 5 {
		t.Fatalf("expected a stream of boss-bar health updates, got %d", len(healths))
	}
	rises := 0
	for i := 1; i < len(healths); i++ {
		if healths[i] > healths[i-1] {
			rises++
		}
		if healths[i] < 0 || healths[i] > 1 {
			t.Fatalf("health %v out of range", healths[i])
		}
	}
	if rises == 0 {
		t.Fatalf("boss bar never advances — the sweep is dead: %v", healths)
	}
	<-done
}

func float32frombytes(b []byte) float32 {
	return math.Float32frombits(binary.BigEndian.Uint32(b))
}

// TestLoginSuccessBodySessionIDBranch pins the 776 (26.2) Login Success change:
// ClientboundLoginFinishedPacket gained a trailing sessionId UUID after the game
// profile (26.2 server jar sha1 823e2250…). A real server sends one random UUID
// per server process (ServerConnectionListener.getSessionId) and the client only
// hands it to telemetry, so the limbo sends its engine's own per-process id.
func TestLoginSuccessBodySessionIDBranch(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	sid := [16]byte{0xa1, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0x47, 0xa8, 0x89, 0xaa, 0xab, 0xac, 0xad, 0xae, 0xaf, 0xb0}
	body := func(proto int) []byte {
		s := newTestSession(server, proto)
		s.uuid = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
		s.name = "steve"
		s.sessionID = sid
		return s.loginSuccessBody()
	}

	body775 := body(775)
	if !bytes.Equal(body775, body(769)) {
		t.Fatalf("proto 775 Login Success must equal 769's (no session id yet): % x", body775)
	}
	for _, proto := range []int{776, 777} {
		got := body(proto)
		if len(got) != len(body775)+16 {
			t.Fatalf("proto %d Login Success must be 16 bytes (session id) longer than 775: %d vs %d", proto, len(got), len(body775))
		}
		if !bytes.Equal(got[:len(body775)], body775) || !bytes.Equal(got[len(body775):], sid[:]) {
			t.Fatalf("proto %d Login Success = % x, want 775's body then the session id % x", proto, got, sid)
		}
	}
}

// TestNewEngineHasARandomVersion4SessionID: the per-engine session id is a
// random (version 4, IETF variant) UUID like the one a vanilla server makes
// with UUID.randomUUID(), and two engines do not share one.
func TestNewEngineHasARandomVersion4SessionID(t *testing.T) {
	a, b := New(Config{}).sessionID, New(Config{}).sessionID
	if a == ([16]byte{}) || a == b {
		t.Fatalf("session ids must be random and non-zero: %x, %x", a, b)
	}
	if a[6]>>4 != 4 || a[8]>>6 != 0b10 {
		t.Fatalf("session id %x is not a version-4 IETF-variant UUID", a)
	}
}
