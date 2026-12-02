// Package levelnbt reads and flips the hardcore flag inside a Minecraft
// level.dat. Minecraft freezes that flag into the world when it GENERATES it
// and never re-reads it from server.properties afterwards (замеры —
// docs/superpowers/specs/2026-08-16-hardcore-existing-world-design.md), so
// changing the world itself is the only way a hardcore toggle can work on a
// server that has already booted once.
//
// The functions here are pure over []byte: no I/O, so they can be tested
// against real level.dat files. Parsing walks the NBT structure rather than
// searching for the string "hardcore" — a world NAMED hardcore puts those very
// bytes inside a TAG_String body, and a substring search would patch it.
package levelnbt

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ErrNoHardcoreTag reports a level whose Data compound carries no hardcore
// byte — a foreign/older format. Callers treat it as "leave this world alone".
var ErrNoHardcoreTag = errors.New("level data has no Data.hardcore tag")

// ErrLevelTooLarge reports level.dat bytes above MaxLevelDatBytes — either the
// raw/compressed input or the decompressed payload. Distinct on purpose from
// a parse failure: a payload that is ALSO not valid NBT (e.g. an all-zero
// buffer) would otherwise return a parse error whether or not the size cap is
// even implemented, letting a test that only checks "err != nil" pass against
// unfixed code. Wrapped (via %w) in both cap checks in decode() so callers —
// and tests — can tell "the cap fired" apart from any other failure with
// errors.Is(err, ErrLevelTooLarge).
var ErrLevelTooLarge = errors.New("level data exceeds the size cap")

// MaxLevelDatBytes bounds both the raw/compressed bytes decode() will accept
// and the decompressed payload it will produce. level.dat is customer-writable
// (SFTP is jailed to /data, and the file manager writes arbitrary paths under
// it), and this package gzip-decompresses it on every server start and every
// dashboard load, so its bytes are attacker-chosen. A real level.dat is a
// couple KB (this package's own fixtures are 1528-1543 bytes); 16 MiB is
// enormously generous headroom while still capping the memory a crafted small
// gzip stream ("gzip bomb") can force this process to allocate.
const MaxLevelDatBytes = 16 << 20 // 16 MiB

const (
	tagEnd = iota
	tagByte
	tagShort
	tagInt
	tagLong
	tagFloat
	tagDouble
	tagByteArray
	tagString
	tagList
	tagCompound
	tagIntArray
	tagLongArray
)

// Hardcore reports the world's hardcore flag. found=false (with a nil error)
// means the level parsed but carries no such tag.
func Hardcore(data []byte) (on bool, found bool, err error) {
	raw, _, err := decode(data)
	if err != nil {
		return false, false, err
	}
	off, err := hardcoreOffset(raw)
	if errors.Is(err, ErrNoHardcoreTag) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return raw[off] != 0, true, nil
}

// SetHardcore returns level data with the hardcore flag set to want.
// changed=false means the flag already matched and data is returned untouched
// (callers skip the write entirely — every boot runs through here).
func SetHardcore(data []byte, want bool) (out []byte, changed bool, err error) {
	raw, gzipped, err := decode(data)
	if err != nil {
		return nil, false, err
	}
	off, err := hardcoreOffset(raw)
	if err != nil {
		return nil, false, err
	}
	var v byte
	if want {
		v = 1
	}
	if raw[off] == v {
		return data, false, nil
	}
	patched := make([]byte, len(raw))
	copy(patched, raw)
	patched[off] = v
	out, err = encode(patched, gzipped)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// decode unwraps the gzip framing Minecraft writes level.dat with. A raw
// (uncompressed) payload is accepted too — some tools write it that way.
//
// Both the input and the decompressed output are bounded by MaxLevelDatBytes:
// the input check rejects an oversized file outright, and the LimitReader
// around the gzip stream stops decompression at the same ceiling instead of
// letting io.ReadAll grow a buffer without bound for a crafted small file
// that expands past it.
func decode(data []byte) (raw []byte, gzipped bool, err error) {
	if len(data) > MaxLevelDatBytes {
		return nil, false, fmt.Errorf("level.dat is %d bytes, exceeds the %d byte cap: %w", len(data), MaxLevelDatBytes, ErrLevelTooLarge)
	}
	if len(data) >= 2 && data[0] == 0x1F && data[1] == 0x8B {
		zr, zerr := gzip.NewReader(bytes.NewReader(data))
		if zerr != nil {
			return nil, false, zerr
		}
		defer zr.Close()
		out, rerr := io.ReadAll(io.LimitReader(zr, MaxLevelDatBytes+1))
		if rerr != nil {
			return nil, false, rerr
		}
		if len(out) > MaxLevelDatBytes {
			return nil, false, fmt.Errorf("decompressed level.dat exceeds the %d byte cap: %w", MaxLevelDatBytes, ErrLevelTooLarge)
		}
		return out, true, nil
	}
	return data, false, nil
}

func encode(raw []byte, gzipped bool) ([]byte, error) {
	if !gzipped {
		return raw, nil
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type cursor struct {
	b   []byte
	pos int
}

func (c *cursor) advance(n int) error {
	if n < 0 || c.pos+n > len(c.b) {
		return io.ErrUnexpectedEOF
	}
	c.pos += n
	return nil
}

func (c *cursor) u8() (byte, error) {
	if err := c.advance(1); err != nil {
		return 0, err
	}
	return c.b[c.pos-1], nil
}

func (c *cursor) u16() (int, error) {
	if err := c.advance(2); err != nil {
		return 0, err
	}
	return int(binary.BigEndian.Uint16(c.b[c.pos-2:])), nil
}

func (c *cursor) i32() (int, error) {
	if err := c.advance(4); err != nil {
		return 0, err
	}
	return int(int32(binary.BigEndian.Uint32(c.b[c.pos-4:]))), nil
}

func (c *cursor) name() (string, error) {
	n, err := c.u16()
	if err != nil {
		return "", err
	}
	if err := c.advance(n); err != nil {
		return "", err
	}
	return string(c.b[c.pos-n : c.pos]), nil
}

func (c *cursor) skipName() error {
	n, err := c.u16()
	if err != nil {
		return err
	}
	return c.advance(n)
}

func (c *cursor) skipValue(id byte) error {
	switch id {
	case tagByte:
		return c.advance(1)
	case tagShort:
		return c.advance(2)
	case tagInt, tagFloat:
		return c.advance(4)
	case tagLong, tagDouble:
		return c.advance(8)
	case tagString:
		return c.skipName()
	case tagByteArray:
		n, err := c.i32()
		if err != nil {
			return err
		}
		return c.advance(n)
	case tagIntArray:
		n, err := c.i32()
		if err != nil {
			return err
		}
		return c.advance(n * 4)
	case tagLongArray:
		n, err := c.i32()
		if err != nil {
			return err
		}
		return c.advance(n * 8)
	case tagList:
		elem, err := c.u8()
		if err != nil {
			return err
		}
		n, err := c.i32()
		if err != nil {
			return err
		}
		// A TAG_End element type is how an empty list is encoded; its entries
		// have no payload, so there is nothing to skip.
		if elem == tagEnd {
			return nil
		}
		for i := 0; i < n; i++ {
			if err := c.skipValue(elem); err != nil {
				return err
			}
		}
		return nil
	case tagCompound:
		for {
			id, err := c.u8()
			if err != nil {
				return err
			}
			if id == tagEnd {
				return nil
			}
			if err := c.skipName(); err != nil {
				return err
			}
			if err := c.skipValue(id); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unknown nbt tag id %d", id)
	}
}

// hardcoreOffset returns the index of the hardcore VALUE byte inside raw.
func hardcoreOffset(raw []byte) (int, error) {
	c := &cursor{b: raw}
	id, err := c.u8()
	if err != nil {
		return 0, err
	}
	if id != tagCompound {
		return 0, fmt.Errorf("root tag is %d, want compound", id)
	}
	if err := c.skipName(); err != nil {
		return 0, err
	}
	for {
		id, err := c.u8()
		if err != nil {
			return 0, err
		}
		if id == tagEnd {
			return 0, ErrNoHardcoreTag
		}
		nm, err := c.name()
		if err != nil {
			return 0, err
		}
		if id == tagCompound && nm == "Data" {
			return dataHardcoreOffset(c)
		}
		if err := c.skipValue(id); err != nil {
			return 0, err
		}
	}
}

func dataHardcoreOffset(c *cursor) (int, error) {
	for {
		id, err := c.u8()
		if err != nil {
			return 0, err
		}
		if id == tagEnd {
			return 0, ErrNoHardcoreTag
		}
		nm, err := c.name()
		if err != nil {
			return 0, err
		}
		if id == tagByte && nm == "hardcore" {
			if err := c.advance(1); err != nil {
				return 0, err
			}
			return c.pos - 1, nil
		}
		if err := c.skipValue(id); err != nil {
			return 0, err
		}
	}
}
