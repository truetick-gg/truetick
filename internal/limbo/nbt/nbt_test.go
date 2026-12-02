// Package nbt tests pin the exact wire bytes ("golden bytes") produced by the
// encoder, since a single off-by-one in a length prefix or type id silently
// corrupts every packet built on top of this package (Text, registry blobs).
package nbt

import (
	"bytes"
	"testing"
)

// TestMarshalNetworkCompoundOneKey pins the byte sequence given in the task
// brief: MarshalNetwork(Compound{"a": Byte(1)}).
func TestMarshalNetworkCompoundOneKey(t *testing.T) {
	got := MarshalNetwork(Compound(map[string]Tag{"a": Byte(1)}))
	want := []byte{
		0x0A,             // root: TAG_Compound, no name (network encoding)
		0x01, 0x00, 0x01, // named tag: TAG_Byte, name length=1
		'a',  // name
		0x01, // payload: 1
		0x00, // TAG_End (compound terminator)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

// TestText pins the task brief's Text("hi") golden.
func TestText(t *testing.T) {
	got := Text("hi")
	want := []byte{
		0x08,       // root: TAG_String, no name
		0x00, 0x02, // string length=2
		'h', 'i',
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

// TestMarshalNetworkEmptyCompound: a compound with no entries is just the id
// byte followed immediately by TAG_End.
func TestMarshalNetworkEmptyCompound(t *testing.T) {
	got := MarshalNetwork(Compound(map[string]Tag{}))
	want := []byte{0x0A, 0x00}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

// TestMarshalNetworkNestedList: a compound holding a named list of two ints
// exercises named-tag + list-header + unnamed-payload nesting together.
func TestMarshalNetworkNestedList(t *testing.T) {
	got := MarshalNetwork(Compound(map[string]Tag{
		"list": List(Int(1), Int(2)),
	}))
	want := []byte{
		0x0A,                                 // root: TAG_Compound
		0x09, 0x00, 0x04, 'l', 'i', 's', 't', // named tag: TAG_List "list"
		0x03,                   // list element type: TAG_Int
		0x00, 0x00, 0x00, 0x02, // count = 2
		0x00, 0x00, 0x00, 0x01, // Int(1)
		0x00, 0x00, 0x00, 0x02, // Int(2)
		0x00, // TAG_End (compound terminator)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

// TestMarshalNetworkEmptyList: an empty list uses element type TAG_End and
// count 0, per the NBT spec.
func TestMarshalNetworkEmptyList(t *testing.T) {
	got := MarshalNetwork(List())
	want := []byte{
		0x09,                   // root: TAG_List
		0x00,                   // element type: TAG_End
		0x00, 0x00, 0x00, 0x00, // count = 0
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

// TestMarshalNetworkLongArray pins [i32 count][count x i64], big-endian.
func TestMarshalNetworkLongArray(t *testing.T) {
	got := MarshalNetwork(LongArray([]int64{1, 2}))
	want := []byte{
		0x0C,                   // root: TAG_LongArray
		0x00, 0x00, 0x00, 0x02, // count = 2
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, // 1
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, // 2
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

// TestMarshalNetworkDouble pins IEEE-754 big-endian encoding of a double.
func TestMarshalNetworkDouble(t *testing.T) {
	got := MarshalNetwork(Double(1.5))
	want := []byte{
		0x06,                                           // root: TAG_Double
		0x3F, 0xF8, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // 1.5
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

// TestMarshalNetworkCompoundTwoKeysSorted: Go map iteration order is
// randomized, so this test asserts the documented determinism guarantee —
// compound keys are written in sorted (alphabetical) order — by using keys
// that would collide with insertion order if sorting were absent.
func TestMarshalNetworkCompoundTwoKeysSorted(t *testing.T) {
	got := MarshalNetwork(Compound(map[string]Tag{"b": Byte(2), "a": Byte(1)}))
	want := []byte{
		0x0A,                        // root: TAG_Compound
		0x01, 0x00, 0x01, 'a', 0x01, // named "a" = 1
		0x01, 0x00, 0x01, 'b', 0x02, // named "b" = 2
		0x00, // TAG_End
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}
