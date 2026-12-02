package protocol

import (
	"bytes"
	"testing"
)

func TestVarIntRoundTrip(t *testing.T) {
	cases := []int{0, 1, 127, 128, 255, 2097151, 2147483647, -1}
	for _, v := range cases {
		var buf bytes.Buffer
		if err := WriteVarInt(&buf, v); err != nil {
			t.Fatalf("write %d: %v", v, err)
		}
		got, n, err := ReadVarInt(&buf)
		if err != nil {
			t.Fatalf("read %d: %v", v, err)
		}
		// Negative values are encoded as uint32 (Minecraft wire format), so compare via uint32.
		if uint32(got) != uint32(v) {
			t.Fatalf("roundtrip: wrote %d read %d", v, got)
		}
		if n == 0 {
			t.Fatalf("expected nonzero bytes read for %d", v)
		}
	}
}

func TestVarIntRejectsOverflowingFifthByte(t *testing.T) {
	// 5th byte has bits above bit 31 set -> must be rejected
	bad := []byte{0xFF, 0xFF, 0xFF, 0xFF, 0x1F}
	if _, _, err := ReadVarInt(bytes.NewReader(bad)); err == nil {
		t.Fatal("expected error for overflowing 5-byte varint")
	}
}

func TestVarIntKnownEncoding(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteVarInt(&buf, 300) // 0xAC 0x02
	if got := buf.Bytes(); got[0] != 0xAC || got[1] != 0x02 {
		t.Fatalf("300 encoded as % x, want ac 02", got)
	}
}
