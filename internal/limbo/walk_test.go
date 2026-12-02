package limbo

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mchost/internal/limbo/gen"
	"mchost/internal/protocol"
	"mchost/internal/proxy"
)

// wire states, as recorded in a dump.
const (
	wireLogin  byte = 0
	wireConfig byte = 1
	wirePlay   byte = 2
)

// wireFrame is one clientbound packet exactly as the engine put it on the
// wire: the packet id VarInt followed by the body.
type wireFrame struct {
	state byte
	label string // our PacketIDs field name, or "captured" for replayed config packets
	frame []byte
}

// TestWalkEverySupportedProtocol runs the real engine (Engine.Start) through a
// whole session for EVERY protocol gen.Supported admits, not just the pinned
// one: login, configuration, the play join, a wait loop long enough to see a
// keepalive, an action-bar tick and a boss-bar sweep, then Transfer; plus a
// denied wake (Disconnect) and a forwarded join (Login Plugin Request). It
// asserts the packet sequence against that protocol's generated id table, so
// a protocol whose table or blobs cannot carry a session fails here.
//
// With LIMBO_WIRE_DUMP=<dir> it also writes every clientbound frame to
// <dir>/<protocol>.bin, for cmd/limbogen's -codeccheck: that decodes each
// frame with the Minecraft jar's own protocol codecs, which is what shows a
// packet LAYOUT is right, not just its framing and id.
func TestWalkEverySupportedProtocol(t *testing.T) {
	protos := gen.SupportedProtocols()
	if len(protos) == 0 {
		t.Fatal("no supported protocols")
	}
	for _, proto := range protos {
		t.Run(fmt.Sprint(proto), func(t *testing.T) {
			frames := walkReady(t, proto)
			frames = append(frames, walkDenied(t, proto)...)
			frames = append(frames, walkForwarded(t, proto)...)
			if dir := os.Getenv("LIMBO_WIRE_DUMP"); dir != "" {
				writeWireDump(t, dir, proto, frames)
			}
		})
	}
}

func walkConfig() Config {
	return Config{
		Enabled:        true,
		MaxWait:        time.Minute,
		KeepAliveEvery: 20 * time.Millisecond,
		TickEvery:      20 * time.Millisecond,
		ReadyPause:     time.Millisecond,
	}
}

// startWalk starts e.Start on one end of a pipe and returns the client end.
func startWalk(t *testing.T, proto int, target proxy.Target, res chan proxy.EnsureResult) (net.Conn, chan bool) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close() })
	hs := &protocol.Handshake{ProtocolVersion: proto, ServerAddress: "walk.truetick.test", ServerPort: 25565, NextState: 2}
	done := make(chan bool, 1)
	go func() { done <- New(walkConfig()).Start(server, hs, target, res, "10.9.8.7") }()
	return client, done
}

// readFrame reads one packet and returns its id and the whole frame (id+body).
func readFrame(t *testing.T, conn net.Conn) (int, []byte) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, body, err := protocol.ReadPacket(conn)
	if err != nil {
		t.Fatalf("read packet: %v", err)
	}
	id, _, err := protocol.ReadVarInt(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("read packet id: %v", err)
	}
	return id, body
}

func loginStartBody(name string) []byte {
	var b bytes.Buffer
	_ = protocol.WriteString(&b, name)
	b.Write(bytes.Repeat([]byte{0x5a}, 16))
	return b.Bytes()
}

// walkToPlay drives login and configuration and the 8-packet play join,
// returning every frame seen on the way.
func walkToPlay(t *testing.T, conn net.Conn, ids gen.PacketIDs) []wireFrame {
	t.Helper()
	var frames []wireFrame
	writePacket(t, conn, ids.SbLoginStart, loginStartBody("steve"))
	id, f := readFrame(t, conn)
	if id != ids.LoginSuccess {
		t.Fatalf("login: id %#x, want LoginSuccess %#x", id, ids.LoginSuccess)
	}
	frames = append(frames, wireFrame{wireLogin, "LoginSuccess", f})
	writePacket(t, conn, ids.SbLoginAck, nil)

	sawKnownPacks := false
config:
	for {
		id, f := readFrame(t, conn)
		label := "captured"
		switch id {
		case ids.CfgSelectKnownPacks:
			if !sawKnownPacks {
				label, sawKnownPacks = "CfgSelectKnownPacks", true
				frames = append(frames, wireFrame{wireConfig, label, f})
				writePacket(t, conn, ids.SbCfgKnownPacks, []byte{0x00})
				continue
			}
		case ids.CfgFinish:
			if !sawKnownPacks {
				t.Fatal("config: Finish Configuration before Select Known Packs")
			}
			frames = append(frames, wireFrame{wireConfig, "CfgFinish", f})
			writePacket(t, conn, ids.SbCfgFinishAck, nil)
			break config
		case ids.CfgRegistryData:
			label = "CfgRegistryData"
		}
		frames = append(frames, wireFrame{wireConfig, label, f})
		if len(frames) > 64 {
			t.Fatal("config: no Finish Configuration after 64 packets")
		}
	}
	join := []struct {
		label string
		id    int
	}{
		{"PlayLogin", ids.PlayLogin}, {"PlayGameEvent", ids.PlayGameEvent},
		{"PlayChunkCenter", ids.PlayChunkCenter}, {"PlayChunkData", ids.PlayChunkData},
		{"PlaySyncPos", ids.PlaySyncPos}, {"PlayTitle", ids.PlayTitle},
		{"PlaySubtitle", ids.PlaySubtitle}, {"PlayBossBar", ids.PlayBossBar},
	}
	for i, want := range join {
		id, f := readFrame(t, conn)
		if id != want.id {
			t.Fatalf("play join %d: id %#x, want %s %#x", i, id, want.label, want.id)
		}
		frames = append(frames, wireFrame{wirePlay, want.label, f})
	}
	return frames
}

// walkReady: a full session that sees every wait-loop packet kind at least
// once, then gets a ready wake and must end in Transfer.
func walkReady(t *testing.T, proto int) []wireFrame {
	ids, _ := gen.IDs(proto)
	res := make(chan proxy.EnsureResult, 1)
	conn, done := startWalk(t, proto, proxy.Target{ID: "walk-ready"}, res)
	frames := walkToPlay(t, conn, ids)

	seen := map[string]bool{}
	sent := false
	for {
		id, f := readFrame(t, conn)
		var label string
		switch id {
		case ids.PlayKeepAlive:
			label = "PlayKeepAlive"
			writePacket(t, conn, ids.SbPlayKeepAlive, f[len(f)-8:])
		case ids.PlayActionBar:
			label = "PlayActionBar"
		case ids.PlayBossBar:
			label = "PlayBossBar"
		case ids.PlaySound:
			label = "PlaySound"
		case ids.PlayTransfer:
			frames = append(frames, wireFrame{wirePlay, "PlayTransfer", f})
			if !sent {
				t.Fatal("Transfer before the wake was ready")
			}
			select {
			case ok := <-done:
				if !ok {
					t.Fatal("Engine.Start returned false after a full session")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Engine.Start did not return after Transfer")
			}
			return frames
		default:
			t.Fatalf("wait loop: unexpected id %#x", id)
		}
		frames = append(frames, wireFrame{wirePlay, label, f})
		seen[label] = true
		if !sent && seen["PlayKeepAlive"] && seen["PlayActionBar"] && seen["PlayBossBar"] {
			res <- proxy.EnsureResult{Addr: "10.0.0.1:25565"}
			sent = true
		}
	}
}

// walkDenied: a wake that fails must end the session with a play-state
// Disconnect; only that Disconnect is kept (the rest repeats walkReady).
func walkDenied(t *testing.T, proto int) []wireFrame {
	ids, _ := gen.IDs(proto)
	res := make(chan proxy.EnsureResult, 1)
	res <- proxy.EnsureResult{Err: errors.New("walk: wake refused")}
	conn, _ := startWalk(t, proto, proxy.Target{ID: "walk-denied"}, res)
	walkToPlay(t, conn, ids)
	for {
		id, f := readFrame(t, conn)
		if id == ids.PlayDisconnect {
			return []wireFrame{{wirePlay, "PlayDisconnect", f}}
		}
	}
}

// walkForwarded: a join through a network's Velocity proxy starts with our
// Login Plugin Request (velocity:player_info); only that packet is kept.
func walkForwarded(t *testing.T, proto int) []wireFrame {
	ids, _ := gen.IDs(proto)
	res := make(chan proxy.EnsureResult, 1)
	conn, _ := startWalk(t, proto, proxy.Target{ID: "walk-fwd", ForwardingSecret: []byte("walk-secret")}, res)
	writePacket(t, conn, ids.SbLoginStart, loginStartBody("steve"))
	id, f := readFrame(t, conn)
	if id != loginPluginRequestID {
		t.Fatalf("forwarded login: id %#x, want Login Plugin Request %#x", id, loginPluginRequestID)
	}
	return []wireFrame{{wireLogin, "LoginPluginRequest", f}}
}

// writeWireDump writes frames as: "LIMBOWIRE1", u32 protocol, then per frame
// u8 state, u16 label length, label, u32 frame length, frame (big-endian).
func writeWireDump(t *testing.T, dir string, proto int, frames []wireFrame) {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("LIMBOWIRE1")
	_ = binary.Write(&b, binary.BigEndian, uint32(proto))
	for _, f := range frames {
		b.WriteByte(f.state)
		_ = binary.Write(&b, binary.BigEndian, uint16(len(f.label)))
		b.WriteString(f.label)
		_ = binary.Write(&b, binary.BigEndian, uint32(len(f.frame)))
		b.Write(f.frame)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%d.bin", proto))
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d frames to %s", len(frames), path)
}
