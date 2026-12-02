package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Handshake holds the parsed fields of a Minecraft handshake packet.
type Handshake struct {
	ProtocolVersion int
	ServerAddress   string
	ServerPort      uint16
	NextState       int // 1 = status, 2 = login
	// AddressExtra is the NUL-delimited tail some non-vanilla clients
	// (Forge/FML, legacy forwarding) append; "" = vanilla-shaped. Limbo
	// requires "".
	AddressExtra string
}

// ReadPacket reads one uncompressed, length-prefixed packet.
// Returns the full wire bytes (length prefix + body) and the body alone.
func ReadPacket(r io.Reader) (raw []byte, body []byte, err error) {
	length, _, err := ReadVarInt(r)
	if err != nil {
		return nil, nil, err
	}
	if length <= 0 || length > 1<<20 {
		return nil, nil, fmt.Errorf("invalid packet length %d", length)
	}
	body = make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, nil, err
	}
	var prefix bytes.Buffer
	_ = WriteVarInt(&prefix, length)
	raw = append(prefix.Bytes(), body...)
	return raw, body, nil
}

func readString(r io.Reader) (string, error) {
	n, _, err := ReadVarInt(r)
	if err != nil {
		return "", err
	}
	if n < 0 || n > 32767 {
		return "", errors.New("string too long")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

// WritePacket frames one uncompressed packet: VarInt(total length), VarInt(id), body.
func WritePacket(w io.Writer, id int, body []byte) error {
	var idb bytes.Buffer
	if err := WriteVarInt(&idb, id); err != nil {
		return err
	}
	if err := WriteVarInt(w, idb.Len()+len(body)); err != nil {
		return err
	}
	if _, err := w.Write(idb.Bytes()); err != nil {
		return err
	}
	_, err := w.Write(body)
	return err
}

// WriteString writes a VarInt-length-prefixed UTF-8 string (MC "String").
func WriteString(w io.Writer, s string) error {
	if err := WriteVarInt(w, len(s)); err != nil {
		return err
	}
	_, err := io.WriteString(w, s)
	return err
}

// ReadString reads a VarInt-length-prefixed string.
func ReadString(r io.Reader) (string, error) { return readString(r) }

// ParseHandshake parses a handshake packet body (must be packet id 0x00).
func ParseHandshake(body []byte) (*Handshake, error) {
	r := bytes.NewReader(body)
	id, _, err := ReadVarInt(r)
	if err != nil {
		return nil, err
	}
	if id != 0x00 {
		return nil, fmt.Errorf("unexpected packet id %d", id)
	}
	pv, _, err := ReadVarInt(r)
	if err != nil {
		return nil, err
	}
	addr, err := readString(r)
	if err != nil {
		return nil, err
	}
	// Forge (FML) and BungeeCord/Velocity legacy forwarding append NUL-delimited
	// payloads to the server address (e.g. "host\x00FML\x00", "host\x00ip\x00uuid").
	// The routable hostname is everything before the first NUL; the tail is
	// preserved in AddressExtra rather than discarded.
	var addrExtra string
	if i := strings.IndexByte(addr, 0); i >= 0 {
		addrExtra = addr[i+1:]
		addr = addr[:i]
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(r, pb); err != nil {
		return nil, err
	}
	ns, _, err := ReadVarInt(r)
	if err != nil {
		return nil, err
	}
	return &Handshake{
		ProtocolVersion: pv,
		ServerAddress:   addr,
		ServerPort:      binary.BigEndian.Uint16(pb),
		NextState:       ns,
		AddressExtra:    addrExtra,
	}, nil
}
