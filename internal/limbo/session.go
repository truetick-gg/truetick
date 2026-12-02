package limbo

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"time"

	"mchost/internal/limbo/gen"
	"mchost/internal/limbo/nbt"
	"mchost/internal/protocol"
	"mchost/internal/proxy"
)

// session holds one joining player's limbo takeover: the raw conn (handshake
// already consumed by proxy.Handle), the resolved target/wake-result channel
// it's parked in front of, and the packet-id table for the client's protocol
// version. run drives login -> config -> play -> wait; the phase methods
// below are individually testable (each takes conn from where the previous
// phase left it and returns an error to abort the session).
type session struct {
	conn net.Conn
	hs   *protocol.Handshake
	t    proxy.Target
	res  <-chan proxy.EnsureResult
	ids  gen.PacketIDs
	cfg  Config

	name  string
	uuid  [16]byte
	start time.Time

	// sessionID is the engine's per-process session UUID, sent in Login
	// Success from protocol 776 on (loginSuccessBody).
	sessionID [16]byte

	// phaseDeadline is the absolute hard bound (Task E6 carry-in) on the
	// combined login+configuration phases: armPreplayDeadline floors every
	// per-read AND per-write deadline at this time (final-review fix wave,
	// 2026-07-14 — see armPreplayDeadline's doc), so a client that dribbles
	// packets fast enough to keep beating each individual 10s deadline still
	// can't hold a per-IP session slot past this point. Zero value (session
	// built directly by the phase-level tests in session_test.go, not through
	// Engine.Start) disables the floor — armPreplayDeadline then behaves
	// exactly like the old unconditional "now + 10s".
	phaseDeadline time.Time

	// playPhase flips true (run(), just before waitLoop) once joinPlay has
	// finished parking the client — see sendPacket's doc for what it gates.
	playPhase bool

	// resConsumed records whether waitLoop's ready case read s.res, so
	// Engine.Start knows whether it still needs to drain res itself after
	// run() returns (Task E6 carry-in). Only ever written from within run()'s
	// single goroutine (waitLoop's select), and only read by Start after
	// run() has returned — no concurrent access, no mutex needed.
	resConsumed bool

	// pulseHigh is vestigial: the boss bar now sweeps (pulseBossBar) instead of
	// alternating between two values. Kept so the field's tests keep compiling.
	pulseHigh bool
}

// The wait-loop boss bar is an indeterminate sweep: it fills over sweepCycle and
// starts again, refreshed every sweepStep. It shows that something is happening,
// never how far along it is — a starting server has no honest percentage (the
// only real number here is the elapsed time in the actionbar).
const (
	sweepCycle = 2 * time.Second
	sweepStep  = 100 * time.Millisecond
)

// armPreplayDeadline sets conn's read AND write deadlines to 10s from now,
// floored at s.phaseDeadline when that's earlier (Task E6 carry-in: the
// pre-play total bound). Without this floor, loginPhase and awaitPacket's
// "10s from now, per op" would let a client that sends junk fast enough
// hold a per-IP session slot indefinitely — every individual read would
// succeed inside its own fresh 10s window forever. armPreplayDeadline is
// called before every pre-play read (loginPhase, awaitPacket, which
// configPhase also calls); waitLoop's own reader goroutine sets its 35s
// deadline directly and is intentionally NOT bounded by phaseDeadline — it
// has its own bound (cfg.MaxWait).
//
// Both directions (final-review fix wave, 2026-07-14 — renamed from
// armReadDeadline, which set the read side only): every pre-play clientbound
// send (loginPhase's Login Success; configPhase's Select Known Packs, the
// raw ~230KB RegistryBlob write, and Finish Configuration) immediately
// follows a call to armPreplayDeadline — either directly, in loginPhase, or
// via the last iteration of awaitPacket's read loop, which configPhase's two
// awaitPacket calls cover transitively — so arming conn.SetDeadline (not
// just SetReadDeadline) here bounds those writes too, for free, with the
// same floored value reads already got. Before this fix NO clientbound write
// anywhere in the session carried a deadline: a client that completed the
// reads honestly and then simply stopped reading (e.g. advertising a zero
// TCP window) could block the RegistryBlob write forever, holding a per-IP
// session slot, a MaxConns slot, and the woken server's Track(+1) open
// indefinitely — unbounded metered billing on the victim owner. Read
// behavior is byte-for-byte unchanged: this is the same "now+10s floored at
// phaseDeadline" value as before, now just applied to both directions of the
// same conn instead of one.
func (s *session) armPreplayDeadline() {
	d := time.Now().Add(10 * time.Second)
	if !s.phaseDeadline.IsZero() && s.phaseDeadline.Before(d) {
		d = s.phaseDeadline
	}
	_ = s.conn.SetDeadline(d)
}

// sendPacket frames one packet (via protocol.WritePacket) into a buffer and
// puts it on the wire with a single conn.Write. protocol.WritePacket writes
// length / id / body as separate Writes, and for an empty body the final
// Write is zero-length — net.Pipe (used by the phase tests) blocks a
// zero-length Write on a reader rendezvous, which deadlocks the session
// against a peer that has already read the whole packet (empty-body packets
// like CfgFinish). One buffered write sidesteps that class entirely and
// costs a single syscall on a real socket.
//
// Write deadline (Fix 1, final-review fix wave 2026-07-14): pre-play sends
// (loginPhase, configPhase, joinPlay — s.playPhase still false) rely on the
// deadline armPreplayDeadline already set on conn before the read that
// preceded them (see armPreplayDeadline's doc) and do nothing extra here.
// Once s.playPhase is true (set by run() right before waitLoop), every send
// arms its own bounded write deadline first (cfg.writeTimeout(), default
// 10s, NOT floored at phaseDeadline — phaseDeadline only bounds the pre-play
// total, and by play phase it may already be far in the past for a
// long-MaxWait session): without this, a client that stops reading mid-wait
// (keepalive/actionbar/bossbar/sound/Transfer/kick) could block a send
// forever, holding the session — and the woken server's Track(+1) — open
// indefinitely.
func (s *session) sendPacket(id int, body []byte) error {
	if s.playPhase {
		_ = s.conn.SetWriteDeadline(time.Now().Add(s.cfg.writeTimeout()))
	}
	var pkt bytes.Buffer
	if err := protocol.WritePacket(&pkt, id, body); err != nil {
		return err
	}
	_, err := s.conn.Write(pkt.Bytes())
	return err
}

// loginPhase reads Login Start, replies Login Success, and awaits Login
// Acknowledged. The conn arrives with the handshake already consumed and
// Login Start UNREAD; a stale read-deadline may still be armed by the proxy's
// handshake-timeout guard, so every read here sets its own deadline first.
//
// Always offline: no encryption request, no compression, no Mojang call. The
// real authentication happens against the REAL server after the client is
// Transferred off limbo (spec §3.1) — limbo itself never needs to prove the
// player's identity, it only needs a name/uuid to render a session.
//
// Forwarded sessions (server-networks phase 1c, len(s.t.ForwardingSecret) >
// 0 — set only for a network-member backend reached via the network's own
// Velocity proxy, proxy.Target's doc): the connection here is really
// Velocity-acting-as-client, not the player directly, and Velocity's own
// Login Start carries whatever the PLAYER typed, which limbo has no way to
// verify on its own. Between reading Login Start and sending Login Success,
// forwardingExchange runs Velocity's modern-forwarding handshake and — on
// success — overwrites s.name/s.uuid with the verified forwarded identity,
// so the Login Success sent below always carries the identity Velocity
// itself vouches for, never the unverified Login Start fields. A
// non-forwarded session (len(s.t.ForwardingSecret) == 0 — direct join, or a
// resolved path that never set t.ForwardingSecret) skips this entirely and
// is byte-for-byte the pre-networks behavior.
func (s *session) loginPhase() error {
	s.armPreplayDeadline()
	_, body, err := protocol.ReadPacket(s.conn)
	if err != nil {
		return err
	}
	r := bytes.NewReader(body)
	if id, _, err := protocol.ReadVarInt(r); err != nil || id != s.ids.SbLoginStart {
		return fmt.Errorf("expected Login Start, got %#x", id)
	}
	if s.name, err = protocol.ReadString(r); err != nil {
		return err
	}
	if _, err = io.ReadFull(r, s.uuid[:]); err != nil {
		return err
	}
	if len(s.t.ForwardingSecret) > 0 {
		if err := s.forwardingExchange(); err != nil {
			return err
		}
	}
	if err := s.sendPacket(s.ids.LoginSuccess, s.loginSuccessBody()); err != nil {
		return err
	}
	return s.awaitPacket(s.ids.SbLoginAck)
}

// forwardingMsgID is the plugin-message id we put on our own Login Plugin
// Request and expect Velocity to echo back in its Login Plugin Response.
// Fixed rather than incrementing: forwardingExchange only ever has one
// request in flight per session, so there's nothing to correlate against —
// real Velocity traffic captured in the spike used msgID=1 for the same
// single-request reason (spike journal 1c §129).
//
// forwardingRequestedVersion=1 asks for the baseline forwarding version;
// S1c-A confirmed live that Velocity's findForwardingVersion answers a v1
// request with actualVersion=1 (spike journal 1c §74-76, §156-165) and that
// the identity payload's shape (and thus parseForwardingPayload) is
// identical for the client protocols limbo actually serves today
// (gen.Supported) whether we ask for v1 or v4 — v4 only grows the payload
// for a client-carried IdentifiedKey, which limbo's login never uses.
const (
	forwardingMsgID            = 1
	forwardingRequestedVersion = 1
)

// forwardingExchange runs Velocity's modern-forwarding login handshake
// (spike journal 1c S1c-A): send a Login Plugin Request for
// velocity:player_info, read the serverbound Login Plugin Response
// ([varint msgID][bool understood][data...] — mcdata's
// packet_login_plugin_response {messageId,data:option<restBuffer>}, spike
// journal 1c §101-105), and on a verified response overwrite s.name/s.uuid
// with the forwarded identity.
//
// Two ways this ends the session instead of reaching Login Success:
// understood=false (the proxy didn't answer the channel — e.g. forwarding
// disabled on the proxy side) and a failed verifyAndParse (bad HMAC, or a
// malformed payload). Both matter because Velocity itself provides no
// second check: spike journal 1c §170-192 confirmed live that Velocity's
// LoginSessionHandler only gates on "did the backend answer the forwarding
// request at all," never on whether the backend's own subsequent Login
// Success actually matches what was forwarded — so this verification is the
// entire barrier against a spoofed identity reaching limbo. verifyAndParse's
// errors never include the secret or the raw payload bytes (only field
// names like "read version"/"hmac verification failed"), and this function
// does not log anything itself — the caller (run()) already logs the
// server id + this error via one log.Printf, so a benign transient failure
// (e.g. a first-boot proxy caught mid-write on its forwarding.secret file,
// review note on Task 2) never risks leaking secret material into the logs.
func (s *session) forwardingExchange() error {
	if err := s.sendPacket(loginPluginRequestID, buildPluginRequest(forwardingMsgID, forwardingRequestedVersion)); err != nil {
		return err
	}

	s.armPreplayDeadline()
	_, body, err := protocol.ReadPacket(s.conn)
	if err != nil {
		return err
	}
	r := bytes.NewReader(body)
	if id, _, err := protocol.ReadVarInt(r); err != nil || id != loginPluginResponseID {
		return fmt.Errorf("expected Login Plugin Response, got %#x", id)
	}
	if _, _, err := protocol.ReadVarInt(r); err != nil { // echoed msgID — one request in flight, nothing to correlate
		return err
	}
	understood, err := readBool(r)
	if err != nil {
		return err
	}
	if !understood {
		return errors.New("forwarding: proxy did not understand velocity:player_info")
	}
	data := make([]byte, r.Len())
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}

	fwd, err := verifyAndParse(s.t.ForwardingSecret, data)
	if err != nil {
		return fmt.Errorf("forwarding: %w", err)
	}
	s.name, s.uuid = fwd.Name, fwd.UUID
	return nil
}

// loginSuccessBody builds the Login Success (mcdata "packet_success") body:
// echoed uuid, echoed name, zero properties. Offline: we never request
// encryption, so the client never contacts Mojang — the REAL server does
// full auth after the Transfer (spec §3.1).
//
// Version branch (Fix 2, final-review fix wave 2026-07-14): comparing
// limbogen-cache/protocol-1.20.5.json / protocol-1.21.1.json (protocols
// 766/767) against protocol-1.21.3.json and later (768+),
// login.toClient.types.packet_success carries a trailing strictErrorHandling
// bool at 766/767 that 768+ dropped. Only protocol 769 is QA-supported today
// (gen.Supported), so this branch is currently dead on the live path, but
// Task E8's QA promotion flips supportedProtocols entries to true without
// touching this file — a 766/767 client would otherwise get a Login Success
// one byte short of what it expects and desync immediately on the next
// packet. false = lenient error handling (limbo never needs the client to
// enforce strict protocol-error parsing against it).
//
// Version branch (776, 26.2): ClientboundLoginFinishedPacket in Mojang's 26.2
// server jar (sha1 823e2250d24b3ddac457a60c92a6a941943fcd6a) carries a sessionId
// UUID after the game profile. A vanilla server sends one random UUID per
// process and the 26.2 client only passes it to its telemetry, so the limbo
// sends its engine's own (Engine.sessionID).
func (s *session) loginSuccessBody() []byte {
	var b bytes.Buffer
	b.Write(s.uuid[:])
	_ = protocol.WriteString(&b, s.name)
	_ = protocol.WriteVarInt(&b, 0) // properties: empty array
	if s.hs.ProtocolVersion <= 767 {
		putBool(&b, false) // strictErrorHandling — 766/767 only
	}
	if s.hs.ProtocolVersion >= 776 {
		b.Write(s.sessionID[:]) // session id — 776+ (26.2)
	}
	return b.Bytes()
}

// configPhase replays a real server's configuration phase, captured verbatim
// (cmd/limbogen): first what it says before Select Known Packs (server brand,
// feature flags), then our OWN empty Select Known Packs — the client then knows
// it shares no packs with us and expects every registry entry inline, which is
// exactly how the capture was taken — then the client's answer, then everything
// the real server says after it: all Registry Data packets AND Update Tags.
//
// Update Tags is not optional. Sending registries without it is what made a real
// 1.21.11 client drop the connection with "Network Protocol Error": it cannot
// finish building its registries from entries alone.
func (s *session) configPhase() error {
	proto := s.hs.ProtocolVersion
	if _, err := s.conn.Write(gen.ConfigPre(proto)); err != nil {
		return err
	}
	var kp bytes.Buffer
	_ = protocol.WriteVarInt(&kp, 0) // we know no packs -> every registry entry carries inline NBT
	if err := s.sendPacket(s.ids.CfgSelectKnownPacks, kp.Bytes()); err != nil {
		return err
	}
	if err := s.awaitPacket(s.ids.SbCfgKnownPacks); err != nil {
		return err
	}
	if _, err := s.conn.Write(gen.ConfigPost(proto)); err != nil {
		return err
	}
	if err := s.sendPacket(s.ids.CfgFinish, nil); err != nil {
		return err
	}
	return s.awaitPacket(s.ids.SbCfgFinishAck)
}

// awaitPacket reads packets, skipping everything until the wanted id
// arrives. Each read gets its own 10s deadline (armPreplayDeadline), floored
// at s.phaseDeadline — a client that floods junk packets fast enough to
// never let an individual read time out still can't loop here past the
// pre-play bound (Task E6 carry-in): once phaseDeadline passes, the floored
// deadline is already in the past and the very next read fails immediately.
func (s *session) awaitPacket(want int) error {
	for {
		s.armPreplayDeadline()
		_, body, err := protocol.ReadPacket(s.conn)
		if err != nil {
			return err
		}
		id, _, err := protocol.ReadVarInt(bytes.NewReader(body))
		if err != nil {
			return err
		}
		if id == want {
			return nil
		}
	}
}

// run drives the full limbo takeover: login -> configuration -> play join ->
// wait loop. Every phase's error is logged with the server id prefix and
// ends the session; run itself never returns an error because its only
// caller (Engine.Start, Task E6) always reports the session as owned once
// run returns — draining s.res afterwards is the caller's job, not run's.
func (s *session) run() {
	if err := s.loginPhase(); err != nil {
		log.Printf("limbo: %s: login phase: %v", s.t.ID, err)
		return
	}
	if err := s.configPhase(); err != nil {
		log.Printf("limbo: %s: config phase: %v", s.t.ID, err)
		return
	}
	if err := s.joinPlay(); err != nil {
		log.Printf("limbo: %s: join play: %v", s.t.ID, err)
		return
	}
	// Past this point every sendPacket call arms its own bounded write
	// deadline (Fix 1, final-review fix wave 2026-07-14 — see sendPacket's
	// doc): joinPlay's 8 sends stay under the pre-play deadline regime they
	// inherited transitively from configPhase's last armPreplayDeadline call.
	s.playPhase = true
	if err := s.waitLoop(); err != nil {
		log.Printf("limbo: %s: wait loop: %v", s.t.ID, err)
	}
}

// readyReconnectMsg is the ready-case kick text for a forwarded session
// (task 4, spike journal 1c S1c-B, §292-337): honest and non-alarming — the
// server IS ready, the player just needs to reconnect to reach it, exactly
// the same "press reconnect" flow a normal disconnect already gives every
// vanilla client. It deliberately does not read as an error (contrast
// proxy.WakeDenyMessage/SlowWakeMsg, both genuine failures).
const readyReconnectMsg = "Server is ready — reconnect to join."

// waitLoop parks the joined player in the synthetic dimension until the real
// backend's wake resolves (s.res), the operator's MaxWait elapses, or the
// client disconnects — sending the honest heartbeat (keepalive so the
// vanilla client doesn't self-timeout, an actionbar tick showing REAL
// elapsed seconds, a decorative boss-bar pulse) throughout. Exactly one of
// four things ends the loop: ready (boss-bar update + toast sound +
// ReadyPause, then Transfer to the real backend — or, for a forwarded
// session, PlayDisconnect(readyReconnectMsg) instead of Transfer; see the
// ready case below), deny (Disconnect with proxy.WakeDenyMessage), maxWait
// (Disconnect with proxy.SlowWakeMsg), or the
// client leaving first — either the reader goroutine's readErr (a clean
// disconnect/reset) or a send (keepalive/tick) hitting its write deadline
// (Fix 1 + Minor #6, final-review fix wave 2026-07-14: a client that stops
// reading instead of disconnecting looks the same to us, a dead conn, once
// sendPacket's play-phase write deadline expires) — either way the caller's
// Track(-1)/res-drain still runs; the backend keeps waking regardless of
// whether anyone is here to receive it.
func (s *session) waitLoop() error {
	kick := func(msg string) error {
		return s.sendPacket(s.ids.PlayDisconnect, nbt.Text(msg))
	}

	// reader goroutine: drains serverbound packets (keepalive answers,
	// teleport confirms, chat — all ignored) and reports conn death via
	// readErr. Reads and writes on a net.Conn are independent, so this never
	// races waitLoop's sends below; it re-arms its own 35s read deadline
	// every iteration, entirely separate from any deadline the earlier
	// phases set.
	readErr := make(chan error, 1)
	go func() {
		for {
			_ = s.conn.SetReadDeadline(time.Now().Add(35 * time.Second))
			if _, _, err := protocol.ReadPacket(s.conn); err != nil {
				readErr <- err
				return
			}
		}
	}()

	keep := time.NewTicker(s.cfg.keepAliveEvery())
	defer keep.Stop()
	tick := time.NewTicker(s.cfg.tickEvery())
	defer tick.Stop()
	// The boss bar sweeps on its own, faster ticker: a once-a-second bar looks
	// like a stuttering progress bar, a 10 Hz fill looks like a loading
	// animation. The packets are a handful of bytes each.
	sweep := time.NewTicker(sweepStep)
	defer sweep.Stop()
	deadline := time.NewTimer(s.cfg.MaxWait)
	defer deadline.Stop()

	var ka int64
	for {
		select {
		case r := <-s.res:
			s.resConsumed = true
			if r.Err != nil || r.Addr == "" {
				return kick(proxy.WakeDenyMessage(r.Err))
			}
			if err := s.sendBossBar("Ready — moving you in…", 1.0); err != nil {
				return err
			}
			if err := s.sendSound("minecraft:ui.toast.challenge_complete"); err != nil {
				return err
			}
			time.Sleep(s.cfg.readyPause()) // let the player see the full bar
			// Forwarded session (spike journal 1c S1c-B): Transfer is
			// unusable here. Velocity relays a backend's Transfer to the
			// player byte-for-byte, unmodified — it would walk the player
			// straight off the network's proxy onto the real backend's raw
			// address, leaking that address and ending the player's
			// Velocity session (LuckPerms, /server navigation, the network
			// itself — all gone). kick() sends the player through their
			// client's normal reconnect flow instead, which re-enters
			// through the SAME public front door (Velocity -> our resolve
			// -> limbo), keeping the backend address inside our own
			// resolve, never the wire.
			if len(s.t.ForwardingSecret) > 0 {
				return kick(readyReconnectMsg)
			}
			var b bytes.Buffer
			_ = protocol.WriteString(&b, s.hs.ServerAddress)
			_ = protocol.WriteVarInt(&b, int(s.hs.ServerPort))
			return s.sendPacket(s.ids.PlayTransfer, b.Bytes())
		case <-deadline.C:
			return kick(proxy.SlowWakeMsg)
		case <-keep.C:
			ka++
			var b bytes.Buffer
			_ = binary.Write(&b, binary.BigEndian, ka)
			if err := s.sendPacket(s.ids.PlayKeepAlive, b.Bytes()); err != nil {
				return err
			}
		case <-tick.C:
			// Errors returned, not discarded (Minor #6, final-review fix wave
			// 2026-07-14): now that these sends carry a write deadline
			// (s.playPhase, sendPacket's doc), a failed send means the conn
			// is dead or stalled past its budget — return like the keepalive
			// send already does, so the session ends instead of looping
			// forever re-attempting sends on a conn that will never accept
			// them.
			secs := int(time.Since(s.start).Seconds())
			if err := s.sendActionBar(fmt.Sprintf("Waiting %ds", secs)); err != nil {
				return err
			}
		case <-sweep.C:
			if err := s.pulseBossBar(); err != nil { // indeterminate fill sweep — decorative, never presented as progress
				return err
			}
		case err := <-readErr:
			return err // client left; caller's Track(-1) fires, wake continues
		}
	}
}

// sendBossBar updates the wait-loop boss bar (added once during joinPlay via
// bossBarAdd) to title and health: two Boss Bar packets, since the wire
// format only carries one mutation per packet (bossBarUpdate's action
// switch) — title first (action 3, Update Title) then health (action 2,
// Update Health).
func (s *session) sendBossBar(title string, health float32) error {
	uuid := bossBarUUID(s.t.ID)
	if err := s.sendPacket(s.ids.PlayBossBar, bossBarUpdate(uuid, bossBarActionUpdateTitle, 0, title)); err != nil {
		return err
	}
	return s.sendPacket(s.ids.PlayBossBar, bossBarUpdate(uuid, bossBarActionUpdateHealth, health, ""))
}

// pulseBossBar sends one decorative boss-bar Update Health toggling between
// 0.3 and 0.7 each call — purely cosmetic "still alive" motion, never
// presented as real wake progress (hard rule 5: no invented metrics). Real
// elapsed time is the actionbar tick (sendActionBar), not this.
func (s *session) pulseBossBar() error {
	// Indeterminate sweep: the bar fills left to right over sweepCycle and
	// starts over. It is NOT progress — a starting server has no honest
	// percentage to show, only the elapsed seconds the actionbar carries. The
	// earlier version alternated 0.3/0.7 once a second, which read as a broken
	// progress bar ("20%, then 80%?") in live QA; a smooth repeating fill reads
	// as "working" without claiming a number.
	elapsed := time.Since(s.start)
	phase := float64(elapsed%sweepCycle) / float64(sweepCycle)
	return s.sendPacket(s.ids.PlayBossBar, bossBarUpdate(bossBarUUID(s.t.ID), bossBarActionUpdateHealth, float32(phase), ""))
}

// sendActionBar sends the wait-loop's honest elapsed-time heartbeat. Same
// wire shape as Title/Subtitle (play.toClient.types.packet_action_bar =
// {text: anonymousNbt}, limbogen-cache/protocol-1.21.4.json:6589-6597) so
// this reuses titleBody rather than re-encoding the NBT text component.
func (s *session) sendActionBar(text string) error {
	return s.sendPacket(s.ids.PlayActionBar, titleBody(text))
}

// sendSound plays id (e.g. "minecraft:ui.toast.challenge_complete") once, at
// the fixed limbo spawn point, full volume/pitch.
//
// Schema: play.toClient.types.packet_sound_effect
// (limbogen-cache/protocol-1.21.4.json:7239-7275) = {sound: ItemSoundHolder,
// soundCategory: soundSource, x/y/z: i32, volume/pitch: f32, seed: i64}.
//
// ItemSoundHolder is a registryEntryHolder (protocol-1.21.4.json:1171-1180,
// baseName "soundId", otherwise ItemSoundEvent): a leading VarInt where 0
// selects the inline "otherwise" form — ItemSoundEvent = {soundName: string,
// fixedRange: option<f32>} (protocol-1.21.4.json:1155-1169) — instead of a
// registry-index lookup (VarInt N would mean "index N-1 in the sound_event
// registry"). We have no generated sound-event registry, so every sound is
// sent inline: VarInt(0), then soundName, then fixedRange's option-bool
// false (absent).
//
// soundCategory is the plain varint mapper "soundSource"
// (protocol-1.21.4.json:1962-1979): master=0.
//
// x/y/z are block coordinates * 8 (fixed-point); the limbo spawn floor sits
// at block (0, 64, 0) — the same block playLoginBody/syncPositionBody spawn
// the player just above (limboSpawnY=64.0) — so x=0*8, y=64*8=512, z=0*8.
func (s *session) sendSound(id string) error {
	const soundCategoryMaster = 0
	var b bytes.Buffer
	_ = protocol.WriteVarInt(&b, 0) // registryEntryHolder: 0 = inline "otherwise" form
	_ = protocol.WriteString(&b, id)
	putBool(&b, false) // fixedRange: option<f32>, absent
	_ = protocol.WriteVarInt(&b, soundCategoryMaster)
	putI32(&b, 0)   // x: block 0 * 8
	putI32(&b, 512) // y: block 64 * 8
	putI32(&b, 0)   // z: block 0 * 8
	putF32(&b, 1.0) // volume
	putF32(&b, 1.0) // pitch
	putI64(&b, 0)   // seed
	return s.sendPacket(s.ids.PlaySound, b.Bytes())
}
