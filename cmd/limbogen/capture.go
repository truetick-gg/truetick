package main

// Registry data is CAPTURED from a real server, not derived from data files.
//
// The first cut of this tool built the configuration-phase registry payload out
// of misode/mcmeta JSON plus a hand-maintained list of which registries the game
// network-syncs. Live QA killed that approach: a real 1.21.11 client rejected the
// stream with "Network Protocol Error" because the payload was wrong in three
// independent ways at once — five registries missing entirely (dialog,
// test_environment, test_instance, timeline, zombie_nautilus_variant), one
// registry short an entry (chat_type: 7 vs 8), and float fields coerced to the
// wrong NBT tag (ambient_light as Double where the game sends Float). Every one
// of those is a guess the data files cannot settle.
//
// So we ask the only authority there is: boot the actual server for the version,
// walk its configuration phase as a client that knows no packs (which forces the
// server to inline every registry entry — exactly what the limbo must send), and
// record the bytes it sends. The blob we embed is then, by construction, what the
// client already accepts from a real server every day.

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"strings"
	"time"

	"mchost/internal/protocol"
	"mchost/internal/provision"
)

// captureConn speaks just enough of the client side of the protocol to reach the
// end of the configuration phase, including the compression the server switches
// on right after login (our limbo never compresses, but a real server does).
type captureConn struct {
	c          net.Conn
	compressed bool
}

func (k *captureConn) write(id int, body []byte) error {
	var inner bytes.Buffer
	if err := protocol.WriteVarInt(&inner, id); err != nil {
		return err
	}
	inner.Write(body)
	var out bytes.Buffer
	if k.compressed {
		var payload bytes.Buffer
		_ = protocol.WriteVarInt(&payload, 0) // below threshold → stored uncompressed
		payload.Write(inner.Bytes())
		_ = protocol.WriteVarInt(&out, payload.Len())
		out.Write(payload.Bytes())
	} else {
		_ = protocol.WriteVarInt(&out, inner.Len())
		out.Write(inner.Bytes())
	}
	_, err := k.c.Write(out.Bytes())
	return err
}

// read returns the packet id and the body AFTER the id varint, decompressing if
// the server has switched compression on.
func (k *captureConn) read() (int, []byte, error) {
	n, _, err := protocol.ReadVarInt(k.c)
	if err != nil {
		return 0, nil, err
	}
	if n <= 0 || n > 1<<24 {
		return 0, nil, fmt.Errorf("bad packet length %d", n)
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(k.c, raw); err != nil {
		return 0, nil, err
	}
	r := bytes.NewReader(raw)
	if k.compressed {
		size, _, err := protocol.ReadVarInt(r)
		if err != nil {
			return 0, nil, err
		}
		if size > 0 {
			zr, err := zlib.NewReader(r)
			if err != nil {
				return 0, nil, err
			}
			dec, err := io.ReadAll(zr)
			if err != nil {
				return 0, nil, err
			}
			r = bytes.NewReader(dec)
		}
	}
	id, _, err := protocol.ReadVarInt(r)
	if err != nil {
		return 0, nil, err
	}
	body := make([]byte, r.Len())
	_, _ = io.ReadFull(r, body)
	return id, body, nil
}

// capturePort is the host port the throwaway capture servers bind to. One
// version is captured at a time, so a single fixed port is enough.
const capturePort = 25599

// capIDs are the packet numbers the capture client needs for one protocol
// (resolved from minecraft-data — the same source as the generated tables).
type capIDs struct {
	LoginSuccess, SbLoginAck             int
	CfgSelectKnownPacks, SbCfgKnownPacks int
	CfgRegistryData, CfgFinish           int
}

// captureResult is one version's ground truth: the server's ENTIRE
// configuration-phase output, split around the Select Known Packs handshake.
//
// Registry Data alone is not enough — that mistake cost one live-QA round. A
// real 1.21.11 server also sends Feature Flags and a 29 KB Update Tags packet in
// this phase, and a client that never receives them cannot finish building its
// registries: it drops the connection with "Network Protocol Error".
//
//	Pre  — everything before Select Known Packs (server brand, feature flags).
//	Post — everything after the client answers, up to Finish Configuration
//	       (all Registry Data packets, then Update Tags).
//
// The limbo sends Pre, then its OWN empty Select Known Packs (so the client
// declares it shares no packs with us, exactly as the capture client did), then
// Post. That keeps the payload coherent: the client expects every registry entry
// inline, and inline is what we captured.
type captureResult struct {
	Pre          []byte
	Post         []byte
	Registries   []string
	DimTypeIndex int // index of minecraft:the_end in the dimension_type registry, as sent
}

// captureRegistries walks a live server's configuration phase and records the
// Registry Data packets verbatim (re-framed uncompressed, since the limbo does
// not compress). ids supplies the clientbound packet numbers for this protocol.
func captureRegistries(addr string, proto int, ids capIDs) (*captureResult, error) {
	c, err := net.DialTimeout("tcp", addr, 15*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(90 * time.Second))
	k := &captureConn{c: c}

	var hs bytes.Buffer
	_ = protocol.WriteVarInt(&hs, proto)
	_ = protocol.WriteString(&hs, "127.0.0.1")
	_ = binary.Write(&hs, binary.BigEndian, uint16(25565))
	_ = protocol.WriteVarInt(&hs, 2) // login intent
	if err := k.write(0x00, hs.Bytes()); err != nil {
		return nil, err
	}
	var ls bytes.Buffer
	_ = protocol.WriteString(&ls, "limbogen")
	ls.Write(make([]byte, 16)) // offline uuid
	if err := k.write(0x00, ls.Bytes()); err != nil {
		return nil, err
	}

	res := &captureResult{DimTypeIndex: -1}
	var pre, post bytes.Buffer
	state := "login"
	seenKnownPacks := false
	for {
		id, body, err := k.read()
		if err != nil {
			return nil, fmt.Errorf("proto %d: %w", proto, err)
		}
		if state == "login" {
			switch id {
			case 0x03: // Set Compression
				k.compressed = true
			case ids.LoginSuccess:
				if err := k.write(ids.SbLoginAck, nil); err != nil {
					return nil, err
				}
				state = "config"
			case 0x00: // login disconnect
				return nil, fmt.Errorf("proto %d: server refused login: %s", proto, string(body))
			}
			continue
		}
		switch id {
		case ids.CfgSelectKnownPacks:
			// The limbo sends its own (empty) Select Known Packs, so the
			// server's is NOT recorded — but everything it sent before it is.
			seenKnownPacks = true
			// Tell the server we know NO packs: it then inlines every registry
			// entry — the exact payload the limbo has to be able to send.
			if err := k.write(ids.SbCfgKnownPacks, []byte{0x00}); err != nil {
				return nil, err
			}
		case ids.CfgFinish:
			// The limbo sends Finish Configuration itself (it must know when the
			// stream ends), so it is not recorded either.
			if res.DimTypeIndex < 0 {
				return nil, fmt.Errorf("proto %d: server never sent minecraft:the_end in dimension_type", proto)
			}
			if post.Len() == 0 {
				return nil, fmt.Errorf("proto %d: captured no post-known-packs configuration data", proto)
			}
			res.Pre, res.Post = pre.Bytes(), post.Bytes()
			return res, nil
		default:
			if id == ids.CfgRegistryData {
				name, dimIdx, err := registryName(body)
				if err != nil {
					return nil, fmt.Errorf("proto %d: %w", proto, err)
				}
				res.Registries = append(res.Registries, name)
				if name == "minecraft:dimension_type" {
					res.DimTypeIndex = dimIdx
				}
			}
			// Record everything else the server says in this phase, verbatim and
			// in order: brand, feature flags, registry data, update tags, …
			dst := &pre
			if seenKnownPacks {
				dst = &post
			}
			if err := protocol.WritePacket(dst, id, body); err != nil {
				return nil, err
			}
		}
	}
}

// registryName reads a Registry Data body's registry identifier and, for the
// dimension_type registry, the index of minecraft:the_end in the entry order the
// server used (the play-phase Login packet references dimensions by that index).
func registryName(body []byte) (string, int, error) {
	r := bytes.NewReader(body)
	name, err := protocol.ReadString(r)
	if err != nil {
		return "", -1, err
	}
	if name != "minecraft:dimension_type" {
		return name, -1, nil
	}
	n, _, err := protocol.ReadVarInt(r)
	if err != nil {
		return "", -1, err
	}
	idx := -1
	for i := 0; i < n; i++ {
		entry, err := protocol.ReadString(r)
		if err != nil {
			return "", -1, err
		}
		if entry == "minecraft:the_end" {
			idx = i
		}
		has, err := r.ReadByte()
		if err != nil {
			return "", -1, err
		}
		if has == 1 {
			if err := skipNBT(r); err != nil {
				return "", -1, err
			}
		}
	}
	return name, idx, nil
}

// skipNBT advances r past one nameless-root network NBT value.
func skipNBT(r *bytes.Reader) error {
	id, err := r.ReadByte()
	if err != nil {
		return err
	}
	return skipNBTPayload(r, id)
}

func skipNBTPayload(r *bytes.Reader, id byte) error {
	switch id {
	case 0: // End
	case 1:
		_, err := r.ReadByte()
		return err
	case 2:
		return discard(r, 2)
	case 3, 5:
		return discard(r, 4)
	case 4, 6:
		return discard(r, 8)
	case 7, 11, 12: // Byte/Int/Long array
		var n int32
		if err := binary.Read(r, binary.BigEndian, &n); err != nil {
			return err
		}
		size := int64(n)
		switch id {
		case 11:
			size *= 4
		case 12:
			size *= 8
		}
		return discard(r, size)
	case 8: // String
		var n uint16
		if err := binary.Read(r, binary.BigEndian, &n); err != nil {
			return err
		}
		return discard(r, int64(n))
	case 9: // List
		elem, err := r.ReadByte()
		if err != nil {
			return err
		}
		var n int32
		if err := binary.Read(r, binary.BigEndian, &n); err != nil {
			return err
		}
		for i := int32(0); i < n; i++ {
			if err := skipNBTPayload(r, elem); err != nil {
				return err
			}
		}
	case 10: // Compound
		for {
			t, err := r.ReadByte()
			if err != nil {
				return err
			}
			if t == 0 {
				return nil
			}
			var nl uint16
			if err := binary.Read(r, binary.BigEndian, &nl); err != nil {
				return err
			}
			if err := discard(r, int64(nl)); err != nil {
				return err
			}
			if err := skipNBTPayload(r, t); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unknown nbt tag %d", id)
	}
	return nil
}

func discard(r *bytes.Reader, n int64) error {
	_, err := io.CopyN(io.Discard, r, n)
	return err
}

// --- the server under capture ---

// captureImage is the itzg image the capture server for mcVersion runs on: the
// same JRE tag provisioning gives a fleet server of that version. 26.x needs
// Java 25, and itzg's floating :latest tag promises no particular JRE.
func captureImage(mcVersion string) string {
	return "itzg/minecraft-server:java" + provision.JavaRuntimeForVersion(mcVersion)
}

// bootServer starts a throwaway itzg Paper server for mcVersion and returns its
// container name and host address once it is accepting players. Paper (not
// vanilla) on purpose: it is what the fleet runs, so the registries we replay are
// the ones the player's client will see again after the transfer.
func bootServer(mcVersion string, hostPort int) (string, string, error) {
	name := fmt.Sprintf("limbogen-%s", strings.ReplaceAll(mcVersion, ".", "-"))
	_ = exec.Command("docker", "rm", "-f", name).Run()
	args := []string{
		"run", "-d", "--name", name,
		"-e", "EULA=TRUE",
		"-e", "TYPE=PAPER",
		"-e", "VERSION=" + mcVersion,
		"-e", "ONLINE_MODE=false",
		"-e", "MEMORY=2G",
		"-e", "LEVEL_TYPE=FLAT", // world gen is not what we are here for
		"-p", fmt.Sprintf("%d:25565", hostPort),
		captureImage(mcVersion),
	}
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("docker run %s: %v: %s", mcVersion, err, out)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", hostPort)
	deadline := time.Now().Add(8 * time.Minute)
	for time.Now().Before(deadline) {
		out, err := exec.Command("docker", "logs", name).CombinedOutput()
		if err == nil && bytes.Contains(out, []byte("Done (")) {
			// itzg installs the newest Paper build it finds (its channel
			// setting is ignored) — record which one this capture came from.
			for _, line := range strings.Split(string(out), "\n") {
				if strings.Contains(line, "running Paper version") {
					log.Printf("limbogen: %s capture server: %s", mcVersion, strings.TrimSpace(line))
					break
				}
			}
			return name, addr, nil
		}
		if err == nil && bytes.Contains(out, []byte("Failed to start the minecraft server")) {
			return name, "", fmt.Errorf("server %s failed to start: %s", mcVersion, tail(out, 400))
		}
		time.Sleep(3 * time.Second)
	}
	return name, "", fmt.Errorf("server %s did not become ready in time", mcVersion)
}

func stopServer(name string) {
	_ = exec.Command("docker", "rm", "-f", name).Run()
}

func tail(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[len(b)-n:])
}
