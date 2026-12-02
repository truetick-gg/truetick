package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"mchost/internal/limbo/nbt"
)

// unmarshal is a small test helper: parse raw JSON the same way main.go does
// (into interface{}) and fail the test immediately on a fixture typo.
func unmarshal(t *testing.T, raw string) interface{} {
	t.Helper()
	var v interface{}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("unmarshal fixture %q: %v", raw, err)
	}
	return v
}

func TestConvertJSONPrimitives(t *testing.T) {
	cases := []struct {
		name string
		json string
		want nbt.Tag
	}{
		{"bool true", `true`, nbt.Byte(1)},
		{"bool false", `false`, nbt.Byte(0)},
		{"integral number", `6000`, nbt.Int(6000)},
		{"integral float literal", `1.0`, nbt.Int(1)},
		{"negative integral number", `-7`, nbt.Int(-7)},
		{"non-integral number", `3.5`, nbt.Double(3.5)},
		{"string", `"minecraft:the_end"`, nbt.String("minecraft:the_end")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := nbt.MarshalNetwork(convertJSON(unmarshal(t, c.json)))
			want := nbt.MarshalNetwork(c.want)
			if !bytes.Equal(got, want) {
				t.Fatalf("convertJSON(%s) = % x, want % x", c.json, got, want)
			}
		})
	}
}

func TestConvertArrayAllIntegralStaysInt(t *testing.T) {
	got := nbt.MarshalNetwork(convertJSON(unmarshal(t, `[1, 2, 3]`)))
	want := nbt.MarshalNetwork(nbt.List(nbt.Int(1), nbt.Int(2), nbt.Int(3)))
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

// TestConvertArrayWidensAllNumericMembersOnNonIntegral pins the brief's
// widening rule: a single non-integral member forces every numeric member in
// the same array to TAG_Double, because a TAG_List can only carry one
// element tag id — it can't mix TAG_Int and TAG_Double entries.
func TestConvertArrayWidensAllNumericMembersOnNonIntegral(t *testing.T) {
	got := nbt.MarshalNetwork(convertJSON(unmarshal(t, `[1, 2.5, 3]`)))
	want := nbt.MarshalNetwork(nbt.List(nbt.Double(1), nbt.Double(2.5), nbt.Double(3)))
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

func TestConvertArrayOfStringsUnaffectedByWidening(t *testing.T) {
	got := nbt.MarshalNetwork(convertJSON(unmarshal(t, `["a", "b"]`)))
	want := nbt.MarshalNetwork(nbt.List(nbt.String("a"), nbt.String("b")))
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

func TestConvertEmptyArray(t *testing.T) {
	got := nbt.MarshalNetwork(convertJSON(unmarshal(t, `[]`)))
	want := nbt.MarshalNetwork(nbt.List())
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

func TestConvertObjectNestedCompoundAndKeySorting(t *testing.T) {
	// Keys are deliberately out of alphabetical order in the source JSON;
	// nbt.Compound sorts on write, so both encodings must land identically
	// regardless of the input's key order.
	got := nbt.MarshalNetwork(convertJSON(unmarshal(t, `{"b":1,"a":true,"c":{"z":2.5,"y":"hi"}}`)))
	want := nbt.MarshalNetwork(nbt.Compound(map[string]nbt.Tag{
		"a": nbt.Byte(1),
		"b": nbt.Int(1),
		"c": nbt.Compound(map[string]nbt.Tag{
			"z": nbt.Double(2.5),
			"y": nbt.String("hi"),
		}),
	}))
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

// TestConvertTrimmedTheEndFixture is the brief's golden-bytes fixture: a
// trimmed dimension_type/the_end.json (source: misode/mcmeta 1.21.4-data,
// data/minecraft/dimension_type/the_end.json, fetched 2026-07-14) converted
// end-to-end and compared byte-for-byte against a hand-built equivalent tag.
func TestConvertTrimmedTheEndFixture(t *testing.T) {
	const fixture = `{
		"ambient_light": 0.0,
		"bed_works": false,
		"effects": "minecraft:the_end",
		"has_skylight": false,
		"height": 256,
		"monster_spawn_light_level": {
			"type": "minecraft:uniform",
			"max_inclusive": 7,
			"min_inclusive": 0
		}
	}`
	got := nbt.MarshalNetwork(convertJSON(unmarshal(t, fixture)))
	want := nbt.MarshalNetwork(nbt.Compound(map[string]nbt.Tag{
		"ambient_light": nbt.Int(0), // 0.0 is integral under our coercion rule
		"bed_works":     nbt.Byte(0),
		"effects":       nbt.String("minecraft:the_end"),
		"has_skylight":  nbt.Byte(0),
		"height":        nbt.Int(256),
		"monster_spawn_light_level": nbt.Compound(map[string]nbt.Tag{
			"type":          nbt.String("minecraft:uniform"),
			"max_inclusive": nbt.Int(7),
			"min_inclusive": nbt.Int(0),
		}),
	}))
	if !bytes.Equal(got, want) {
		t.Fatalf("golden fixture mismatch:\n got  % x\n want % x", got, want)
	}

	// Determinism: converting the same fixture a second time (a fresh
	// json.Unmarshal into a fresh map, with Go's randomized map iteration)
	// must produce byte-identical output.
	got2 := nbt.MarshalNetwork(convertJSON(unmarshal(t, fixture)))
	if !bytes.Equal(got, got2) {
		t.Fatalf("convertJSON is not deterministic across repeated runs")
	}
}

func TestConvertJSONPanicsOnUnsupportedValue(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("convertJSON(nil) should panic rather than silently emit garbage NBT")
		}
	}()
	convertJSON(nil)
}
