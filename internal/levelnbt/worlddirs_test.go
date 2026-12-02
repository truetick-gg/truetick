package levelnbt

import (
	"reflect"
	"testing"
)

// A Minecraft world is three directories on disk: <name>, <name>_nether and
// <name>_the_end. Every operation that touches "a world" has to touch the set,
// not the overworld alone.
//
// Two live bugs came from open-coding this (audit 2026-08-27):
//   - ResetWorld hardcoded {world, world_nether, world_the_end}, so a server
//     whose level-name is anything else had its ACTIVE world left untouched
//     (no regeneration, while the panel reported success) and its unrelated
//     `world/` directory deleted — the very copy a world import leaves behind.
//   - DeleteServerWorld removed only the base name, so the two dimensions came
//     back on the next listing as separate "worlds" and kept eating quota.
func TestWorldDirsCoversAllThreeDimensions(t *testing.T) {
	got := WorldDirs("smp")
	want := []string{"smp", "smp_nether", "smp_the_end"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("WorldDirs(smp) = %v, want %v", got, want)
	}
}

func TestWorldDirsHandlesDefaultName(t *testing.T) {
	got := WorldDirs("world")
	want := []string{"world", "world_nether", "world_the_end"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("WorldDirs(world) = %v, want %v", got, want)
	}
}

// An empty level-name must not produce dimension directories named "_nether":
// callers default to "world" before calling, and a bare suffix would delete or
// create something nobody asked for.
func TestWorldDirsRefusesEmptyName(t *testing.T) {
	if got := WorldDirs(""); got != nil {
		t.Fatalf("WorldDirs(\"\") = %v, want nil", got)
	}
}

// Names containing an existing dimension suffix must still be treated as their
// own world: a world literally called "smp_nether" is a world, and its own
// nether is "smp_nether_nether". Surprising, but it is what the server does.
func TestWorldDirsOnADimensionLikeName(t *testing.T) {
	got := WorldDirs("smp_nether")
	want := []string{"smp_nether", "smp_nether_nether", "smp_nether_the_end"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestDimensionBaseRoundTrips(t *testing.T) {
	for _, name := range []string{"smp", "world", "creative-2"} {
		dirs := WorldDirs(name)
		for _, d := range dirs[1:] {
			base, ok := DimensionBase(d)
			if !ok || base != name {
				t.Errorf("DimensionBase(%q) = (%q, %v), want (%q, true)", d, base, ok, name)
			}
		}
		if _, ok := DimensionBase(dirs[0]); ok {
			t.Errorf("DimensionBase(%q) reported the overworld as a dimension", dirs[0])
		}
	}
}

// A bare suffix has no base and must not be mistaken for one.
func TestDimensionBaseRejectsBareSuffix(t *testing.T) {
	for _, name := range []string{"_nether", "_the_end"} {
		if base, ok := DimensionBase(name); ok {
			t.Errorf("DimensionBase(%q) = (%q, true), want false", name, base)
		}
	}
}
