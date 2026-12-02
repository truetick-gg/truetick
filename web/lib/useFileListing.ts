"use client";
import { useRef, useState } from "react";
import { listFilesAction } from "@/app/actions";
import type { FileEntry } from "@/lib/api";
import { sortEntries, type SortKey, type SortDir, type LoadResult } from "@/lib/files";

export type { LoadResult };

export interface UseFileListingArgs {
  id: string;
  /** A fresh listing just arrived and is about to be written into state.
   *  Called SYNCHRONOUSLY, before `entries` updates — selection pruning
   *  depends on seeing the new names before the render that shows them: a
   *  bulk action taken in the gap between "new folder visible" and
   *  "selection caught up" would target the wrong files. Fired from BOTH
   *  load() and silentReload() below (either way a fresh listing lands),
   *  so it must not assume anything about which one called it.
   *  `folderChanged` is true for a real navigation (a different path than
   *  before) and false for a same-folder refresh — the caller's own
   *  pruning needs to tell "drop the whole selection" apart from "drop only
   *  the names that vanished". */
  onListing: (names: string[], folderChanged: boolean) => void;
  /** Ask the owner whether it's OK to lose unsaved edits. Only ever called
   *  when hasUnsaved() has already said there is something to lose (see
   *  below) — this hook never fires a question with nothing behind it. A
   *  false return means "keep my edits": load() reports "cancelled" and
   *  does not touch the listing. This hook does not know an editor exists;
   *  it only knows someone might object to losing work. */
  confirmDiscard: () => Promise<boolean>;
  /** Whether there is currently anything that would be lost by refreshing
   *  the listing. Kept separate from confirmDiscard so a call with nothing
   *  to lose never shows a prompt at all — an unconditional confirm trains
   *  the owner to click through it without reading, which is exactly the
   *  failure mode a discard guard exists to prevent. */
  hasUnsaved: () => boolean;
}

// Navigation + listing core of FileBrowser.tsx (S2b-2 Task 1): `path`,
// `entries`, `loading`, `msg`, the filter, and the sort, plus load()/
// reloadThenReport()/silentReload(). Most of the comments on the bodies below
// started as a move from where they used to live in FileBrowser.tsx, but
// whole-branch review (Minor M2) found at least three that had since been
// silently rewritten in the move or in later edits (the filter comment lost a
// clause, reloadThenReport's own comment went stale on caller count, and
// silentReload's was substantially rewritten for the id guard, C2, above) —
// so read each comment on its own terms, not as a guarantee that the
// original said the same thing.
//
// Deliberately does NOT take editorRef, selected, or confirm as constructor
// args — an earlier extraction on this same arc (useFileMutations) took its
// whole surrounding machinery as six constructor fields instead of
// inverting the dependency, and a reviewer called the result "the same code,
// one file over, plus a six-argument seam". onListing/confirmDiscard/
// hasUnsaved are the inversion: this hook says WHEN something needs an
// answer (a listing arrived; there might be something to lose) and the
// caller decides WHAT that means (prune a Set of selected names; ask about
// a dirty editor). Nothing in this file ever reads or writes an editor or a
// selection directly.
//
// One thing does NOT fit that inversion, and deliberately stays a
// FileBrowser-side wrapper around the exported load()/reloadThenReport()
// rather than becoming a fourth callback here: the original load()
// unconditionally closed the open editor once the discard gate passed,
// dirty or not. onListing can't carry that — it also fires from
// silentReload() below, which must NOT close the editor (see that
// function's own comment: closing there would discard edits a caller's own
// action never actually touched, exactly the regression
// file-collision.test.tsx's "a FAILED rename must not close the editor"
// pins against). See FileBrowser.tsx for that wrapper.
export function useFileListing({ id, onListing, confirmDiscard, hasUnsaved }: UseFileListingArgs) {
  const [path, setPath] = useState("");
  // Mirrors `path` for silentReload (below) to read AFTER an in-flight fetch
  // resolves — a plain closure over `path` only ever sees the value from the
  // render that created it, which is exactly the stale value silentReload
  // must detect. Assigned directly during render (not in an effect): this is
  // a read-only mirror with no side effects of its own, so there is nothing
  // for an effect to schedule.
  const pathRef = useRef(path);
  pathRef.current = path;
  // Mirrors `id` for the SAME reason `pathRef` mirrors `path` — a plain
  // closure over the `id` constructor arg only ever sees the value from the
  // render that STARTED a given call, which is exactly the stale value a
  // just-resolved fetch must detect. Whole-branch review (Critical, C2): this
  // hook had NO id guard at all, in either load() or silentReload() below —
  // only FileTree.tsx (components/files/FileTree.tsx) got one, in an earlier
  // round of this same slice. `pathRef`'s OWN guard cannot substitute for it:
  // FileBrowser's id-triggered effect always navigates to path "", so
  // `pathRef.current === forPath` (both "") is the NORMAL case for a server
  // switch, not a guard against one — root is the common case. Assigned
  // directly during render (not in an effect), same as pathRef.
  const idRef = useRef(id);
  idRef.current = id;
  const [entries, setEntries] = useState<FileEntry[]>([]);
  // Filter is scoped to the current folder only. Sort state lives here too
  // (not in FileList) so it survives independently of what got typed into
  // the filter box, and so FileList can stay a presentational component
  // that just renders whatever order it's handed.
  const [filter, setFilter] = useState("");
  const [sortKey, setSortKey] = useState<SortKey>("name");
  const [sortDir, setSortDir] = useState<SortDir>("asc");
  const [msg, setMsg] = useState("");
  const [loading, setLoading] = useState(true);
  // Whole-branch review round 6 (H7, Important): whether `entries` currently
  // reflects a listing that was actually READ, as opposed to being empty
  // because nothing was ever successfully read for the current server/path —
  // a failed FIRST load (entries starts at [] and never gets past it), or the
  // explicit clear in loadUnconditional's failure branch below (round 5).
  // FileList (components/files/FileList.tsx) needs this to tell "genuinely
  // empty folder" apart from "we don't know what's here", the SAME
  // distinction FileTree.tsx already draws for its own nodes — printing
  // "Empty folder" for a folder that could not be read is the identical lie
  // FileTree's own module comment names (folderDeleteBody's incident, one
  // level up: a partial/failed read must never render as a count of zero).
  // Starts `true` (nothing has been read yet); set `false` the instant a real
  // listing lands (commitLoad's "ok" branch), and back to `true` only where
  // entries is EXPLICITLY cleared for the same reason (loadUnconditional's
  // failure branch). A SAME-SERVER refresh failure deliberately does NOT
  // touch this: commitLoad leaves the OLD entries in place there (see its
  // own comment), and those are still a valid — if stale — prior read, not
  // an unknown.
  const [unread, setUnread] = useState(true);

  // Why load() did or did not refresh the listing. These non-"ok" cases are
  // NOT interchangeable and a single boolean conflated them: "failed" means
  // the fetch errored and load() has already put that error into `msg` (a
  // caller must not overwrite it — a stale list must not be reported as
  // current), "cancelled" means the owner declined confirmDiscard() and
  // NOTHING was said, and "superseded" (C2) means `id` itself moved on while
  // this call's fetch was in flight — see the LoadResult doc comment
  // (lib/files.ts) for why that can't be folded into either of the other two.
  // Treating cancelled like failed suppressed the only sentence reporting an
  // irreversible action that had already happened by the time the reload ran.
  //
  // The actual fetch-and-commit body, shared by `load()` (below, gated on
  // confirmDiscard) and `loadUnconditional()` (further below, no gate at
  // all) — whole-branch review round 4 (Critical): pulled out so the two
  // could not silently drift apart. `forId` is the id the CALLER captured —
  // whole-branch review round 6 (H2, Important): NOT necessarily "before
  // whatever gate it ran", the way this comment used to claim — a caller can
  // reach this function already stale, not just go stale while ITS OWN fetch
  // is in flight. `reloadThenReport` (further below) is invoked from mutation
  // hooks (useFileDeletion/useFileMutations/useFileUpload) AFTER their own
  // network round trip (the delete/rename/upload's own POST) has already
  // resolved — if `id` moved on to a fresh, ALREADY-SETTLED switch during
  // that round trip, this function can be entered with `forId !== id`
  // already true at call time, no race with its own fetch required at all.
  // `folderChangedOverride` — whole-branch review round 6 (H1, Critical):
  // see loadUnconditional's own comment below for why a switch cannot use
  // the ordinary `p !== path` comparison.
  async function commitLoad(p: string, forId: string, folderChangedOverride?: boolean): Promise<LoadResult> {
    // Whole-branch review round 6 (H2, Important): checked FIRST, before the
    // prologue (setMsg/setLoading) below — an EARLIER version of this
    // function ran the prologue unconditionally and only checked staleness
    // AFTER its own fetch resolved. That missed the case above: a call that
    // is ALREADY stale the moment it's invoked still ran setMsg("") and
    // setLoading(true) — state this hook shares with EVERY render, not
    // scoped to the call running it — clobbering whatever the CURRENT id's
    // own load had already settled (a genuine error, or a real listing), and
    // because the eventual "superseded" return never resets `loading` back
    // (the reasoning being "the new id's own load() call owns it" — true
    // only when that call hasn't ALREADY happened, which it may well have,
    // in the past, before this stale call's prologue even ran), the current
    // id's view was left stuck on "Loading…" forever with no future call
    // coming to fix it. Checking here, before either setter runs, means a
    // stale call touches NOTHING — not even transiently.
    if (forId !== idRef.current) return "superseded";
    setMsg("");
    setLoading(true);
    const r = await listFilesAction(id, p);
    // The server changed under us WHILE THIS CALL'S OWN FETCH was in flight
    // (ServerSections keeps this hook's instance mounted across a switch) —
    // discard silently. No setMsg/setLoading/setPath/setEntries: every one of
    // those would either stomp on the NEW id's own in-flight or
    // already-landed state, or (msg) report on a server that isn't on screen
    // anymore. The new id's own load() call — FileBrowser's id-triggered
    // effect — is the one that owns `loading` for real by this point. This
    // check is NOT redundant with the one above: that one catches a call
    // that was ALREADY stale before it started (see this function's own doc
    // comment); this one catches the ordinary in-flight race.
    if (forId !== idRef.current) return "superseded";
    setLoading(false);
    if (r.error) { setMsg(r.error); return "failed"; }
    // The filter is scoped to the folder it was typed in — carrying
    // "plugins" into a freshly opened, unrelated folder would filter it
    // down to whatever happens to share those letters, or to nothing, with
    // no folder switch in sight to explain why. Sort preference isn't
    // folder-specific, so it survives navigation.
    setFilter("");
    const next = r.entries ?? [];
    // `folderChangedOverride` wins when the caller supplies one — see
    // loadUnconditional's own comment for why `p !== path` cannot be trusted
    // there. Synchronous, before setEntries — see the doc comment on
    // onListing above for why the ordering itself is load-bearing.
    const folderChanged = folderChangedOverride ?? (p !== path);
    onListing(next.map(e => e.name), folderChanged);
    setPath(p); setEntries(next);
    setUnread(false);
    return "ok";
  }

  async function load(p: string): Promise<LoadResult> {
    const forId = id; // the id THIS call was issued for, not whatever id is current when it resolves
    if (hasUnsaved()) {
      const ok = await confirmDiscard();
      // Whole-branch review round 3 (Minor 3): `id` can move on WHILE this
      // prompt is open on screen — ServerSections keeps this hook's instance
      // mounted across a switch, and confirmDiscard() has no way to know one
      // happened. Checked HERE, immediately on return, not just via
      // commitLoad's own id check further down (which round 6 moved to the
      // very start of that function, but this one is still needed to skip
      // the `!ok` branch below correctly too): the prologue is state this
      // hook shares with EVERY render, not scoped to the call running it — a
      // stale call reaching it clobbers whatever the NEW id's own load() has
      // already put on screen (or is about to), and if this call goes on to
      // return "superseded" past the fetch, nothing downstream ever resets
      // `loading` back to false: the new id's screen gets stuck on
      // "Loading…" forever. Ahead of the `ok` check too — a stale prompt
      // resolving after a switch is superseded regardless of which button
      // the owner clicked, since the question it answered belonged to a
      // server that is no longer the one on screen.
      if (forId !== idRef.current) return "superseded";
      if (!ok) return "cancelled";
    }
    return commitLoad(p, forId);
  }

  // Whole-branch review round 4 (Critical): FileBrowser's id-triggered
  // switch effect used to call the GATED `load` above even on a server
  // switch. Declining confirmDiscard() there returned "cancelled" before
  // `commitLoad` ever ran — `path`/`entries` stayed exactly as they were for
  // the OLD server, while `id` (and every mutation hook FileBrowser builds
  // from it — useFileDeletion/useFileMutations/useFileUpload, all
  // constructed with the CURRENT `id` prop) had already moved to the NEW
  // one. A row click on that visibly-stale list then fired a mutation at the
  // NEW server carrying a name that was only ever valid on the OLD one —
  // `server.properties`/`plugins`/`world`/`logs` exist on nearly every
  // server, so this silently deleted or overwrote an unrelated file. The
  // "keep my edits, stay put" semantics confirmDiscard exists for make sense
  // for IN-PLACE navigation, where staying put is a real option a caller can
  // honour — on a switch the owner has already left, so there is no "stay
  // put" to honour, and gating the LIST on that question only held the
  // list's own correctness hostage to an answer about something else
  // entirely (the editor).
  //
  // This is the fix: no gate at all. On success, the list ends up reflecting
  // whichever server `id` currently names, matching every mutation hook
  // built from that same `id`. On a FAILED fetch — see the clearing branch
  // below, whole-branch review round 5 (Critical) — it is explicitly
  // cleared rather than left showing the old server's, so EITHER way
  // nothing stale remains actionable. The ONLY caller is FileBrowser.tsx's
  // id-triggered effect, which asks about the EDITOR separately — see that
  // effect's own comment.
  //
  // Whole-branch review round 6 (H1, Critical): passes `folderChangedOverride:
  // true` to commitLoad — this call ALWAYS means "a different server, full
  // stop", so it must ALWAYS report a folder change to onListing/
  // pruneToListing, regardless of what `p !== path` would say. The switch
  // effect always loads `p = ""`, and the pane is normally already sitting at
  // `path = ""` (the common case, not an edge one — same shape as C2's own
  // pathRef-vs-idRef lesson two rounds ago on this exact file): `p !== path`
  // then reads FALSE, pruneToListing takes the INTERSECTION branch instead of
  // dropping the selection outright, and every selected name that also
  // happens to exist on the NEW server (server.properties/plugins/world/logs
  // — the same near-universal names named throughout this file) stays
  // selected, bound to the NEW `id`. "Delete selected" from there deletes on
  // the wrong server under a name the owner selected on a DIFFERENT one.
  // Structurally the identical mistake as the `pathRef.current === forPath`
  // trap silentReload's own doc comment already warns about — a comparison
  // that is meaningful WITHIN a server and vacuous ACROSS one.
  async function loadUnconditional(p: string): Promise<LoadResult> {
    const r = await commitLoad(p, id, true);
    // Whole-branch review round 5 (Critical): commitLoad's "failed" branch
    // deliberately leaves `path`/`entries` untouched — correct for `load()`'s
    // SAME-SERVER refresh, where those entries still belong to the server on
    // screen and a network blip on an unrelated reload must not make a
    // correct listing disappear. But this function's ONLY caller is a SERVER
    // SWITCH: the entries commitLoad left in place there belong to the OLD
    // server, not the one `id` now names — fully interactive, with every
    // mutation hook (useFileDeletion/useFileMutations/useFileUpload, all
    // built from the CURRENT `id` prop) already pointed at the NEW one. A row
    // click on that stale-but-live list would fire a mutation at the wrong
    // server under a name only ever valid on the old one
    // (server.properties/plugins/world/logs exist on nearly every server) —
    // and if the editor happened to be clean, there was no dialog at all to
    // even hint anything was wrong: just an unattributed error next to what
    // looks like an ordinary, clickable file list. The trigger needs no
    // owner mistake at all: node unreachable, server stopped, a transient
    // blip. This exact reasoning already applied to the editor (see the
    // Critical comment on FileBrowser.tsx's id-triggered effect: "no matter
    // how the new server's own reload went — including 'failed'") — it
    // applies identically to the list, and belongs HERE, not in the caller,
    // because this function is the one place that already knows a SWITCH,
    // not a refresh, is what's happening.
    //
    // Whole-branch review round 6 (Minor): `setFilter("")` too — commitLoad's
    // own filter reset lives in its "ok" branch only (below), so a filter
    // typed for the OLD server survived a failed switch and applied itself
    // to the NEW one the moment a later reload succeeded. `setUnread(true)`
    // (H7, Important) — these cleared entries are not a genuinely empty
    // folder, they are a folder that could not be read; FileList must say so
    // instead of claiming "Empty folder" (see `unread`'s own doc comment).
    if (r === "failed") {
      onListing([], true);
      setPath(p);
      setEntries([]);
      setFilter("");
      setUnread(true);
    }
    return r;
  }
  // Deliberately NOT self-triggered here (no `useEffect(() => load(""), [id])`
  // inside this hook, even though the original FileBrowser.tsx had exactly
  // that effect sitting right next to load()). This hook's own `load` is the
  // RAW version — it has no idea an editor exists. FileBrowser.tsx wraps it
  // in a `load` that also closes the editor on a successful reload (see that
  // file's own comment for why that wrapper can't live in here), and
  // ServerSections.tsx keeps one FileBrowser instance mounted across a
  // server switch, only changing its `id` prop — so an effect firing INSIDE
  // this hook on `id` changing would call the wrong (non-closing) `load`,
  // exactly on the one path that most needs the close: switching servers
  // with a dirty editor open. FileBrowser.tsx owns the mount/id-triggered
  // first load instead, the same way it already owns onSort/onFilterChange
  // wrapping resetAnchor().

  // Every mutation reports the same way: refresh the listing FIRST, then say
  // what happened. The order is load-bearing — load()'s synchronous prologue
  // clears `msg` before its first await, so a message set before it is
  // erased in the same tick and never reaches a frame.
  //
  // Three non-ok reloads still return, but only two of them report:
  //  - "failed": load() put its own error in `msg` and that error is the
  //    more current fact — the list on screen may predate the operation
  //    entirely, so overwriting it with a success line would claim a
  //    refresh that didn't happen.
  //  - "cancelled": the owner declined confirmDiscard() to keep their
  //    edits. The operation still happened and nothing else would say so,
  //    so it is reported — with the fact that the list below is stale.
  //  - "superseded" (C2): `id` moved on while this reload's fetch was in
  //    flight — same reasoning as load()'s own doc comment above for why
  //    this must not touch `msg` either: whatever it would say belongs to a
  //    server that is no longer current, and the new id's own load() owns
  //    reporting from here.
  // Returns the reload's own outcome. Two callers read it: newFile
  // (lib/useFileMutations.ts) has work to do AFTER reporting that must not
  // happen unless the reload actually proceeded to "ok"; and
  // FileBrowser.tsx's own reloadThenReport wrapper (whole-branch review
  // round 3, Important 2 — a job this return value did not have when this
  // comment was first written) reads it to decide whether to bump the
  // folder-tree invalidation signal, on every outcome except "superseded".
  async function reloadThenReport(done: string): Promise<LoadResult> {
    const result = await load(path);
    if (result === "failed" || result === "superseded") return result;
    setMsg(result === "cancelled"
      ? `${done.replace(/[.\s]+$/, "")}. The list below was not refreshed, so it still shows what was there before.`
      : done);
    return result;
  }

  // Refreshes the CURRENT folder's listing with none of load()'s side
  // effects: no confirmDiscard prompt, no msg clear/set, no filter reset —
  // and (unlike load(), see FileBrowser.tsx) no editor close. A
  // create/mkdir/rename/copy that comes back 409 has just proven the
  // caller's taken-name snapshot stale — that's the one moment there is
  // hard evidence to refresh on, so a retry off the same name doesn't hit
  // the identical wall — but the refresh has to be silent: reusing
  // reloadThenReport for this would risk a SECOND, contradictory
  // confirmDiscard prompt for edits the just-failed mutation never actually
  // touched, on top of whatever dialog the mutation's own flow already
  // showed.
  //
  // Best-effort: the whole body is wrapped in try/catch — every caller does
  // `await silentReload(); setMsg(r.error)` in that order, so an UNCAUGHT
  // rejection here (the fetch itself failing at the transport level, not
  // the honest `{error}` listFilesAction already catches internally) would
  // throw straight out of the calling mutation function, past the setMsg
  // that was about to report the mutation's own — more specific — failure.
  //
  // Captures the folder AND the server it was called for, and checks both
  // pathRef and idRef — the CURRENT path and id — before writing `entries`:
  // this function is async, so the owner can navigate to a different folder,
  // or (whole-branch review, Critical C2) switch SERVERS entirely, while the
  // fetch is still in flight. A plain closure over `path`/`id` only sees the
  // values from the render that created this function, which are STALE, not
  // whatever is on screen by the time the fetch resolves.
  //
  // The id check is not redundant with the path check: FileBrowser's
  // id-triggered effect always navigates to path "" on a switch, so
  // `pathRef.current === forPath` (both "") is the ORDINARY case for a
  // switch, not evidence one didn't happen — root is the common case, not an
  // edge one. Without the id check, a silentReload started for server A's
  // current folder and left in flight across a switch to server B landed A's
  // names in `entries` (and, worse, in onListing -> pruneToListing, handing a
  // bulk selection A's names while the screen shows B) with nothing here to
  // stop it.
  async function silentReload(): Promise<void> {
    const forPath = path;
    const forId = id;
    try {
      const r = await listFilesAction(id, forPath);
      if (r.error) return;
      if (forId !== idRef.current) return; // the server changed under us — discard, do not write
      if (pathRef.current !== forPath) return; // navigated away meanwhile
      const next = r.entries ?? [];
      onListing(next.map(e => e.name), false);
      setEntries(next);
      setUnread(false); // a real read landed — see `unread`'s own doc comment
    } catch {
      // best-effort — see the doc comment above
    }
  }

  const filteredEntries = filter.trim()
    ? entries.filter(e => e.name.toLowerCase().includes(filter.trim().toLowerCase()))
    : entries;
  const visibleEntries = sortEntries(filteredEntries, sortKey, sortDir);

  function onSort(key: SortKey) {
    if (key === sortKey) {
      setSortDir(d => (d === "asc" ? "desc" : "asc"));
    } else {
      setSortKey(key);
      setSortDir("asc");
    }
  }

  function onFilterChange(v: string) {
    setFilter(v);
  }

  return {
    path, entries, loading, msg, setMsg, unread,
    filter, onFilterChange, sortKey, sortDir, onSort,
    visibleEntries, load, loadUnconditional, reloadThenReport, silentReload,
  };
}
