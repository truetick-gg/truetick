package main

import (
	"context"
	"testing"

	"mchost/internal/store"
)

func TestSaveCommandsVanillaFamily(t *testing.T) {
	for _, typ := range []string{"PAPER", "PURPUR", "VANILLA", "FORGE", "NEOFORGE", "FABRIC", ""} {
		off, flush, on := saveCommands(typ, "1.21.11")
		if off != "save-off" || flush != "save-all flush" || on != "save-on" {
			t.Fatalf("%s: got %q/%q/%q, want save-off/save-all flush/save-on", typ, off, flush, on)
		}
	}
}

// Pumpkin registers the same hyphenated save-off/save-all/save-on names as
// Paper/Vanilla (verified against the command() registration call itself, not
// the saveall.rs/saveoff.rs/saveon.rs filenames). The one real difference is
// that save-all takes no "flush" argument there, so the flush command is bare
// "save-all", not "save-all flush".
func TestSaveCommandsPumpkin(t *testing.T) {
	off, flush, on := saveCommands("PUMPKIN", "1.21.11")
	if off != "save-off" || flush != "save-all" || on != "save-on" {
		t.Fatalf("got %q/%q/%q, want save-off/save-all/save-on", off, flush, on)
	}
}

// fakeServerTyper is a minimal serverTyper backed by an in-memory map, standing
// in for the store-backed registry.Cache.GetServer in tests.
type fakeServerTyper struct {
	servers map[string]store.Server
}

func (f fakeServerTyper) GetServer(_ context.Context, id string) (store.Server, bool) {
	s, ok := f.servers[id]
	return s, ok
}

// TestQuiesceSaveCommandsReadsTypeFromStore is the regression test for the
// critical wiring bug caught in review: the backup Quiescer closure used to
// call saveCommands(rec.Type) where rec came from registry.Cache.Get, whose
// underlying registry.Backend has no Type field at all -- so rec.Type was
// always "" and the PUMPKIN branch could never fire in the backup path, the
// one place the fix mattered most. quiesceSaveCommands must resolve Type
// through the store-backed lookup instead, so a PUMPKIN server actually gets
// save-off/save-all/save-on.
func TestQuiesceSaveCommandsReadsTypeFromStore(t *testing.T) {
	st := fakeServerTyper{servers: map[string]store.Server{
		"pumpkin-1": {ID: "pumpkin-1", Type: "PUMPKIN"},
		"paper-1":   {ID: "paper-1", Type: "PAPER"},
	}}

	off, flush, on := quiesceSaveCommands(context.Background(), st, "pumpkin-1")
	if off != "save-off" || flush != "save-all" || on != "save-on" {
		t.Fatalf("pumpkin-1: got %q/%q/%q, want save-off/save-all/save-on", off, flush, on)
	}

	off, flush, on = quiesceSaveCommands(context.Background(), st, "paper-1")
	if off != "save-off" || flush != "save-all flush" || on != "save-on" {
		t.Fatalf("paper-1: got %q/%q/%q, want save-off/save-all flush/save-on", off, flush, on)
	}
}

// TestQuiesceSaveCommandsUnknownServerFallsBackToVanilla documents the miss
// path: the Quiescer closure only calls this after confirming liveness via
// the proxy cache, so a store lookup miss here is a benign race (e.g. a
// concurrent delete) and must fail safe to the vanilla spelling, not panic or
// silently pick the Pumpkin spelling.
func TestQuiesceSaveCommandsUnknownServerFallsBackToVanilla(t *testing.T) {
	st := fakeServerTyper{servers: map[string]store.Server{}}
	off, flush, on := quiesceSaveCommands(context.Background(), st, "missing")
	if off != "save-off" || flush != "save-all flush" || on != "save-on" {
		t.Fatalf("missing: got %q/%q/%q, want vanilla fallback", off, flush, on)
	}
}

// Vanilla only grew the "flush" argument on /save-all in 1.13. Sending it to an
// older core does not fail cleanly. Measured on a real PaperSpigot-445 (MC
// 1.8.8) on DEV, 2026-08-26, same server, four seconds each:
//
//	save-all        ->        406 bytes of log, replies "Saved the world"
//	save-all flush  -> 165 564 648 bytes of log (1.86M lines of
//	                   "ThreadedAnvilChunkStorage (world): All chunks are
//	                   saved"), and NO RCON reply at all
//
// On prod that storm cost tealsmp its graceful shutdown: the agent's PreStop
// flush timed out after 3s, the server stopped answering RCON, and the
// container took a SIGKILL (exit 137) mid-save after writing 1.73 GB of log in
// 33 seconds — the exact accident PreStop exists to prevent.
func TestSaveCommandsPre113UsesBareSaveAll(t *testing.T) {
	for _, v := range []string{"1.8.8", "1.9", "1.12.2"} {
		off, flush, on := saveCommands("PAPER", v)
		if off != "save-off" || flush != "save-all" || on != "save-on" {
			t.Errorf("PAPER %s: got %q/%q/%q, want save-off/save-all/save-on", v, off, flush, on)
		}
	}
	for _, v := range []string{"1.13", "1.16.5", "1.20.6", "1.21.11", "26.2", "LATEST", ""} {
		off, flush, on := saveCommands("PAPER", v)
		if off != "save-off" || flush != "save-all flush" || on != "save-on" {
			t.Errorf("PAPER %q: got %q/%q/%q, want save-off/save-all flush/save-on", v, off, flush, on)
		}
	}
}

// The Pumpkin spelling is about the core's command surface, not the MC version
// it reports — it must win at every version, including ones below the 1.13 gate
// where the answer happens to coincide.
func TestSaveCommandsPumpkinWinsAtEveryVersion(t *testing.T) {
	for _, v := range []string{"1.8.8", "1.21.11", "26.2", ""} {
		off, flush, on := saveCommands("PUMPKIN", v)
		if off != "save-off" || flush != "save-all" || on != "save-on" {
			t.Errorf("PUMPKIN %q: got %q/%q/%q, want save-off/save-all/save-on", v, off, flush, on)
		}
	}
}

// The quiesce path must read Version from the same store row it already reads
// Type from — a version that stops at the call site is how the agent PreStop
// and the backup quiescer would disagree about the very same server.
func TestQuiesceSaveCommandsReadsVersionFromStore(t *testing.T) {
	st := fakeServerTyper{servers: map[string]store.Server{
		"old-1": {ID: "old-1", Type: "PAPER", Version: "1.8.8"},
		"new-1": {ID: "new-1", Type: "PAPER", Version: "1.21.11"},
	}}
	if _, flush, _ := quiesceSaveCommands(context.Background(), st, "old-1"); flush != "save-all" {
		t.Errorf("old-1: flush = %q, want save-all", flush)
	}
	if _, flush, _ := quiesceSaveCommands(context.Background(), st, "new-1"); flush != "save-all flush" {
		t.Errorf("new-1: flush = %q, want save-all flush", flush)
	}
}
