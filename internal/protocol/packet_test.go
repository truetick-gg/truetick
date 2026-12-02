package protocol

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// buildHandshake encodes a handshake packet (id 0x00) as a client would send it.
func buildHandshake(addr string, port uint16, nextState int) []byte {
	var body bytes.Buffer
	_ = WriteVarInt(&body, 0x00) // packet id
	_ = WriteVarInt(&body, 765)  // protocol version
	_ = WriteVarInt(&body, len(addr))
	body.WriteString(addr)
	p := make([]byte, 2)
	binary.BigEndian.PutUint16(p, port)
	body.Write(p)
	_ = WriteVarInt(&body, nextState)

	var pkt bytes.Buffer
	_ = WriteVarInt(&pkt, body.Len()) // length prefix
	pkt.Write(body.Bytes())
	return pkt.Bytes()
}

func TestReadPacketAndParseHandshake(t *testing.T) {
	wire := buildHandshake("play.example.host", 25565, 2)
	r := bytes.NewReader(wire)

	raw, body, err := ReadPacket(r)
	if err != nil {
		t.Fatalf("ReadPacket: %v", err)
	}
	if !bytes.Equal(raw, wire) {
		t.Fatalf("raw bytes not preserved:\n got % x\nwant % x", raw, wire)
	}

	hs, err := ParseHandshake(body)
	if err != nil {
		t.Fatalf("ParseHandshake: %v", err)
	}
	if hs.ServerAddress != "play.example.host" || hs.ServerPort != 25565 || hs.NextState != 2 {
		t.Fatalf("bad handshake: %+v", hs)
	}
}

// Forge (FML) and BungeeCord/Velocity legacy forwarding append NUL-delimited
// payloads to the server address. The clean hostname is everything before the
// first NUL — routing must match on that, not the raw suffixed string.
func TestParseHandshakeStripsForwardingMarker(t *testing.T) {
	cases := map[string]string{
		"forge FML":       "sky-factory.truetick.gg\x00FML\x00",
		"forge FML2":      "sky-factory.truetick.gg\x00FML2\x00",
		"forge FML3":      "sky-factory.truetick.gg\x00FML3\x00",
		"bungee forward":  "play.example.host\x00127.0.0.1\x00uuid\x00props",
		"plain unchanged": "play.example.host",
	}
	for name, addr := range cases {
		t.Run(name, func(t *testing.T) {
			_, body, err := ReadPacket(bytes.NewReader(buildHandshake(addr, 25565, 2)))
			if err != nil {
				t.Fatalf("ReadPacket: %v", err)
			}
			hs, err := ParseHandshake(body)
			if err != nil {
				t.Fatalf("ParseHandshake: %v", err)
			}
			if hs.ServerAddress != "play.example.host" && hs.ServerAddress != "sky-factory.truetick.gg" {
				t.Fatalf("marker not stripped: %q", hs.ServerAddress)
			}
		})
	}
}

// buildHandshakeVer builds a handshake wire packet with an explicit protocol
// version, mirroring the handshake() helper in internal/proxy/proxy_test.go
// (renamed here to avoid colliding with the buildHandshake helper above).
func buildHandshakeVer(t *testing.T, pv int, addr string, port uint16, nextState int) []byte {
	t.Helper()
	var body bytes.Buffer
	if err := WriteVarInt(&body, 0x00); err != nil {
		t.Fatal(err)
	}
	if err := WriteVarInt(&body, pv); err != nil {
		t.Fatal(err)
	}
	if err := WriteString(&body, addr); err != nil {
		t.Fatal(err)
	}
	p := make([]byte, 2)
	binary.BigEndian.PutUint16(p, port)
	body.Write(p)
	if err := WriteVarInt(&body, nextState); err != nil {
		t.Fatal(err)
	}
	var pkt bytes.Buffer
	if err := WriteVarInt(&pkt, body.Len()); err != nil {
		t.Fatal(err)
	}
	pkt.Write(body.Bytes())
	return pkt.Bytes()
}

// mustParse reads one packet off the wire and parses it as a handshake,
// failing the test on any error.
func mustParse(t *testing.T, wire []byte) *Handshake {
	t.Helper()
	_, body, err := ReadPacket(bytes.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	hs, err := ParseHandshake(body)
	if err != nil {
		t.Fatal(err)
	}
	return hs
}

func TestWritePacketRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	body := []byte{0x01, 0x02, 0x03}
	if err := WritePacket(&buf, 0x2B, body); err != nil {
		t.Fatal(err)
	}
	_, got, err := ReadPacket(&buf)
	if err != nil {
		t.Fatal(err)
	}
	// body returned by ReadPacket includes the id varint
	wantID, _, _ := ReadVarInt(bytes.NewReader(got))
	if wantID != 0x2B || !bytes.HasSuffix(got, body) {
		t.Fatalf("round-trip mismatch: id=%#x body=%v", wantID, got)
	}
}

func TestParseHandshakeAddressExtra(t *testing.T) {
	// vanilla: no NUL tail
	hs := mustParse(t, buildHandshakeVer(t, 766, "play.example.com", 25565, 2))
	if hs.AddressExtra != "" {
		t.Fatalf("vanilla handshake must have empty AddressExtra, got %q", hs.AddressExtra)
	}
	// Forge/FML marker survives into AddressExtra, ServerAddress stays clean
	hs = mustParse(t, buildHandshakeVer(t, 766, "play.example.com\x00FML3\x00", 25565, 2))
	if hs.ServerAddress != "play.example.com" {
		t.Fatalf("ServerAddress = %q", hs.ServerAddress)
	}
	if hs.AddressExtra == "" {
		t.Fatal("FML tail must be preserved in AddressExtra")
	}
}
