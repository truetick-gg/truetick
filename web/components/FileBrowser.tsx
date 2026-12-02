"use client";
import { useEffect, useState, useRef } from "react";
import type { FileEntry } from "@/lib/api";
import { isArchiveName, type SortKey, type LoadResult } from "@/lib/files";
import { downloadUrl } from "@/lib/files";
import { useConfirm, useConfirmDismissAll, usePromptDismissAll } from "@/components/ui";
import type { MenuItem } from "@/components/files/FileRowMenu";
import { FileList } from "@/components/files/FileList";
import { FileTree } from "@/components/files/FileTree";
import { BulkBar } from "@/components/files/BulkBar";
import { FileEditor, type FileEditorHandle } from "@/components/files/FileEditor";
import { useFileListing } from "@/lib/useFileListing";
import { useFileSelection } from "@/lib/useFileSelection";
import { useFileMutations } from "@/lib/useFileMutations";
import { useFileDeletion } from "@/lib/useFileDeletion";
import { useFileUpload } from "@/lib/useFileUpload";
import { collectDropItems, itemsFromFileList } from "@/lib/dropEntries";
import { extractArchiveAction } from "@/app/actions";

// `running` and `levelName` come from the server the panel already loaded:
// a delete dialog that knows neither cannot warn about a live JVM holding
// these files, and cannot tell that the folder named "smp" IS the world.
export function FileBrowser({ id, running = false, levelName }: { id: string; running?: boolean; levelName?: string }) {
  // The open file itself — name, content, saved content, dirty, saving, the
  // save message, and the unsaved-edits beforeunload warning — all live in
  // FileEditor now (components/files/FileEditor.tsx). This component keeps
  // only the ONE piece those extracted mechanics can't own: `openName`, a
  // mirror of "which path (if any) is currently open" kept in sync via
  // FileEditor's onOpenChange callback. It exists here for two reasons that
  // have nothing to do with editor internals — FileList needs a live
  // boolean (`editorOpen`) to shrink the list when a file is open, which has
  // to be real React state to trigger FileList's own re-render, and
  // rename() needs to know whether the entry it's about to mutate IS the
  // open file, to decide whether its own discard-confirm applies. (del() has
  // no discard-confirm of its own — a delete is reported through load()'s
  // blanket "Discard unsaved changes?" prompt on the NEXT reload, same as
  // any other same-folder refresh; it does not read `openName`.)
  // `dirty` itself is read on demand via editorRef.current.isDirty() at the
  // moment a guard needs it (see load() below, and rename() in
  // lib/useFileMutations.ts), not mirrored into state here — see the
  // comment on FileEditorHandle for why that read can never be stale.
  const [openName, setOpenName] = useState<string | null>(null);
  const editorRef = useRef<FileEditorHandle>(null);
  const [dragActive, setDragActive] = useState(false);
  const [expanded, setExpanded] = useState(false);
  // "Unpack after upload" (2026-09-07-extract-archive, Task 7) — the checkbox
  // next to Upload. Local, un-persisted state: it is a per-action toggle, not
  // a saved preference, the same way `expanded` and `dragActive` above are.
  // useFileUpload only ever ACTS on this when the queue it was actually given
  // turns out to be a single non-folder archive file (see that hook's own
  // doc comment on `extractAfter`) — this component does not pre-filter
  // which uploads the checkbox "applies to" itself.
  const [extractAfter, setExtractAfter] = useState(false);
  // Bulk selection, by name — names are unique within one folder listing, so
  // a Set of them is enough without needing per-row ids. Cleared on a real
  // folder change (inside load(), below) and after a bulk delete completes;
  // NOT cleared by re-sorting or by a same-folder refresh (rename/copy/new
  // file all reload the current path) — only navigating away invalidates it.
  // The mechanics (toggle/range-select/select-all-visible/pruning against a
  // fresh listing/anchor tracking) live in useFileSelection; this component
  // only wires it to the two things it doesn't know about — which entries
  // are currently visible, and when a load() call is a folder change vs. a
  // same-folder refresh.
  const { selected, toggleSelect: toggleSelectRaw, selectAllVisible, resetAnchor, clear: clearSelection, pruneToListing } = useFileSelection();
  const rootRef = useRef<HTMLDivElement>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const folderInputRef = useRef<HTMLInputElement>(null);
  const confirm = useConfirm();
  // H4 (whole-branch review round 6) — see the id-triggered effect below for
  // where these are actually called.
  const dismissConfirm = useConfirmDismissAll();
  const dismissPrompt = usePromptDismissAll();

  // Navigation + listing core — path, entries, loading, msg, filter, sort,
  // and load()/reloadThenReport()/silentReload() — moved out to
  // lib/useFileListing.ts (S2b-2 Task 1). The hook owns none of selection or
  // the editor; it asks THIS component the three things it needs answered:
  // whether a fresh listing is about to land (onListing — pruneToListing is
  // wired straight through, unconditionally, since the hook fires it from
  // both load() and silentReload() alike and only THIS component knows which
  // one of those needs the selection pruned — both do), whether there is
  // something to lose (hasUnsaved — the live editorRef.current.isDirty()
  // read that used to sit inside load() itself), and whether it's OK to lose
  // it (confirmDiscard — the same "Discard unsaved changes?" dialog load()
  // used to show directly).
  //
  // Kept as a single `listing` object, deliberately NOT destructured into
  // bare `load`/`reloadThenReport`/`onSort`/`onFilterChange` names (review,
  // S2b-2d Task 1 round 2): those four each have a WRAPPED counterpart below
  // that does more than the hook's raw version, and a bare destructured name
  // sitting in scope is exactly what the mount/id effect below grabbed by
  // mistake the first time (it called the hook's raw load() directly,
  // because there was no local `load` yet at the point it was written —
  // see the effect's own comment). Reaching into `listing.load` etc. only at
  // the one place each wrapper is actually built means there is no
  // similarly-named raw identifier lying around for a future call site to
  // pick up instead. `path`/`entries`/`loading`/`msg`/`setMsg`/`filter`/
  // `sortKey`/`sortDir`/`visibleEntries`/`silentReload` have no such
  // wrapped counterpart — nothing else can be "the wrong one" — so those are
  // destructured normally.
  const listing = useFileListing({
    id,
    onListing: (names, folderChanged) => pruneToListing(names, folderChanged),
    confirmDiscard: () => confirm({
      title: "Discard unsaved changes?",
      // Every load() refreshes the listing and closes the open file with it
      // — navigating a breadcrumb, opening a folder, and the same-folder
      // refresh that follows a delete/rename/copy/upload alike. The old
      // "Navigating away will lose them" named only the first of those, so
      // the prompt that interrupts a post-delete refresh described a
      // navigation that isn't happening.
      body: "You have unsaved edits in the open file. Refreshing the file list closes it and loses them.",
      confirmLabel: "Discard",
    }),
    hasUnsaved: () => !!editorRef.current?.isDirty(),
  });
  const {
    path, entries, loading, msg, setMsg, unread,
    filter, sortKey, sortDir, visibleEntries, silentReload,
  } = listing;

  // The one thing the fixed onListing/confirmDiscard/hasUnsaved trio can't
  // express: load()'s ORIGINAL body closed the open editor unconditionally
  // once the discard gate passed, dirty or not — but that can't live inside
  // onListing (lib/useFileListing.ts), because onListing ALSO fires from
  // silentReload(), which must NOT close the editor (see silentReload's own
  // doc comment there — closing it there is exactly the regression
  // file-collision.test.tsx's "a FAILED rename must not close the editor"
  // pins against). So it's a thin wrapper here instead, around both `load`
  // and `reloadThenReport` (every mutation hook below is handed
  // reloadThenReport, not load, for its own post-mutation refresh — wrapping
  // only `load` would miss all of them). Only ok on "ok": unlike the
  // original load(), which closed the editor unconditionally before even
  // attempting the fetch, this leaves the editor (and any unsaved edits)
  // alone when the underlying reload comes back "cancelled" or "failed" —
  // in particular, a plain network error on an unrelated refresh no longer
  // silently discards work the owner was never actually asked to give up.
  // Locked in by file-browser-listing-wrapper.test.tsx.
  async function load(p: string): Promise<LoadResult> {
    const r = await listing.load(p);
    if (r === "ok") editorRef.current?.close();
    return r;
  }

  // Whole-branch review (Important, I2): the folder tree (FileTree,
  // components/files/FileTree.tsx) caches each node's children on first
  // expand and has no way to know on its own when a mutation made through
  // the LIST — 240px away — has changed that folder's contents. Deleting a
  // folder from the row menu left the tree still offering it (clicking it
  // navigated to a 404); creating one left the tree not showing it at all,
  // reading as "it wasn't created". `treeInvalidate` is the signal, hoisted
  // here (the composition root, since it has to reach a sibling component):
  // a path — the folder whose CHILD LIST just changed, which is always the
  // CURRENT `path` at the moment of the call, since every mutation wired to
  // reloadThenReport (del/bulkDelete/rename/copy/newFile/newFolder/upload)
  // targets an entry directly inside it — plus a token that increments on
  // every outcome except "superseded". Captured as `forPath` BEFORE awaiting
  // listing.reloadThenReport, not read from `path` after: `path` is this
  // hook's own render-time value, which by the time the await resolves could
  // already reflect a navigation the owner made while the mutation's reload
  // was still in flight — capturing up front ties the signal to the folder
  // the MUTATION actually happened in, not whatever is on screen when it
  // finishes. The plain `load` above deliberately does NOT bump this —
  // navigating around does not mutate anything, so it has nothing to
  // invalidate. FileTree reacts to the signal by dropping that path (and its
  // cached subtree — see that component's own comment on its `invalidate`
  // prop, whole-branch review round 3, Minor 7) from its own cache and, if
  // it was currently expanded, refetching it immediately.
  //
  // Whole-branch review round 3 (Important 2, blocking): this used to bump
  // ONLY on "ok" — but every caller of reloadThenReport (del/bulkDelete/
  // rename/copy/newFile/newFolder/upload, via useFileDeletion.ts /
  // useFileMutations.ts / useFileUpload.ts) invokes it AFTER its own mutating
  // request has already succeeded; reloadThenReport only refreshes the
  // LISTING and reports the outcome. Bumping only on "ok" meant a delete
  // whose OWN follow-up reload came back "cancelled" (the owner declined an
  // unrelated dirty-editor discard prompt) or "failed" (a network blip on
  // that reload) left the tree offering a folder that was already gone on
  // the server — and it never healed on its own: the token simply never
  // moved, so no LATER successful reload (of a different, unrelated
  // mutation) could retroactively invalidate it either. "superseded" is the
  // one outcome that's still excluded, deliberately: `id` itself moved on
  // (a server switch) while this reload's fetch was in flight, so `forPath`
  // names a folder on a server that is no longer on screen — bumping it
  // would point FileTree's own invalidation at the WRONG (new) server's
  // tree, which has no reason to share that path's meaning.
  const [treeInvalidate, setTreeInvalidate] = useState<{ path: string; token: number }>({ path: "", token: 0 });

  async function reloadThenReport(done: string): Promise<LoadResult> {
    const forPath = path;
    const r = await listing.reloadThenReport(done);
    if (r === "ok") editorRef.current?.close();
    if (r !== "superseded") {
      setTreeInvalidate(prev => ({ path: forPath, token: prev.token + 1 }));
    }
    return r;
  }

  // Tracks the id the LAST id-triggered load ran for, so the effect below can
  // tell a genuine server switch apart from the initial mount (both fire this
  // effect; only one of them is a switch). Assigned during the effect itself,
  // not on every render — see that effect for why.
  // `webkitdirectory` is what turns a file input into a FOLDER picker. It is
  // set through the ref rather than in JSX because React's typings have no
  // such attribute — the same reason FileList sets `indeterminate` this way —
  // and casting the props object to `any` to sneak it in would trade a typed
  // component for a silent one.
  useEffect(() => {
    const el = folderInputRef.current;
    if (!el) return;
    el.setAttribute("webkitdirectory", "");
    el.setAttribute("directory", "");
  }, []);

  // A drop can carry a folder, and a folder is ONLY visible through the entry
  // API. `.files` is captured first and used as the fallback: the DataTransfer
  // is emptied once this handler returns, so reading it after the walk's first
  // await would find nothing.
  async function onDropTransfer(data: DataTransfer) {
    const flat = data.files;
    const walked = await collectDropItems(data.items);
    await uploadFiles(walked.length > 0 ? walked : flat);
  }

  const prevIdRef = useRef(id);

  // Whole-branch review round 4 (Critical): a SEPARATE confirm() dialog from
  // `confirmDiscard` above, not a reuse of it — that one's body ("Refreshing
  // the file list closes it and loses them") describes a CONDITIONAL
  // refresh, true for in-place navigation (decline = the list stays put) but
  // no longer true for a server switch once the effect below stopped gating
  // the listing reload on this answer: the list now ALWAYS ends up showing
  // the new server (see loadUnconditional below), regardless of what the
  // owner clicks here. Reusing that wording would have kept making a claim
  // that was no longer true, just for a different reason than the one that
  // got flagged. This question only decides the EDITOR's fate.
  // `listReloaded` (whole-branch review round 6, H8, Important): the round-4
  // body above unconditionally claimed "the file list below already shows
  // the new server" — true when the switch's own reload succeeds, but round
  // 5 taught this file that a switch's reload can also FAIL (and, on
  // failure, explicitly EMPTIES the list rather than leaving it showing the
  // new server at all — see loadUnconditional's own comment). The MESSAGE
  // shown after a decline was correctly gated on the outcome (`r === "ok"`,
  // below) when that was fixed, but this DIALOG, shown BEFORE the outcome is
  // known to matter here, was left making the same claim unconditionally.
  // Branches on the outcome instead of dropping the claim outright, so the
  // common (successful) case keeps saying something concrete and true.
  function askDiscardOnSwitch(listReloaded: boolean): Promise<boolean> {
    return confirm({
      title: "Discard unsaved changes?",
      body: listReloaded
        ? "You have unsaved edits in the file that was open on the previous server. The file list below already shows the new server. Discard closes the editor and loses the edits; declining keeps the editor open, but it will not save until you reopen the file here."
        : "You have unsaved edits in the file that was open on the previous server, and the new server's own file list could not be loaded (see the error above). Discard closes the editor and loses the edits; declining keeps the editor open, but it will not save until you reopen the file here.",
      confirmLabel: "Discard",
    });
  }

  // The mount/id-triggered first load. Lives HERE, not inside
  // lib/useFileListing.ts (review, S2b-2d Task 1 round 2 — Critical): an
  // earlier version had this effect inside the hook, calling the hook's own
  // RAW load() directly — which structurally cannot reach the WRAPPED
  // `load` above (that wrapper is defined one scope up in THIS component and
  // does not exist while the hook body runs). ServerSections.tsx keeps one
  // FileBrowser instance mounted across a server switch (it keys panes by
  // SECTION id, "files", not by server), so switching servers only changes
  // this `id` prop on a LIVE instance — the raw-load version left a dirty
  // editor open, still showing the PREVIOUS server's content, after the
  // owner agreed to discard it; a Save from there would have written that
  // stale content into the NEW server's file. Locked in by
  // file-browser-listing-wrapper.test.tsx's server-switch test.
  //
  // Whole-branch review (Critical, C1): that fix only closed the editor when
  // the reload for the NEW server came back "ok". A server SWITCH needs the
  // editor closed (once the owner agrees) no matter how the new server's own
  // reload went — including a failed fetch (node unreachable, server
  // stopped, a transient blip) — since whatever was open belonged to the OLD
  // server and is invalid on the new one regardless.
  //
  // Whole-branch review round 4 (Critical): a LATER version of this effect
  // still routed the listing reload itself through `listing.load` (the
  // GATED version, above) even on a switch — declining its confirmDiscard()
  // returned "cancelled" before ever touching `path`/`entries`, so the LIST
  // kept showing the OLD server's names while `id` (and every mutation hook
  // below — useFileDeletion/useFileMutations/useFileUpload, all constructed
  // from the CURRENT `id` prop) had already moved to the NEW server. A row
  // click on that stale-but-visible list then sent a mutation to the NEW
  // server carrying a name only ever valid on the OLD one — silently
  // deleting or overwriting an unrelated file (`server.properties`/
  // `plugins`/`world`/`logs` exist on nearly every server). Reproduced with
  // per-id distinguishable listings: after declining, the list kept
  // rendering server A's own entry, never B's.
  //
  // The fix: the two concerns this effect handles — "does the LIST reflect
  // the current server" and "what happens to a dirty EDITOR from the old
  // one" — are no longer coupled through one gated call. The listing reload
  // goes through `listing.loadUnconditional` (lib/useFileListing.ts): no
  // discard gate at all, so the list unconditionally ends up matching
  // whichever server `id` currently names — the same guarantee every
  // mutation hook already assumes. The editor question is asked separately,
  // right below, via `askDiscardOnSwitch` above — declining leaves the
  // editor open, pinned to the OLD server, and already refused by
  // FileEditor's own `forId` guard (layer 2, C1) if Save is attempted before
  // it's reopened here. Locked in by file-browser-listing-wrapper.test.tsx's
  // per-id-distinguishable-listings regression test.
  useEffect(() => {
    const switching = prevIdRef.current !== id;
    prevIdRef.current = id;
    // Whole-branch review round 6 (H4, Important): dismisses any confirm/
    // prompt dialog left open from the OLD server the instant a switch is
    // detected — synchronously, in the SAME tick, before the async reload
    // below even starts. Both providers resolve every pending request the
    // same way a Cancel/Escape already would (false/null — see their own
    // comments), so every awaiting call site (confirmOverwrite, the rename/
    // copy discard-confirm, del()'s own confirm, a New Folder prompt, …)
    // unwinds through its EXISTING decline path with no new code needed
    // there. Without this, a dialog titled for a file that exists only on
    // the OLD server sat over the NEW server's now-current list, fully
    // interactive — confirming it still mutated the OLD server (every
    // dialog's owning closure is frozen on whichever id was current when it
    // opened) while reporting nothing, since that mutation's own reload is
    // superseded the moment it runs. Reachable via browser Back/Forward and
    // keyboard navigation, not just a stray click.
    if (switching) {
      dismissConfirm();
      dismissPrompt();
    }
    let cancelled = false;
    (async () => {
      const r = await listing.loadUnconditional("");
      // A newer id-triggered effect already superseded this one (id changed
      // again before this call resolved) — that effect owns the editor
      // decision now, off its OWN reload, not this stale one's.
      if (cancelled) return;
      if (r === "superseded") return;
      if (!switching || !editorRef.current?.isDirty()) {
        // Mount (switching false — nothing has ever been opened yet, so
        // isDirty() is always false here) or a switch with nothing at risk:
        // nothing to ask about, and closing an already-closed editor is a
        // harmless no-op for the mount case.
        editorRef.current?.close();
        return;
      }
      const ok = await askDiscardOnSwitch(r === "ok");
      // The prompt above can itself outlive a THIRD switch — same reasoning
      // as the guard right above it.
      if (cancelled) return;
      if (ok) {
        editorRef.current?.close();
      } else if (r === "ok") {
        // Whole-branch review round 3 (Important 3), re-verified true under
        // round 4's restructuring: the list genuinely does show the NEW
        // server now, so this claim no longer depends on the owner never
        // trying anything — it is simply true the instant it's said.
        //
        // Gated on `r === "ok"` (whole-branch review round 5, Critical):
        // when the reload itself FAILED, `listing.loadUnconditional` has
        // already put its own error into `msg` (and cleared the stale
        // entries — see that function's own comment). That error is the
        // more current fact — same reasoning reloadThenReport's own
        // "failed" branch already uses (lib/useFileListing.ts) — so this
        // generic "kept your edits" sentence must not overwrite it. The
        // editor's own refusal-to-save message (FileEditor's `forId`
        // guard) still explains the editor's half at Save time regardless.
        setMsg("Switched servers, but the file open here is still from the previous server. It was kept, but it will not save until you reopen it on this one.");
      }
    })();
    return () => { cancelled = true; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id]);

  // The anchor is an INDEX into visibleEntries — re-sorting or re-filtering
  // can put a different row at that same index, so a Shift+click right
  // after either must not extend from wherever the old order happened to
  // leave it. resetAnchor is a useFileSelection concern the listing hook
  // deliberately doesn't know about (same reasoning as onListing above), so
  // it's threaded in here rather than inside lib/useFileListing.ts.
  function onSort(key: SortKey) {
    resetAnchor();
    listing.onSort(key);
  }
  function onFilterChange(v: string) {
    resetAnchor();
    listing.onFilterChange(v);
  }

  // FileTree's one gesture callback (S2b-2d Task 4) — "a folder was chosen,
  // here is its path" (see FileTree.tsx's own module comment). Wired to the
  // WRAPPED `load` above, the same one every other navigation entry point
  // here uses (the breadcrumb buttons, FileList's onOpenDir) — never to
  // `listing.load` directly, and FileTree is never handed `listing` itself
  // as a prop. `listing.load` cannot run the discard-unsaved gate (it has no
  // access to editorRef) or close the editor on success; the WRAPPED `load`
  // is the only version that does both, via confirmDiscard/hasUnsaved passed
  // into useFileListing above. This is the exact seam Task 1's review
  // flagged (progress.md, "CARRY INTO TASK 3/4") and Task 3 built
  // `onSelectFolder: (path: string) => void` deliberately unable to protect
  // against by itself — the guard is this call site alone, not the type.
  // Locked in by file-browser-tree.test.tsx's "asks before discarding
  // unsaved edits when a tree node is clicked".
  function onSelectFolder(p: string) {
    load(p);
  }

  // Esc leaves the full-window mode. The overlay covers the page; letting
  // the page scroll behind it moves content the owner cannot see, so scroll
  // is locked for as long as the mode is on, and restored on close AND on
  // unmount (navigating away mid-expand must not leave the body locked).
  useEffect(() => {
    if (!expanded) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      // The top layer owns the key: Confirm.tsx's dialog (`.modal-back`) and
      // FileRowMenu's row menu (`role="menu"`) both listen for Escape on
      // window too, each to close only itself. Without deferring to whichever
      // of those is on top, Escape would ALSO exit Expand behind it —
      // surprising, even though nothing is lost. Found on DEV: with a row's
      // ⋯ menu open inside Expand, one Escape closed the menu AND left
      // Expand, because only the dialog case was covered here. Both checks
      // are live DOM queries at key time, not a captured value, so they see
      // whatever is actually on top at the moment Escape is pressed.
      if (document.querySelector(".modal-back")) return;
      if (document.querySelector('[role="menu"]')) return;
      setExpanded(false);
    };
    window.addEventListener("keydown", onKey);
    const prev = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => { window.removeEventListener("keydown", onKey); document.body.style.overflow = prev; };
  }, [expanded]);

  // …and "on unmount" is not enough, because this component is never
  // unmounted by a section switch. ServerSections keeps every pane MOUNTED and
  // toggles the `hidden` attribute (deliberately — unsaved edits survive the
  // switch), so switching away from Files while expanded left the body locked
  // at overflow:hidden while `.fm-expanded` stopped painting: an unscrollable
  // page with nothing on screen explaining it and no visible control to undo
  // it. Watching the pane's `hidden` attribute is the direct fix — it turns
  // the mode OFF rather than papering over one of its side effects, so the
  // owner also doesn't return to Files hours later to a full-window overlay
  // they don't remember opening.
  useEffect(() => {
    if (!expanded) return;
    const pane = rootRef.current?.closest<HTMLElement>('[role="tabpanel"]');
    if (!pane) return;
    const obs = new MutationObserver(() => { if (pane.hidden) setExpanded(false); });
    obs.observe(pane, { attributes: true, attributeFilter: ["hidden"] });
    return () => obs.disconnect();
  }, [expanded]);

  const join = (a: string, b: string) => (a ? `${a}/${b}` : b);

  // Opening a file is FileEditor's own flow now (the discard-if-dirty
  // confirm, the fetch, and taking the editor over all live there — see
  // FileEditorHandle.openFile) — this just resolves the row name to a full
  // path and hands it off. FileList still calls this by NAME (its rows only
  // know their own name, not the folder they're in), so `join` stays here.
  function openFile(name: string) {
    editorRef.current?.openFile(join(path, name));
  }
  // A plain click toggles one row; Shift+click extends from the last row a
  // plain click touched to this one, in whichever direction that is. `index`
  // is the row's position in `visibleEntries` — the same filtered+sorted
  // order FileList renders — so the range is resolved against what's
  // actually on screen, not the raw fetch order. The mechanics live in
  // useFileSelection; this wrapper only supplies the names of what's
  // currently visible, since the hook has no reason to know about FileEntry.
  function toggleSelect(name: string, index: number, shiftKey: boolean) {
    toggleSelectRaw(name, index, shiftKey, visibleEntries.map(e => e.name));
  }

  // Only touches the entries CURRENTLY rendered (visibleEntries — already
  // filtered) — a name hidden by the filter is left exactly as it was, so
  // toggling select-all while filtered can never select (or deselect) a row
  // the owner cannot see.
  function onSelectAllChange(checked: boolean) {
    selectAllVisible(visibleEntries.map(e => e.name), checked);
  }

  // del (single row) and bulkDelete — a pure move out of this file into
  // lib/useFileDeletion.ts (S2b-2b Task 3); see that hook for the mechanics
  // (the StatPath measurement, the bulkDeleteGate/needsTypedConfirmation
  // gate, and the partial-failure bookkeeping). `entries` is passed as the
  // full current-folder listing, never `visibleEntries` (filtered by the
  // search box) — same reasoning as takenNames/dirNames below: a filter
  // hides rows, it does not free them from being deleted, and BulkBar's "N
  // selected" counts the whole Set regardless of what the filter currently
  // shows.
  const { del, bulkDelete, bulkBusy, deleteBusy } = useFileDeletion({
    id,
    path,
    entries,
    selected,
    clearSelection,
    running,
    levelName,
    reloadThenReport,
    setMsg,
  });

  // Create file/folder, rename, copy — the four name inputs that used to read
  // window.prompt() and check entryNameError AFTER it returned (the dialog was
  // already closed by then, and a rejection landed in `msg`, a status line the
  // owner had stopped looking at) and now run through usePrompt (Task 1,
  // components/ui/Prompt.tsx), a modal whose `validate` gates the confirm
  // button live. Moved out to lib/useFileMutations.ts (S2b-2a Task 5) — see
  // that file for the mechanics and the incident (firsmp, 2026-07-27) the
  // validation guards against. `path`/`openName`/`editorRef` are passed in
  // because this component still owns navigation and the open-file mirror;
  // `reloadThenReport` is passed in because refreshing the listing after a
  // mutation is the same load() every other mutation here already uses.
  // Built from `entries` (the full current-folder listing), never
  // `visibleEntries` (filtered by the search box) — same reasoning as the
  // bulk-selection resolution above: a filter hides rows, it does not free
  // up the name. Building this from the filtered list would let an active
  // filter make New File/New Folder silently overwrite a hidden entry — the
  // exact defect this task closes, just gated behind a filter instead of
  // always reproducible.
  const takenNames = new Set(entries.map(e => e.name));
  // Which of those taken names is a DIRECTORY — needed alongside takenNames
  // (not instead of it) so rename()/copy() can tell a collision they can
  // resolve (a plain file replacing a plain file) from one they cannot (a
  // directory on either side): the backend's Copy either fails outright
  // (root.Mkdir(dst) on an existing dst returns EEXIST before anything is
  // copied) or, before the S2b-2b Task 2 review fix
  // (internal/files/files.go), silently deleted the pre-existing destination
  // first. Built from the same full listing as takenNames, for the same
  // reason (a filter hides rows, it does not free the name or change its
  // kind).
  const dirNames = new Set(entries.filter(e => e.isDir).map(e => e.name));
  const { newFile, newFolder, rename, copy, extractHere, mutationBusy } = useFileMutations({
    id,
    path,
    openName,
    editorRef,
    reloadThenReport,
    silentReload,
    setMsg,
    takenNames,
    dirNames,
  });

  function rowMenu(e: FileEntry): MenuItem[] {
    return e.isDir
      ? [
          { label: "Rename", onSelect: () => rename(e.name, e.isDir) },
          { label: "Copy", onSelect: () => copy(e.name, e.isDir) },
          { label: "Delete", onSelect: () => del(e.name, e.isDir), danger: true },
        ]
      : [
          { label: "Download", onSelect: () => {}, href: downloadUrl(id, join(path, e.name)) },
          { label: "Rename", onSelect: () => rename(e.name, e.isDir) },
          { label: "Copy", onSelect: () => copy(e.name, e.isDir) },
          // Extract here (2026-09-07-extract-archive, Task 6): only for the
          // archive formats ExtractArchive actually accepts — see
          // isArchiveName's own comment (lib/files.ts) for why offering it
          // elsewhere would promise an operation guaranteed to fail.
          ...(isArchiveName(e.name)
            ? [{ label: "Extract here", onSelect: () => extractHere(e.name) }]
            : []),
          { label: "Delete", onSelect: () => del(e.name, e.isDir), danger: true },
        ];
  }

  // uploadFiles (picked or dropped) — a pure move out of this file into
  // lib/useFileUpload.ts (S2b-2b Task 4); see that hook for the mechanics
  // (the per-file "Overwrite X?" confirm, the sequential one-POST-per-file
  // loop, and why declining one file no longer gets silently folded into a
  // false "Uploaded N" claim). `entries` is passed as the full current-folder
  // listing, never `visibleEntries` (filtered by the search box) — same
  // reasoning as takenNames/dirNames and useFileDeletion's entries above: a
  // filter hides rows, it does not free the name for collision purposes.
  //
  // `blocked` is every OTHER in-flight mutation's busy flag, computed here
  // (before this hook, from the three hooks called above it) rather than
  // from the combined `busy` below — `busy` itself includes `uploading`,
  // which this hook already guards against on its own, and threading the
  // combined value back in would be circular (busy needs `uploading`,
  // uploading comes from this call). Whole-branch review, Important 1: the
  // drop zone was a fifth entry point into uploadFiles that read no busy
  // flag at all, so a drag-and-drop during (for one example) a folder
  // delete's own "Measuring…" window could start an upload race on top of
  // it — see this hook's own comment on `blocked` for why the guard has to
  // live here, not only in FileList's disabled rendering.
  const { uploadFiles, uploading } = useFileUpload({
    id,
    path,
    entries,
    reloadThenReport,
    setMsg,
    blocked: bulkBusy || deleteBusy || mutationBusy,
    extractAfter,
    // A thin wrapper, not the imported binding passed straight through: most
    // of this file's own test suite mocks "@/app/actions" without every
    // export (only file-extract.test.tsx and use-file-upload.test.ts, whose
    // subject IS extraction, need to). Passing `extractArchiveAction` itself
    // here would READ that binding on every render (an object-literal
    // property value is evaluated immediately, unlike useFileMutations.ts's
    // own reference — which sits inside extractHere's body, read only when
    // extractHere is actually called) — and Vitest's mocked-module guard
    // throws the moment an unmocked named export is read at all, not just
    // called, which broke every other FileBrowser test the instant this line
    // was added. The arrow function defers that same read to the moment
    // extractAfter's single-archive condition (useFileUpload.ts) actually
    // calls it — which no test outside this feature does.
    extractArchive: (archiveId, archivePath, dest) => extractArchiveAction(archiveId, archivePath, dest),
  });

  // S2b-2b Task 5 (round 2 review): the one notion of "busy" that gates
  // every entry point into a NEW mutation while one is already running with
  // no modal covering the screen — del()'s "Measuring…" window and
  // everything after it up to its own reload, bulkDelete's identical span,
  // uploadFiles' per-file loop between confirms, and (added in review round
  // 2 — the first pass left this hook out entirely) rename/copy/newFile/
  // newFolder's own action+reload tail, from the moment the owner's last
  // prompt/confirm resolves. Deliberately NOT a fifth piece of state: it is
  // recomputed from the four hooks' own booleans on every render, so it
  // cannot drift out of sync with them the way a separately-tracked flag
  // could (forget to flip it in one of four places and it lies forever).
  // Gates: the Upload button, New File, New Folder (all three already read
  // `uploading` alone before this task — now they read this instead, so a
  // bulk delete, a single folder delete's measurement, or a rename/copy in
  // flight locks them too), FileList's single `busy` prop — which now gates
  // BOTH the ⋯ menu on every row (the door the task brief's race actually
  // opens through: a different row's Rename starting while a confirmed
  // delete is still running) AND the drop zone (Important 1) from that one
  // prop, not two separately-passed ones carrying the same value (see
  // FileList's own comment on `busy` for why that collapse happened) — and
  // BulkBar's own "Delete selected" (widened from the bare `bulkBusy` it
  // read before — strictly a superset of what already disabled it, so
  // nothing that used to be blocked stops being blocked).
  //
  // BulkBar's "Clear" deliberately does NOT read this broad `busy` — it
  // only ever touches the local selection Set, never the server, so an
  // unrelated upload or a different row's delete/rename cannot conflict
  // with it. It keeps reading `bulkBusy` alone (passed as `clearDisabled`
  // below), the narrower flag that actually describes its one hazard:
  // clearing the selection out from under a BULK delete's own in-flight
  // measurement (see BulkBar.tsx's own comment).
  const busy = !!uploading || bulkBusy || deleteBusy || mutationBusy;

  // A drag that started before `busy` flipped true (whole-branch re-review,
  // cheap item) keeps FileList's green "you can drop here" border lit even
  // though the drop it now invites would be refused — dragOver/dragEnter
  // are gated going forward (FileList's own `busy` check), but neither
  // fires again on its own just because busy changed mid-drag. Clearing the
  // affordance the instant busy becomes true, regardless of whether a new
  // drag event arrives, keeps the border honest without waiting for one.
  useEffect(() => {
    if (busy) setDragActive(false);
  }, [busy]);

  return (
    // Whole-branch review (Important, I3): components.css's `.fm-expanded`
    // grid gives the editor a `1fr` grid TRACK, sized from free space, not
    // content — FileEditor renders null while `openName` is null, but the
    // empty area still claims its full third of the row (562px of blank
    // space at 1440px — see components.css's own comment on `.fm-expanded`
    // for the padding/gap math, whole-branch review round 3, Minor 8 — in
    // the mode built to make editing BIGGER). This
    // component already knows whether a file is open (`openName`, the
    // mirror FileEditor's onOpenChange keeps in sync — see the block comment
    // on it near the top of this file) — `fm-no-editor` exposes that as a
    // class so components.css can drop the TRACK itself, not just leave its
    // area empty, letting tree/list widen to fill the space. Only means
    // anything under `.fm-expanded` (components.css scopes every rule
    // `.fm-expanded.fm-no-editor …`); harmless as a no-op class name while
    // inline.
    <div ref={rootRef} className={"mono" + (expanded ? " fm-expanded" : "") + (openName === null ? " fm-no-editor" : "")}>
      {/* Breadcrumbs. `fm-toolbar` only matters in Expand (components.css
          grid-area: toolbar, spanning all three tree/list/editor columns);
          inline mode ignores it (no .fm-expanded ancestor to match). */}
      <div className="fm-toolbar" style={{ marginBottom: 8, display: "flex", gap: 6, flexWrap: "wrap", alignItems: "center" }}>
        <button className="mono" style={{ color: "var(--grass-bright)", cursor: "pointer" }} onClick={() => load("")}>/</button>
        {path.split("/").filter(Boolean).map((seg, i, all) => (
          <span key={i} style={{ display: "inline-flex", gap: 6 }}>
            <button className="mono"
              style={{ color: i === all.length - 1 ? "var(--text)" : "var(--grass-bright)", cursor: "pointer" }}
              onClick={() => load(all.slice(0, i + 1).join("/"))}>
              {seg}
            </button>
            {i < all.length - 1 && <span style={{ color: "var(--text-mute)" }}>/</span>}
          </span>
        ))}
        {msg && <span style={{ marginLeft: 12, color: "var(--text-mute)" }}>{msg}</span>}
        <input ref={fileInputRef} type="file" multiple style={{ display: "none" }}
          aria-hidden="true"
          onChange={e => { uploadFiles(e.target.files); e.target.value = ""; }} />
        {/* The folder picker reports its tree through webkitRelativePath, which
            itemsFromFileList turns into the same items the drop walk produces. */}
        <input ref={folderInputRef} type="file" multiple style={{ display: "none" }}
          aria-hidden="true"
          onChange={e => { uploadFiles(itemsFromFileList(e.target.files)); e.target.value = ""; }} />
        {/* `marginLeft: "auto"` on Upload (not on the checkbox below anymore
            — see that label's own comment for why it moved) is what pushes
            this whole button group to the toolbar's right edge, same as
            before; breadcrumbs/msg keep the left side. */}
        <button className="btn" style={{ marginLeft: "auto" }} disabled={busy}
          onClick={() => fileInputRef.current?.click()}>
          {uploading ?? "Upload"}
        </button>
        {/* Dropping a folder works too, but a drop zone is undiscoverable and
            some setups never produce entries at all — this button is the way
            in that does not depend on either. */}
        <button className="btn" disabled={busy}
          onClick={() => folderInputRef.current?.click()}>
          Upload Folder
        </button>
        <button className="btn" disabled={busy} onClick={newFile}>New File</button>
        <button className="btn" disabled={busy} onClick={newFolder}>New Folder</button>
        <button className="btn" onClick={() => setExpanded(e => !e)}>{expanded ? "Close" : "Expand"}</button>
      </div>

      {/* "Unpack after upload" (2026-09-07-extract-archive, Task 7) — the
          second entry point onto the exact same extract RPC "Extract here"
          (row menu, Task 6) already calls; see useFileUpload's own doc
          comment on `extractAfter`/`extractArchive` for why this is a
          client-side CHAIN, not a second server operation.

          Its own row, below the button row and above FileList's own filter
          box (S2b-2d's SearchBox, rendered inside <FileList> right after
          this toolbar) — moved out of the `fm-toolbar` flex row it used to
          share with the five buttons above (review, screenshot at ~1280px):
          the disclosure text is required wording and does not fit next to
          five buttons on one line without wrapping the row — Upload alone
          on its own first line, the other four buttons wrapping below it,
          with this checkbox squeezed in between the breadcrumb row and
          Upload. The FIX is the layout, not the words — the label below is
          character-for-character the same required disclosure, still
          pinned by file-extract.test.tsx's accessible-name assertion, which
          does not (and must not) depend on which row it renders in.
          Left-aligned (no `marginLeft: "auto"` — that was what pushed it
          into the crowded right edge of the button row in the first place);
          disabled on the same `busy` gate as Upload itself: no reason to
          let the owner change what a click on Upload will do while a
          different mutation is already running.

          Review round 1 (Critical, unchanged by this layout fix): this
          checkbox IS the consent step for an overwrite — there is no second
          dialog after the upload lands (that's the whole design: a chain in
          the client, one risky server operation, two buttons) — so the
          label has to say what ticking it authorises, the same way
          extractHere's own confirm dialog body does ("Files with the same
          names in this folder will be replaced."), not just name the
          feature. The box is also deliberately left STICKY across uploads
          (ruled on in review): a persistent, visible preference the owner
          explicitly ticked is honest as long as the label keeps disclosing
          the consequence every time it's read — silently unticking it after
          one use would be its own small dishonesty in the other
          direction. */}
      <div style={{ marginBottom: 8 }}>
        <label style={{ display: "inline-flex", alignItems: "center", gap: 4, cursor: busy ? "default" : "pointer" }}>
          <input type="checkbox" checked={extractAfter} disabled={busy}
            onChange={e => setExtractAfter(e.target.checked)} />
          Extract after upload (replaces files with the same name)
        </label>
      </div>

      {/* Only mounted while the selection is non-empty — BulkBar has no
          "nothing selected" state of its own to render. */}
      {selected.size > 0 && (
        <BulkBar
          count={selected.size}
          // Selected but not on screen right now. `selected` is pruned against
          // the listing on every load, so every name in it exists in
          // `entries` — the only thing that can hide one is the filter.
          hiddenCount={selected.size - visibleEntries.filter(e => selected.has(e.name)).length}
          onDelete={bulkDelete}
          onClear={clearSelection}
          busy={busy}
          clearDisabled={bulkBusy}
        />
      )}

      {/* Folder tree — Expand only (S2b-2d Task 4). There is no width for it
          in the inline pane; components.css only gives `.fm-tree` a grid
          area under `.fm-expanded`, so mounting it unconditionally would
          just as easily have "worked" inline (an unstyled block above the
          list) without anything catching the mistake — the `expanded` guard
          here is the actual enforcement, not the stylesheet. `selectedPath`
          is `path` (read-only, for the tree to mark the matching node);
          `onSelectFolder` is the wrapper above, never `listing.load`. */}
      {expanded && (
        <div className="fm-tree">
          <FileTree id={id} selectedPath={path} onSelectFolder={onSelectFolder} invalidate={treeInvalidate} />
        </div>
      )}

      {/* File list (drop-zone) */}
      <FileList
        entries={visibleEntries}
        totalCount={entries.length}
        loading={loading}
        unread={unread}
        expanded={expanded}
        editorOpen={openName !== null}
        dragActive={dragActive}
        onDragActive={setDragActive}
        onDropFiles={onDropTransfer}
        // A blocked drop used to be silent (whole-branch re-review, cheap
        // item) — the owner drags a file onto the list while busy, nothing
        // happens, and nothing says why. Reused the exact wording style of
        // useFileUpload's own per-file "Overwrite X?" body: name what
        // happened, name what to do about it.
        onBlockedDrop={() => setMsg("Busy with another action. Try the drop again once it finishes.")}
        onOpenDir={name => load(join(path, name))}
        onOpenFile={openFile}
        rowMenu={rowMenu}
        busy={busy}
        query={filter}
        onQueryChange={onFilterChange}
        sortKey={sortKey}
        sortDir={sortDir}
        onSort={onSort}
        selected={selected}
        onToggleSelect={toggleSelect}
        onSelectAllChange={onSelectAllChange}
      />

      {/* Editor */}
      <FileEditor
        ref={editorRef}
        id={id}
        expanded={expanded}
        onOpenChange={setOpenName}
        onError={setMsg}
      />
    </div>
  );
}
