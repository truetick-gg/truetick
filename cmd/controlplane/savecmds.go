package main

import (
	"context"

	"mchost/internal/mcver"
	"mchost/internal/store"
)

// saveAllFlushMinMinor is the vanilla release that grew the "flush" argument on
// /save-all (1.13). Below it the argument does not exist — and on a real Paper
// core it does not fail cleanly either: measured on PaperSpigot-445 (MC 1.8.8),
// `save-all flush` produced 165 MB of "All chunks are saved" in four seconds and
// never answered RCON at all, while plain `save-all` replied "Saved the world"
// in 406 bytes. In prod that storm turned a routine hibernate into a SIGKILL
// mid-save (tealsmp, 2026-08-26) — PreStop's own failure mode.
const saveAllFlushMinMinor = 13

// saveCommands returns the RCON commands that pause autosave, force a flush of
// pending chunks, and resume autosave, for a given server core and MC version.
//
// Pumpkin (Rust core) registers the SAME hyphenated, vanilla names as Paper —
// save-off/save-all/save-on. Verified against the registration call itself
// (the source of truth for a third-party RCON surface, never a filename or a
// directory listing — see the spec's methodology note; this exact mix-up
// produced two separate false claims on this branch):
//
//	saveoff.rs:59  command("save-off", DESCRIPTION)
//	saveall.rs:64  command("save-all", DESCRIPTION)
//	saveon.rs:59   command("save-on", DESCRIPTION)
//
// (crates/pumpkin/src/command/commands/{saveoff,saveall,saveon}.rs — the tree
// moved under crates/ — re-read at commit 8d0d0d3, the pinned image, on
// 2026-09-05; first read at faf8c50 on 2026-07-26, names unchanged since.)
//
// We send bare "save-all" for PUMPKIN. At faf8c50 that was the only accepted
// spelling: saveall.rs wired `.executes(SaveAllExecutor)` with no sub-command,
// so "save-all flush" was an unknown-command error there. At 8d0d0d3 upstream
// added `.then(literal("flush").executes(SaveAllExecutor))` — the same executor
// behind both spellings — so the argument is now accepted but buys nothing.
// Bare "save-all" already forces the flush (its own doc: the request works
// "even while autosaving is disabled via /save-off, matching Vanilla"), and it
// is the one spelling valid on BOTH builds, which matters while a rollback is
// still a thing anyone might try.
//
// What "save-all returned" means on Pumpkin, measured on the wire 2026-09-05
// (both images, throwaway containers on dev-dedic): at faf8c50 one save-all
// produced TWO RCON packets — "Saving..." then "Saved the world" — and
// internal/rcon reads exactly one per Exec, so the quiescer returned on
// "Saving..." (start, not finish) and left the second packet in the buffer for
// the next command on that connection to misread. At 8d0d0d3 there is exactly
// one packet, "Saving...", so the desync is gone — but so is any signal that
// the flush FINISHED. Neither build lets us observe completion over RCON; an
// unknown command still answers with two packets on both.
//
// The version gate answers the same question for OLD Paper-family cores. An
// empty/LATEST version keeps the modern spelling (mcver.AtLeast's convention,
// and what the whole current fleet needs); an unparseable one falls to bare
// "save-all", which is valid on every core ever shipped — a marginally weaker
// flush is the right way to be wrong here, given what the other way costs.
func saveCommands(serverType, version string) (off, flush, on string) {
	if serverType == "PUMPKIN" || !mcver.AtLeast(version, 1, saveAllFlushMinMinor, 0) {
		return "save-off", "save-all", "save-on"
	}
	return "save-off", "save-all flush", "save-on"
}

// serverTyper is the minimal interface quiesceSaveCommands needs to look up a
// server's core. Satisfied by *registry.Cache.GetServer, which reads through
// to the store row (store.Server.Type is populated there by store.toServer).
//
// Deliberately NOT satisfied by registry.Cache.Get / lifecycle.ServerRecord:
// that projection is built from registry.Backend, which carries no Type field
// at all, so a ServerRecord's Type is always "" regardless of the server's
// actual core (see the doc comment on lifecycle.ServerRecord.Type).
type serverTyper interface {
	GetServer(ctx context.Context, id string) (store.Server, bool)
}

// quiesceSaveCommands resolves the save commands for serverID's actual core by
// reading Type through the store-backed lookup (st.GetServer), not the
// proxy-hot-path cache projection (registry.Cache.Get), which never carries
// Type. A lookup miss falls back to the vanilla spelling: the caller has
// already confirmed the server is running via the proxy cache before calling
// this, so a miss here is only a benign race with a concurrent delete.
func quiesceSaveCommands(ctx context.Context, st serverTyper, serverID string) (off, flush, on string) {
	var serverType, version string
	if srv, ok := st.GetServer(ctx, serverID); ok {
		serverType = srv.Type
		version = srv.Version
	}
	return saveCommands(serverType, version)
}
