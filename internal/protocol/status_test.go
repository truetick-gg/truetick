package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestWriteStatusResponseEncodesJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteStatusResponse(&buf, "Sleeping — connect to start", 765, 20); err != nil {
		t.Fatal(err)
	}
	// Packet: [len][id=0x00][string-len][json...]
	_, body, err := ReadPacket(&buf)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	r := bytes.NewReader(body)
	id, _, _ := ReadVarInt(r)
	if id != 0x00 {
		t.Fatalf("status response id = %d, want 0", id)
	}
	js, err := readString(r)
	if err != nil {
		t.Fatalf("readString: %v", err)
	}
	if !strings.Contains(js, "Sleeping") {
		t.Fatalf("motd not in json: %s", js)
	}
}

func TestWriteStatusResponseReportsMaxPlayers(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteStatusResponse(&buf, "Sleeping", 769, 20); err != nil {
		t.Fatal(err)
	}
	_, body, err := ReadPacket(&buf)
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(body)
	_, _, _ = ReadVarInt(r)
	js, err := readString(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(js, `"max":20`) {
		t.Fatalf("max-players not reported: %s", js)
	}
	if !strings.Contains(js, `"online":0`) {
		t.Fatalf("sleeping server must report 0 online: %s", js)
	}
}

func TestWriteStatusResponseEchoesClientProtocol(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteStatusResponse(&buf, "Sleeping", 769, 20); err != nil { // 769 = 1.21.4 client
		t.Fatal(err)
	}
	_, body, err := ReadPacket(&buf)
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(body)
	_, _, _ = ReadVarInt(r)
	js, err := readString(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(js, `"protocol":769`) {
		t.Fatalf("client protocol not echoed: %s", js)
	}
}

type statusDoc struct {
	Description struct {
		Text string `json:"text"`
	} `json:"description"`
	Players struct {
		Max    int `json:"max"`
		Online int `json:"online"`
		Sample []struct {
			Name string `json:"name"`
			ID   string `json:"id"`
		} `json:"sample"`
	} `json:"players"`
	Favicon *string `json:"favicon"`
}

func decodeStatus(t *testing.T, buf *bytes.Buffer) statusDoc {
	t.Helper()
	_, body, err := ReadPacket(buf)
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(body)
	_, _, _ = ReadVarInt(r)
	js, err := readString(r)
	if err != nil {
		t.Fatal(err)
	}
	var d statusDoc
	if err := json.Unmarshal([]byte(js), &d); err != nil {
		t.Fatalf("status is not JSON: %v: %s", err, js)
	}
	return d
}

func TestWriteStatusCarriesFavicon(t *testing.T) {
	icon := []byte{0x89, 'P', 'N', 'G', 1, 2, 3}
	var buf bytes.Buffer
	if err := WriteStatus(&buf, Status{Description: "x", Protocol: 765, MaxPlayers: 20, FaviconPNG: icon}); err != nil {
		t.Fatal(err)
	}
	d := decodeStatus(t, &buf)
	if d.Favicon == nil || !strings.HasPrefix(*d.Favicon, "data:image/png;base64,") {
		t.Fatalf("favicon missing or wrong scheme: %v", d.Favicon)
	}
	got, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(*d.Favicon, "data:image/png;base64,"))
	if err != nil || !bytes.Equal(got, icon) {
		t.Fatalf("favicon does not round-trip: %v", err)
	}
}

func TestWriteStatusOmitsFaviconWhenEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteStatus(&buf, Status{Description: "x", Protocol: 765, MaxPlayers: 20}); err != nil {
		t.Fatal(err)
	}
	if d := decodeStatus(t, &buf); d.Favicon != nil {
		t.Fatalf("no icon bytes must mean no favicon key, got %q", *d.Favicon)
	}
}

func TestWriteStatusSample(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteStatus(&buf, Status{Description: "x", Protocol: 765, MaxPlayers: 20, Sample: []string{"§7Sleeping"}}); err != nil {
		t.Fatal(err)
	}
	d := decodeStatus(t, &buf)
	if len(d.Players.Sample) != 1 || d.Players.Sample[0].Name != "§7Sleeping" ||
		d.Players.Sample[0].ID != "00000000-0000-0000-0000-000000000000" {
		t.Fatalf("sample = %+v", d.Players.Sample)
	}
	if d.Players.Online != 0 {
		t.Fatalf("a sleeping server reports 0 online, got %d", d.Players.Online)
	}
}

// TestWriteStatusFitsWithinClientJSONLimit pins the arithmetic behind
// internal/servericon.MaxBytes's doc comment: paper-26.2.jar's
// ClientboundStatusResponsePacket reads the whole status string with
// ByteBufCodecs.lenientJson(32767) (checked 2026-09-19), base64 inflates a
// binary payload by ×4/3, and a 20 KiB icon (servericon.MaxBytes) is meant
// to leave room for the MOTD and the sleep sample. This builds the worst
// realistic case — a full 20 KiB icon, a 128-rune two-line description (the
// panel's own MOTD field cap), and a sample tooltip line — and checks the
// encoded JSON stays under the client's cap, instead of trusting a comment
// that could silently drift from the code.
func TestWriteStatusFitsWithinClientJSONLimit(t *testing.T) {
	const maxIconBytes = 20 << 10 // internal/servericon.MaxBytes
	icon := make([]byte, maxIconBytes)
	for i := range icon {
		icon[i] = byte(i)
	}
	// 128 runes total (63 + "\n" + 64), using multi-byte runes so this
	// exercises real encoded length rather than an ASCII stand-in.
	desc := strings.Repeat("é", 63) + "\n" + strings.Repeat("★", 64)
	if n := len([]rune(desc)); n != 128 {
		t.Fatalf("test setup: description is %d runes, want 128", n)
	}

	var buf bytes.Buffer
	if err := WriteStatus(&buf, Status{
		Description: desc,
		Protocol:    769,
		MaxPlayers:  20,
		FaviconPNG:  icon,
		Sample:      []string{"§7Sleeping — auto-wake off · truetick.gg"},
	}); err != nil {
		t.Fatal(err)
	}
	_, body, err := ReadPacket(&buf)
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(body)
	_, _, _ = ReadVarInt(r) // packet id
	// Decode the JSON string's length prefix directly, bypassing readString's
	// own 32767 cap (the same number Paper enforces) so an over-cap payload
	// fails on THIS assertion with a clear message, not on the helper's.
	jsLen, _, err := ReadVarInt(r)
	if err != nil {
		t.Fatal(err)
	}
	if jsLen >= 32767 {
		t.Fatalf("status JSON is %d bytes, want < 32767 (paper's ByteBufCodecs.lenientJson cap)", jsLen)
	}
}

func TestWriteStatusOmitsSampleWhenEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteStatusResponse(&buf, "x", 765, 20); err != nil {
		t.Fatal(err)
	}
	if d := decodeStatus(t, &buf); d.Players.Sample != nil {
		t.Fatalf("sample must be absent, got %+v", d.Players.Sample)
	}
}
