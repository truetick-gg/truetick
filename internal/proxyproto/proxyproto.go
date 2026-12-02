// Package proxyproto is a minimal PROXY protocol v2 codec — only what the
// wake-on-join proxy needs to interoperate with an MC-aware DDoS edge
// (ADR-0023). Hand-rolled to match internal/protocol's stdlib-only style.
package proxyproto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
)

var sig = []byte{0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A}

// ReadHeader consumes a PROXY protocol v2 header from r and returns the real
// source address. A LOCAL command (health checks) yields (nil, nil). The reader
// is left positioned at the first byte after the header.
func ReadHeader(r io.Reader) (*net.TCPAddr, error) {
	hdr := make([]byte, 16)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, err
	}
	if !bytes.Equal(hdr[:12], sig) {
		return nil, errors.New("proxyproto: bad v2 signature")
	}
	if hdr[12]>>4 != 0x2 {
		return nil, fmt.Errorf("proxyproto: unsupported version %#x", hdr[12])
	}
	addrLen := int(binary.BigEndian.Uint16(hdr[14:16]))
	addr := make([]byte, addrLen)
	if _, err := io.ReadFull(r, addr); err != nil {
		return nil, err
	}
	if hdr[12]&0x0F == 0x0 { // LOCAL: no real address
		return nil, nil
	}
	switch hdr[13] >> 4 {
	case 0x1: // IPv4
		if addrLen < 12 {
			return nil, errors.New("proxyproto: short TCP4 block")
		}
		return &net.TCPAddr{IP: net.IP(addr[0:4]), Port: int(binary.BigEndian.Uint16(addr[8:10]))}, nil
	case 0x2: // IPv6
		if addrLen < 36 {
			return nil, errors.New("proxyproto: short TCP6 block")
		}
		return &net.TCPAddr{IP: net.IP(addr[0:16]), Port: int(binary.BigEndian.Uint16(addr[32:34]))}, nil
	default:
		return nil, fmt.Errorf("proxyproto: unsupported family %#x", hdr[13])
	}
}

// WriteHeader emits a PROXY protocol v2 PROXY header describing the src→dst
// connection. Both addrs must belong to the same family (both IPv4 or both
// IPv6); a mixed-family pair produces a malformed header and is the caller's
// responsibility to avoid. Returns an error if src/dst (or their IPs) are nil.
func WriteHeader(w io.Writer, src, dst *net.TCPAddr) error {
	if src == nil || dst == nil || src.IP == nil || dst.IP == nil {
		return errors.New("proxyproto: WriteHeader requires non-nil src and dst addrs")
	}
	s4, d4 := src.IP.To4(), dst.IP.To4()
	var fam byte
	var block []byte
	if s4 != nil && d4 != nil {
		fam = 0x11 // TCP4
		block = make([]byte, 0, 12)
		block = append(block, s4...)
		block = append(block, d4...)
		block = appendPort(block, src.Port)
		block = appendPort(block, dst.Port)
	} else {
		fam = 0x21 // TCP6
		block = make([]byte, 0, 36)
		block = append(block, src.IP.To16()...)
		block = append(block, dst.IP.To16()...)
		block = appendPort(block, src.Port)
		block = appendPort(block, dst.Port)
	}
	out := make([]byte, 0, 16+len(block))
	out = append(out, sig...)
	out = append(out, 0x21, fam) // v2 PROXY, family/TCP
	out = binary.BigEndian.AppendUint16(out, uint16(len(block)))
	out = append(out, block...)
	_, err := w.Write(out)
	return err
}

func appendPort(b []byte, p int) []byte {
	return binary.BigEndian.AppendUint16(b, uint16(p))
}
