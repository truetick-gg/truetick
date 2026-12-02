package protocol

import (
	"errors"
	"io"
)

// ReadVarInt reads a Minecraft VarInt. Returns value and number of bytes consumed.
func ReadVarInt(r io.Reader) (int, int, error) {
	var value int
	var pos int
	var n int
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, n, err
		}
		n++
		value |= int(b[0]&0x7F) << pos
		if b[0]&0x80 == 0 {
			// Final byte: the 5th byte (pos==28) may only use bits 0-3 of its payload
			// (contributing to bits 28-31 of the value). Bits 4-6 of the payload would
			// exceed bit 31 and must be zero.
			if pos == 28 && b[0]&0x70 != 0 {
				return 0, n, errors.New("varint overflow: 5th byte has bits above bit 31")
			}
			return value, n, nil
		}
		pos += 7
		if pos >= 32 {
			return 0, n, errors.New("varint too big")
		}
	}
}

// WriteVarInt writes v as a Minecraft VarInt.
func WriteVarInt(w io.Writer, v int) error {
	uv := uint32(v)
	var buf []byte
	for {
		b := byte(uv & 0x7F)
		uv >>= 7
		if uv != 0 {
			b |= 0x80
		}
		buf = append(buf, b)
		if uv == 0 {
			break
		}
	}
	_, err := w.Write(buf)
	return err
}
