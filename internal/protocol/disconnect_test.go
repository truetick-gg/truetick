package protocol

import (
	"bytes"
	"strings"
	"testing"
)

func TestWriteLoginDisconnect(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteLoginDisconnect(&buf, "nope"); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	// Outer length VarInt, then packet id 0x00, then a length-prefixed JSON body.
	if len(b) < 4 {
		t.Fatalf("packet too short: %x", b)
	}
	if !strings.Contains(buf.String(), `"text":"nope"`) {
		t.Fatalf("missing chat JSON: %s", buf.String())
	}
	// Packet id byte (after the single-byte outer length for this small packet).
	if b[1] != 0x00 {
		t.Fatalf("packet id = %#x, want 0x00", b[1])
	}
}
