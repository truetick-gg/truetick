package proxyproto

import (
	"bytes"
	"io"
	"net"
	"testing"
)

var tcp4Header = []byte{
	0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A, // signature
	0x21,       // v2, PROXY
	0x11,       // TCP4
	0x00, 0x0C, // length 12
	0x01, 0x02, 0x03, 0x04, // src 1.2.3.4
	0x05, 0x06, 0x07, 0x08, // dst 5.6.7.8
	0x01, 0x00, // src port 256
	0x63, 0xDD, // dst port 25565
}

func TestReadHeaderTCP4(t *testing.T) {
	r := bytes.NewReader(append(append([]byte{}, tcp4Header...), []byte("HELLO")...))
	src, err := ReadHeader(r)
	if err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
	if src == nil || src.IP.String() != "1.2.3.4" || src.Port != 256 {
		t.Fatalf("got %v, want 1.2.3.4:256", src)
	}
	rest, _ := io.ReadAll(r)
	if string(rest) != "HELLO" {
		t.Fatalf("stream not positioned after header: %q", rest)
	}
}

func TestReadHeaderLocalReturnsNil(t *testing.T) {
	h := append([]byte{}, tcp4Header...)
	h[12] = 0x20 // LOCAL command
	src, err := ReadHeader(bytes.NewReader(h))
	if err != nil {
		t.Fatalf("ReadHeader LOCAL: %v", err)
	}
	if src != nil {
		t.Fatalf("LOCAL must yield nil src, got %v", src)
	}
}

func TestReadHeaderBadSignature(t *testing.T) {
	if _, err := ReadHeader(bytes.NewReader([]byte("not a proxy header at all"))); err == nil {
		t.Fatal("expected error on bad signature")
	}
}

func TestReadHeaderTCP6(t *testing.T) {
	srcIP := net.ParseIP("2001:db8::1").To16()
	dstIP := net.ParseIP("::1").To16()

	var hdr []byte
	// 12-byte signature
	hdr = append(hdr, sig...)
	// byte12: v2 (0x2<<4) | PROXY (0x1) = 0x21
	hdr = append(hdr, 0x21)
	// byte13: family IPv6 (0x2<<4) | stream (0x1) = 0x21
	hdr = append(hdr, 0x21)
	// length: 36 bytes (16+16+2+2) in big-endian
	hdr = append(hdr, 0x00, 0x24)
	// src IP (16 bytes)
	hdr = append(hdr, srcIP...)
	// dst IP (16 bytes)
	hdr = append(hdr, dstIP...)
	// src port 1234 = 0x04D2
	hdr = append(hdr, 0x04, 0xD2)
	// dst port 25565
	hdr = append(hdr, 0x63, 0xDD)

	r := bytes.NewReader(append(hdr, []byte("EXTRA")...))
	src, err := ReadHeader(r)
	if err != nil {
		t.Fatalf("ReadHeader TCP6: %v", err)
	}
	if src == nil {
		t.Fatal("ReadHeader TCP6: got nil src")
	}
	if !src.IP.Equal(net.ParseIP("2001:db8::1")) {
		t.Fatalf("IP mismatch: got %v, want 2001:db8::1", src.IP)
	}
	if src.Port != 1234 {
		t.Fatalf("Port mismatch: got %d, want 1234", src.Port)
	}
	rest, _ := io.ReadAll(r)
	if string(rest) != "EXTRA" {
		t.Fatalf("stream not positioned after header: %q", rest)
	}
}

func TestWriteHeaderRoundTripTCP4(t *testing.T) {
	src := &net.TCPAddr{IP: net.ParseIP("1.2.3.4"), Port: 256}
	dst := &net.TCPAddr{IP: net.ParseIP("5.6.7.8"), Port: 25565}
	var buf bytes.Buffer
	if err := WriteHeader(&buf, src, dst); err != nil {
		t.Fatalf("WriteHeader: %v", err)
	}
	got, err := ReadHeader(&buf)
	if err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
	if got.IP.String() != "1.2.3.4" || got.Port != 256 {
		t.Fatalf("round-trip got %v, want 1.2.3.4:256", got)
	}
}

func TestWriteHeaderRoundTripTCP6(t *testing.T) {
	src := &net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 1234}
	dst := &net.TCPAddr{IP: net.ParseIP("2001:db8::2"), Port: 25565}
	var buf bytes.Buffer
	if err := WriteHeader(&buf, src, dst); err != nil {
		t.Fatalf("WriteHeader: %v", err)
	}
	got, err := ReadHeader(&buf)
	if err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
	if !got.IP.Equal(net.ParseIP("2001:db8::1")) || got.Port != 1234 {
		t.Fatalf("round-trip got %v, want 2001:db8::1:1234", got)
	}
}

func TestWriteHeaderWireFormatTCP4(t *testing.T) {
	src := &net.TCPAddr{IP: net.ParseIP("1.2.3.4"), Port: 256}
	dst := &net.TCPAddr{IP: net.ParseIP("5.6.7.8"), Port: 25565}
	var buf bytes.Buffer
	if err := WriteHeader(&buf, src, dst); err != nil {
		t.Fatalf("WriteHeader: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), tcp4Header) {
		t.Fatalf("wire mismatch:\ngot  %x\nwant %x", buf.Bytes(), tcp4Header)
	}
}

func TestWriteHeaderNilRejected(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteHeader(&buf, nil, &net.TCPAddr{IP: net.ParseIP("1.2.3.4"), Port: 1}); err == nil {
		t.Fatal("expected error on nil src")
	}
}
