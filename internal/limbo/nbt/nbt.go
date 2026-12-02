// Package nbt implements a minimal, write-only encoder for Minecraft's Named
// Binary Tag (NBT) format, restricted to network NBT (1.20.2+): the root tag
// is written without a name (bare type id byte followed directly by its
// payload), which is what the client expects on the wire for chat/text
// components and registry-data packets. Everything is big-endian.
//
// This package exists to build outbound packets for the wake-limbo synthetic
// dimension (internal/limbo) and later the registry blob generator and
// play-phase text components. The control plane never needs to parse NBT
// sent by a client — only produce it — so there is deliberately no
// reader/decoder here (YAGNI).
//
// Compound keys are written in sorted (alphabetical) order regardless of
// Go's randomized map iteration order. Real NBT consumers (the Minecraft
// client, registry loaders) do not care about key order inside a compound;
// sorting exists purely so our output — and our golden-byte tests — are
// deterministic and reproducible across runs.
package nbt

import (
	"bytes"
	"math"
	"sort"
)

// Tag is a single NBT value. Its methods are unexported so Tag can only be
// implemented by the concrete types this package returns from the
// constructor functions below (Byte, Int, Long, Float, Double, String, List,
// Compound, LongArray).
type Tag interface {
	write(w *bytes.Buffer)
	id() byte
}

// Type ids, per the NBT spec.
const (
	idEnd       byte = 0
	idByte      byte = 1
	idInt       byte = 3
	idLong      byte = 4
	idFloat     byte = 5
	idDouble    byte = 6
	idString    byte = 8
	idList      byte = 9
	idCompound  byte = 10
	idLongArray byte = 12
)

// MarshalNetwork encodes root using Minecraft's network NBT encoding
// (1.20.2+): the root tag's id byte, then its payload directly, with no name
// field. Big-endian throughout.
func MarshalNetwork(root Tag) []byte {
	var buf bytes.Buffer
	buf.WriteByte(root.id())
	root.write(&buf)
	return buf.Bytes()
}

// Text builds a network text component. Minecraft's network text-component
// wire format accepts a bare TAG_String, so Text(s) is exactly
// MarshalNetwork(String(s)).
func Text(s string) []byte {
	return MarshalNetwork(String(s))
}

// writeNamed writes one full named tag as it appears inside a compound's
// payload: id, u16 name length, name bytes, then the tag's own payload.
func writeNamed(w *bytes.Buffer, name string, t Tag) {
	w.WriteByte(t.id())
	writeU16String(w, name)
	t.write(w)
}

// writeU16String writes the [u16 length][bytes] form used for both NBT
// TAG_String payloads and compound-entry names.
func writeU16String(w *bytes.Buffer, s string) {
	b := []byte(s)
	w.WriteByte(byte(len(b) >> 8))
	w.WriteByte(byte(len(b)))
	w.Write(b)
}

// putBE appends the low n bytes of v to w, most-significant byte first.
func putBE(w *bytes.Buffer, v uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		w.WriteByte(byte(v >> uint(8*i)))
	}
}

type byteTag int8

// Byte returns a TAG_Byte tag.
func Byte(v int8) Tag { return byteTag(v) }

func (t byteTag) id() byte              { return idByte }
func (t byteTag) write(w *bytes.Buffer) { w.WriteByte(byte(t)) }

type intTag int32

// Int returns a TAG_Int tag.
func Int(v int32) Tag { return intTag(v) }

func (t intTag) id() byte              { return idInt }
func (t intTag) write(w *bytes.Buffer) { putBE(w, uint64(uint32(t)), 4) }

type longTag int64

// Long returns a TAG_Long tag.
func Long(v int64) Tag { return longTag(v) }

func (t longTag) id() byte              { return idLong }
func (t longTag) write(w *bytes.Buffer) { putBE(w, uint64(t), 8) }

type floatTag float32

// Float returns a TAG_Float tag.
func Float(v float32) Tag { return floatTag(v) }

func (t floatTag) id() byte { return idFloat }
func (t floatTag) write(w *bytes.Buffer) {
	putBE(w, uint64(math.Float32bits(float32(t))), 4)
}

type doubleTag float64

// Double returns a TAG_Double tag.
func Double(v float64) Tag { return doubleTag(v) }

func (t doubleTag) id() byte { return idDouble }
func (t doubleTag) write(w *bytes.Buffer) {
	putBE(w, math.Float64bits(float64(t)), 8)
}

type stringTag string

// String returns a TAG_String tag.
func String(s string) Tag { return stringTag(s) }

func (t stringTag) id() byte              { return idString }
func (t stringTag) write(w *bytes.Buffer) { writeU16String(w, string(t)) }

type listTag []Tag

// List returns a TAG_List tag. An empty list encodes with element type
// TAG_End and count 0, per the NBT spec. All elements must share the same
// tag id; List does not validate this (callers control the input).
func List(elems ...Tag) Tag { return listTag(elems) }

func (t listTag) id() byte { return idList }
func (t listTag) write(w *bytes.Buffer) {
	elemID := idEnd
	if len(t) > 0 {
		elemID = t[0].id()
	}
	w.WriteByte(elemID)
	putBE(w, uint64(uint32(len(t))), 4)
	for _, e := range t {
		e.write(w)
	}
}

type compoundTag map[string]Tag

// Compound returns a TAG_Compound tag from kv. Entries are written in
// sorted-by-key order on output (see package doc) so encoding is
// deterministic despite Go's randomized map iteration.
func Compound(kv map[string]Tag) Tag { return compoundTag(kv) }

func (t compoundTag) id() byte { return idCompound }
func (t compoundTag) write(w *bytes.Buffer) {
	keys := make([]string, 0, len(t))
	for k := range t {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		writeNamed(w, k, t[k])
	}
	w.WriteByte(idEnd)
}

type longArrayTag []int64

// LongArray returns a TAG_Long_Array tag.
func LongArray(v []int64) Tag { return longArrayTag(v) }

func (t longArrayTag) id() byte { return idLongArray }
func (t longArrayTag) write(w *bytes.Buffer) {
	putBE(w, uint64(uint32(len(t))), 4)
	for _, v := range t {
		putBE(w, uint64(v), 8)
	}
}
