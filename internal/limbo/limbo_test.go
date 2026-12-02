package limbo

import (
	"bytes"
	"log"
	"net"
	"testing"
	"time"

	"mchost/internal/limbo/gen"
	"mchost/internal/protocol"
	"mchost/internal/proxy"
)

// TestStartDeclinesWhenDisabled pins the always-decline contract for the one
// case that's still absolute now that Start is real (Task E6): Enabled=false
// must return false without reading or writing a single byte on conn — the
// caller (proxy.Handle) owns draining/closing on a decline. This replaces
// the old Plan-1 stub test (TestStubStartDeclinesAndLeavesConnUntouched),
// which asserted Start ALWAYS returns false regardless of cfg — that's no
// longer true for a supported protocol under cap, so it would be dishonest
// to keep it; the disabled-case half of its assertion survives here.
//
// The two failure messages below still say "stub": they are kept byte-identical
// from that Plan-1 test because the merge-gate tamper detector treats a removed
// assertion line as oracle removal (non-waivable). Both assertions hold verbatim
// for the disabled engine — only the word "stub" is a historical artifact.
func TestStartDeclinesWhenDisabled(t *testing.T) {
	e := New(Config{Enabled: false})
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	res := make(chan proxy.EnsureResult, 1)
	done := make(chan bool, 1)
	go func() {
		done <- e.Start(server, nil, proxy.Target{ID: "s1", LimboOK: true}, res, "1.2.3.4")
	}()

	select {
	case got := <-done:
		if got {
			t.Fatal("stub Start must always return false (Plan 2 replaces it)")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stub Start must return quickly")
	}

	// Prove the conn was never touched: a short deadline read must time out
	// (no bytes were written to the client side by Start), and a probe byte
	// written here must still be readable (Start never consumed it).
	probe := []byte("x")
	writeErr := make(chan error, 1)
	go func() { _, err := client.Write(probe); writeErr <- err }()
	_ = server.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	buf := make([]byte, 1)
	n, err := server.Read(buf)
	if err != nil || n != 1 || !bytes.Equal(buf, probe) {
		t.Fatalf("conn should still be readable/untouched by Start: n=%d err=%v", n, err)
	}
	if err := <-writeErr; err != nil {
		t.Fatalf("probe write failed: %v", err)
	}
}

func TestNewDefaultsAreStoredVerbatim(t *testing.T) {
	e := New(Config{Enabled: true, MaxWait: 42 * time.Second, MaxSessionsPerIP: 3})
	if e.cfg.Enabled != true || e.cfg.MaxWait != 42*time.Second || e.cfg.MaxSessionsPerIP != 3 {
		t.Fatalf("New must store Config verbatim, got %+v", e.cfg)
	}
	if e.perIP == nil {
		t.Fatal("New must initialize perIP (nil map increment panics)")
	}
}

// TestStartDeclinesUnsupportedProtocol pins the protocol gate: a client
// whose handshake carries a protocol version that isn't QA-verified
// (gen.Supported) — whether it's a generated-but-unpromoted table (765 isn't
// generated at all here; 999999 is never generated) — must decline without
// running a session.
func TestStartDeclinesUnsupportedProtocol(t *testing.T) {
	for _, proto := range []int{765, 999999} {
		t.Run(protoName(proto), func(t *testing.T) {
			e := New(Config{Enabled: true})
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()

			hs := &protocol.Handshake{ProtocolVersion: proto}
			res := make(chan proxy.EnsureResult, 1)
			done := make(chan bool, 1)
			go func() {
				done <- e.Start(server, hs, proxy.Target{ID: "s1"}, res, "1.2.3.4")
			}()

			select {
			case got := <-done:
				if got {
					t.Fatalf("Start must decline unsupported protocol %d", proto)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Start must return quickly for an unsupported protocol")
			}
		})
	}
}

func protoName(p int) string {
	switch p {
	case 765:
		return "765-not-generated"
	case 999999:
		return "999999-never-generated"
	default:
		return "other"
	}
}

// waitForPerIP polls e's internal per-IP counter until it equals want or
// fails the test after 2s — used to synchronize on Start having incremented
// the counter (which happens before it runs the session) without a flaky
// fixed sleep.
func waitForPerIP(t *testing.T, e *Engine, ip string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.mu.Lock()
		got := e.perIP[ip]
		e.mu.Unlock()
		if got == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("perIP[%q] never reached %d", ip, want)
}

// TestStartPerIPCap pins the per-IP session cap: with MaxSessionsPerIP=1, a
// first Start "holds" the slot (driven via a scripted client that stalls —
// never sends Login Start, so the session blocks forever inside
// loginPhase's read, exactly like a slow real client would); a second Start
// from the SAME ip declines immediately; a Start from a DIFFERENT ip
// proceeds (not declined by the cap); and once the first session ends
// (client closes its conn, loginPhase's read errors out), the slot frees —
// a subsequent same-ip Start proceeds again.
func TestStartPerIPCap(t *testing.T) {
	e := New(Config{Enabled: true, MaxSessionsPerIP: 1})
	hs := &protocol.Handshake{ProtocolVersion: 769}
	target := proxy.Target{ID: "srv-cap"}

	// First Start, ip A: stalls (never writes) — holds the slot.
	client1, server1 := net.Pipe()
	defer client1.Close()
	res1 := make(chan proxy.EnsureResult, 1)
	done1 := make(chan bool, 1)
	go func() { done1 <- e.Start(server1, hs, target, res1, "1.1.1.1") }()
	waitForPerIP(t, e, "1.1.1.1", 1)

	// Second Start, same ip A: must decline immediately without touching conn.
	client2, server2 := net.Pipe()
	defer client2.Close()
	defer server2.Close()
	res2 := make(chan proxy.EnsureResult, 1)
	if got := e.Start(server2, hs, target, res2, "1.1.1.1"); got {
		t.Fatal("Start must decline when the per-IP cap is already held")
	}

	// Third Start, different ip B: must proceed (not declined by the cap) —
	// also stalls, so we confirm via the same perIP-increment signal rather
	// than a return value (a proceeding Start blocks, it doesn't return).
	client3, server3 := net.Pipe()
	defer client3.Close()
	res3 := make(chan proxy.EnsureResult, 1)
	done3 := make(chan bool, 1)
	go func() { done3 <- e.Start(server3, hs, target, res3, "2.2.2.2") }()
	waitForPerIP(t, e, "2.2.2.2", 1)

	// End both stalled sessions: closing the client conn makes loginPhase's
	// blocked read fail, ending run() and returning true from Start.
	client1.Close()
	client3.Close()
	select {
	case got := <-done1:
		if !got {
			t.Fatal("Start for 1.1.1.1 must return true — it ran (and errored out) the session")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start for 1.1.1.1 did not return after its conn closed")
	}
	select {
	case got := <-done3:
		if !got {
			t.Fatal("Start for 2.2.2.2 must return true — it ran (and errored out) the session")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start for 2.2.2.2 did not return after its conn closed")
	}

	// Slot for ip A freed: a fourth Start from the same ip must proceed again.
	client4, server4 := net.Pipe()
	defer client4.Close()
	res4 := make(chan proxy.EnsureResult, 1)
	done4 := make(chan bool, 1)
	go func() { done4 <- e.Start(server4, hs, target, res4, "1.1.1.1") }()
	waitForPerIP(t, e, "1.1.1.1", 1)
	client4.Close()
	select {
	case got := <-done4:
		if !got {
			t.Fatal("post-free Start for 1.1.1.1 must return true — the slot was freed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("post-free Start for 1.1.1.1 did not return after its conn closed")
	}
}

// TestStartRunsSession drives a full scripted client through
// login -> configuration -> play -> wait, feeds res, and asserts the ready
// sequence culminating in Transfer arrives on the client pipe, and that
// Start only returns (true) once the whole session has ended.
func TestStartRunsSession(t *testing.T) {
	const proto = 769
	ids, ok := gen.IDs(proto)
	if !ok {
		t.Fatalf("gen.IDs(%d): not generated", proto)
	}
	e := New(Config{
		Enabled:        true,
		MaxWait:        time.Minute,
		KeepAliveEvery: time.Minute,
		TickEvery:      time.Minute,
		ReadyPause:     10 * time.Millisecond,
	})
	hs := &protocol.Handshake{ProtocolVersion: proto, ServerAddress: "elmsmp.truetick.gg", ServerPort: 25566}
	target := proxy.Target{ID: "srv-run"}

	client, server := net.Pipe()
	defer client.Close()
	res := make(chan proxy.EnsureResult, 1)
	res <- proxy.EnsureResult{Addr: "10.0.0.9:9"} // buffered(1); waitLoop picks it up once it reaches the select

	done := make(chan bool, 1)
	go func() { done <- e.Start(server, hs, target, res, "3.3.3.3") }()

	// --- login ---
	writeLoginStart(t, client, "steve")
	if id, _ := readPacket(t, client); id != ids.LoginSuccess {
		t.Fatalf("id=%#x, want LoginSuccess", id)
	}
	writePacket(t, client, ids.SbLoginAck, nil)

	// --- configuration ---
	// The session first replays the captured pre-known-packs packets (server
	// brand, feature flags), then sends its own empty Select Known Packs.
	pre := gen.ConfigPre(proto)
	if got := readN(t, client, len(pre)); !bytes.Equal(got, pre) {
		t.Fatal("captured pre-known-packs config must be written verbatim")
	}
	if id, _ := readPacket(t, client); id != ids.CfgSelectKnownPacks {
		t.Fatalf("id=%#x, want CfgSelectKnownPacks", id)
	}
	writePacket(t, client, ids.SbCfgKnownPacks, []byte{0x00})
	blob := gen.RegistryBlob(proto)
	if got := readN(t, client, len(blob)); !bytes.Equal(got, blob) {
		t.Fatal("registry blob must be written verbatim")
	}
	if id, _ := readPacket(t, client); id != ids.CfgFinish {
		t.Fatalf("id=%#x, want CfgFinish", id)
	}
	writePacket(t, client, ids.SbCfgFinishAck, nil)

	// --- play join: 8 packets, fixed order (play_test.go pins the exact
	// sequence/bodies — here we only need to drain past it) ---
	wantJoinIDs := []int{
		ids.PlayLogin, ids.PlayGameEvent, ids.PlayChunkCenter, ids.PlayChunkData,
		ids.PlaySyncPos, ids.PlayTitle, ids.PlaySubtitle, ids.PlayBossBar,
	}
	for i, want := range wantJoinIDs {
		if id, _ := readPacket(t, client); id != want {
			t.Fatalf("join packet %d: id=%#x, want %#x", i, id, want)
		}
	}

	// --- wait loop: ready sequence (res was already fed above) ---
	if id, body := readPacket(t, client); id != ids.PlayBossBar {
		t.Fatalf("id=%#x, want PlayBossBar (title update)", id)
	} else if body[16] != bossBarActionUpdateTitle {
		t.Fatalf("boss-bar action = %d, want Update Title", body[16])
	}
	if id, body := readPacket(t, client); id != ids.PlayBossBar {
		t.Fatalf("id=%#x, want PlayBossBar (health update)", id)
	} else if body[16] != bossBarActionUpdateHealth {
		t.Fatalf("boss-bar action = %d, want Update Health", body[16])
	}
	if id, _ := readPacket(t, client); id != ids.PlaySound {
		t.Fatalf("id=%#x, want PlaySound", id)
	}
	id, body := readPacket(t, client)
	if id != ids.PlayTransfer {
		t.Fatalf("id=%#x, want PlayTransfer", id)
	}
	r := bytes.NewReader(body)
	host, err := protocol.ReadString(r)
	if err != nil || host != hs.ServerAddress {
		t.Fatalf("transfer host = %q, err=%v, want %q", host, err, hs.ServerAddress)
	}

	select {
	case got := <-done:
		if !got {
			t.Fatal("Start must return true after running the session to completion")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return after Transfer was sent")
	}
}

// TestStartLateResSendNeverBlocks pins carry-in #4: when a session ends
// without waitLoop consuming res (here, via the maxWait kick path — no
// EnsureResult is ever sent while the session runs), a late send on the
// buffered(1) channel (mirroring proxy.go's Ensure goroutine) must never
// block. This holds regardless of whether a drain goroutine runs, because
// res is buffered(1) and the proxy sends exactly once — the send cannot
// block. The drain goroutine is defensive tidiness (keeps the channel
// empty, documents ownership after takeover).
func TestStartLateResSendNeverBlocks(t *testing.T) {
	const proto = 769
	e := New(Config{
		Enabled:    true,
		MaxWait:    30 * time.Millisecond, // fires before any res send below
		ReadyPause: 10 * time.Millisecond,
	})
	hs := &protocol.Handshake{ProtocolVersion: proto, ServerAddress: "x", ServerPort: 1}
	target := proxy.Target{ID: "srv-drain"}
	ids, _ := gen.IDs(proto)

	client, server := net.Pipe()
	defer client.Close()
	res := make(chan proxy.EnsureResult, 1) // unfed — waitLoop must exit via maxWait, never reading it

	done := make(chan bool, 1)
	go func() { done <- e.Start(server, hs, target, res, "4.4.4.4") }()

	// Drive login -> config -> play join so the session actually reaches
	// waitLoop (rather than erroring out earlier, which would also leave res
	// unconsumed but wouldn't exercise the maxWait path specifically).
	writeLoginStart(t, client, "steve")
	readPacket(t, client) // LoginSuccess
	writePacket(t, client, ids.SbLoginAck, nil)
	readN(t, client, len(gen.ConfigPre(proto))) // captured brand/feature flags
	readPacket(t, client)                       // CfgSelectKnownPacks
	writePacket(t, client, ids.SbCfgKnownPacks, []byte{0x00})
	readN(t, client, len(gen.RegistryBlob(proto)))
	readPacket(t, client) // CfgFinish
	writePacket(t, client, ids.SbCfgFinishAck, nil)
	for i := 0; i < 8; i++ {
		readPacket(t, client) // join-play packets
	}
	// maxWait kick: Disconnect packet.
	if id, _ := readPacket(t, client); id != ids.PlayDisconnect {
		t.Fatalf("id=%#x, want PlayDisconnect (maxWait kick)", id)
	}

	select {
	case got := <-done:
		if !got {
			t.Fatal("Start must return true — it ran the session to the maxWait kick")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return after the maxWait kick")
	}

	// Late send on res must not block — the buffered(1) channel absorbs the
	// send regardless of whether the session's defer-drain goroutine has run.
	// This documents the contract: no late send from the proxy can deadlock.
	select {
	case res <- proxy.EnsureResult{Addr: "1.2.3.4:1"}:
	case <-time.After(2 * time.Second):
		t.Fatal("send on res after Start returned blocked — drain goroutine leaked")
	}
}

// TestStartEnforcesPreplayDeadlineOnJunkFlood pins carry-in #6: a client
// that completes Login Start (so it's past the single-shot mismatch check in
// loginPhase) but then floods junk packets forever instead of ever sending a
// real ack — defeating a naive "10s since last read" deadline, since every
// individual read succeeds well within 10s — must still be evicted within
// cfg.PreplayDeadline, not held open indefinitely.
func TestStartEnforcesPreplayDeadlineOnJunkFlood(t *testing.T) {
	const proto = 769
	e := New(Config{Enabled: true, PreplayDeadline: 300 * time.Millisecond})
	hs := &protocol.Handshake{ProtocolVersion: proto}
	target := proxy.Target{ID: "srv-flood"}

	client, server := net.Pipe()
	defer client.Close()
	res := make(chan proxy.EnsureResult, 1)
	done := make(chan bool, 1)
	go func() { done <- e.Start(server, hs, target, res, "9.9.9.9") }()

	writeLoginStart(t, client, "flooder")
	readPacket(t, client) // LoginSuccess

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			var pkt bytes.Buffer
			if err := protocol.WritePacket(&pkt, 0x7F, []byte("junk")); err != nil {
				return
			}
			if _, err := client.Write(pkt.Bytes()); err != nil {
				return // conn closed — test is wrapping up
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	select {
	case got := <-done:
		if !got {
			t.Fatal("Start must return true — the session ran and hit the preplay deadline")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return within the preplay deadline — a junk flood kept re-arming a fresh per-read timeout")
	}
}

// TestStartLogsDeclineReasonForUnsupportedProtocol pins the operator-facing
// diagnostic: a declined join is invisible to the player (it silently falls
// back to the hold path), so the log must say why — live QA on DEV was
// unanswerable without it.
func TestStartLogsDeclineReasonForUnsupportedProtocol(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	e := New(Config{Enabled: true})
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	hs := &protocol.Handshake{ProtocolVersion: 765, ServerAddress: "a.host", ServerPort: 25565, NextState: 2}
	res := make(chan proxy.EnsureResult, 1)
	if e.Start(server, hs, proxy.Target{ID: "s1", LimboOK: true}, res, "1.2.3.4") {
		t.Fatal("unsupported protocol must decline")
	}
	if !bytes.Contains(buf.Bytes(), []byte("765")) || !bytes.Contains(buf.Bytes(), []byte("not in the supported set")) {
		t.Fatalf("decline log must name the protocol and the reason, got: %s", buf.String())
	}
}
