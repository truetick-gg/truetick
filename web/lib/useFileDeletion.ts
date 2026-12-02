"use client";
import { createElement, useState } from "react";
import { deleteFileAction, statPathAction } from "@/app/actions";
import {
  folderDeleteBody,
  isDangerousFolder,
  bulkDeleteGate,
  needsTypedConfirmation,
  type PathStatLike,
  type BulkSelectableEntry,
  type LoadResult,
} from "@/lib/files";
import { useConfirm } from "@/components/ui";
import { IconTrash } from "@/components/icons";

interface UseFileDeletionArgs {
  id: string;
  /** Current folder — every deleted path is this joined with the entry's own name. */
  path: string;
  /** The CURRENT folder's full listing (not `visibleEntries`, the
   *  filtered/sorted one FileList renders) — bulkDelete resolves the
   *  selection against this, same reasoning as useFileMutations'
   *  takenNames/dirNames: a filter hides rows, it does not free them from
   *  being deleted, and BulkBar's "N selected" counts the whole Set
   *  regardless of what the filter currently shows. Typed as
   *  BulkSelectableEntry (lib/files.ts) — the exact shape bulkDeleteGate
   *  needs — rather than the fuller FileEntry (lib/api.ts), so this hook has
   *  no reason to know about the server-only module that type lives in.
   */
  entries: BulkSelectableEntry[];
  /** Bulk selection, by name (see useFileSelection). */
  selected: ReadonlySet<string>;
  /** Empties the bulk selection — bulkDelete's empty-selection backstop, and
   *  the bar taking itself down once a bulk delete actually completes. */
  clearSelection: () => void;
  /** From the server the panel already loaded: a delete dialog that doesn't
   *  know this cannot warn about a live JVM holding these files. */
  running: boolean;
  levelName?: string;
  /** Reloads the current folder and reports `done` (or a cancelled/failed
   *  variant of it) through the caller's own status line. Owned by
   *  FileBrowser (load()/reloadThenReport()) — see the comment on
   *  LoadResult (lib/files.ts) for what each outcome means. */
  reloadThenReport: (done: string) => Promise<LoadResult>;
  setMsg: (msg: string) => void;
}

// Delete (single row) and bulk delete — a pure move out of FileBrowser.tsx
// (S2b-2b Task 3): every comment below explains behavior a caller depends
// on, carried over from where it used to live, not new reasoning written for
// the move itself. Two properties in here are load-bearing because what this
// deletes is irreversible:
//
//  - The counter this shows must keep labelling exactly the list the delete
//    loop below actually deletes. The backend's statWalk (internal/files/
//    files.go) aborts the WHOLE walk at the first unreadable subdirectory,
//    so a 40 GB world can measure {files: 0, dirs: 1, bytes: 0, truncated:
//    true} — folderDeleteBody (lib/files.ts) is the one place that wording
//    is written, precisely so it can never again read as "this folder is
//    empty" the moment before destroying it. See that function's own doc
//    comment for the incident.
//  - A failed (or unfinished, or absent) measurement TIGHTENS the gate —
//    demands the folder's own name before Delete is enabled — never loosens
//    it. needsTypedConfirmation (lib/files.ts) is the single OR-chain both
//    del() and bulkDeleteGate resolve through, so a changed threshold or a
//    new trigger is one edit with one test, not two call sites that can
//    silently diverge.
//
// S2b-2b Task 5 closed the gap the comment above used to describe: del()'s
// own "Measuring…" window (and everything after it — the confirm dialog, the
// actual delete, the reload) is now tracked the same way bulkDelete's span
// always was, via `deleteBusy` below. FileBrowser.tsx ORs this together with
// `bulkBusy`, useFileUpload's `uploading`, and (added in round-2 review —
// the first pass left this hook out) useFileMutations' `mutationBusy` into
// one derived `busy` that gates New File/New Folder/the Upload button
// (already existed) and now also every row's ⋯ menu and BulkBar's "Delete
// selected" — the doors a second mutation could start through while this
// one has no modal on screen yet (or has none anymore, between the confirm
// resolving and the reload finishing). BulkBar's "Clear" deliberately reads
// `bulkBusy` alone, not the combined `busy` — see FileBrowser.tsx's own
// comment on `busy` for why.
export function useFileDeletion({
  id,
  path,
  entries,
  selected,
  clearSelection,
  running,
  levelName,
  reloadThenReport,
  setMsg,
}: UseFileDeletionArgs) {
  const confirm = useConfirm();
  // True for the whole span of a bulk delete (measuring -> confirm -> delete
  // loop -> reload), not just the measuring phase: "Delete selected" has no
  // modal over it until confirm() actually opens one, so a fast double-click
  // during Measuring… would otherwise fire two independent measure/dialog
  // cycles (and duplicate StatPath calls).
  const [bulkBusy, setBulkBusy] = useState(false);
  // True for the whole span of a SINGLE delete (measuring -> confirm ->
  // delete -> reload) — the exact same shape bulkBusy already covers for the
  // bulk path, tracked separately because a single del() and a bulkDelete()
  // are two different call sites that can each start on their own. Read by
  // FileBrowser only as part of the derived `busy` OR-chain, never on its
  // own — see that file's comment for why a derived value here can't drift.
  const [deleteBusy, setDeleteBusy] = useState(false);

  const join = (a: string, b: string) => (a ? `${a}/${b}` : b);

  async function del(name: string, isDir: boolean) {
    // Mirrors bulkDelete's own guard below: the UI already disables every
    // entry point while either span is in flight (FileBrowser's `busy`), but
    // the actual guarantee — a second mutation cannot start at all — has to
    // live here too, not only in what's rendered disabled.
    if (deleteBusy || bulkBusy) return;
    setDeleteBusy(true);
    try {
      await delInner(name, isDir);
    } finally {
      setDeleteBusy(false);
    }
  }

  async function delInner(name: string, isDir: boolean) {
    const fp = join(path, name);
    let body = "This cannot be undone.";
    let requireText: string | undefined;
    const consequences: string[] = [];

    if (isDir) {
      // statPathAction awaits a round-trip before anything appears on
      // screen: on a large or slow tree, the ⋯ menu closing with no visible
      // follow-up reads as broken, not busy. Cleared the instant we have an
      // answer — success or failure — right before the dialog opens.
      setMsg("Measuring…");
      let stat: PathStatLike | null = null;
      try {
        stat = (await statPathAction(id, fp)).stat ?? null;
      } catch {
        // The action returns { error } for an API failure, but the server-action
        // TRANSPORT itself can reject (offline, deploy mid-flight). Unhandled,
        // that throws out of this fire-and-forget click handler: "Measuring…"
        // stays on screen forever and no dialog ever opens. A rejection tells us
        // exactly as much as an error does — nothing about the folder — so it
        // takes the same branch.
        stat = null;
      }
      setMsg("");
      // All three readings of the measurement — finished, unfinished, absent —
      // are written in one place (lib/files.ts) so the copy can be tested on
      // its own, without rendering a component to read a sentence.
      body = folderDeleteBody(stat);
      // Type-to-confirm for the folders that ARE the server, for any tree big
      // enough that nobody can eyeball what is inside it, and for anything we
      // could not fully measure. Not measuring is a reason to be stricter, not
      // laxer. Shared with bulkDeleteGate's identical rule via
      // needsTypedConfirmation (lib/files.ts) — one OR-chain, not two that
      // can silently diverge.
      if (needsTypedConfirmation(stat, isDangerousFolder(name, levelName))) requireText = name;
      // ResetServerWorld refuses outright while the server runs. Recursive
      // folder deletion is not blocked here — editing configs on a live server
      // is normal and owners do it constantly — but the dialog says so, because
      // a running JVM holds these files open and keeps writing to them.
      if (running) {
        consequences.push("The server is running and may be writing into this folder right now. What survives a delete during that is up to the running server, so stop it first if this is a folder it uses.");
      }
    }

    const ok = await confirm({
      tone: "danger",
      // createElement, not JSX: this file is .ts (per the brief), not .tsx —
      // JSX syntax doesn't parse there. Same icon FileBrowser.tsx passed here
      // before the move.
      icon: createElement(IconTrash, { size: 16 }),
      title: `Delete ${name}?`,
      body,
      consequences: consequences.length ? consequences : undefined,
      requireText,
      // Deliberately NO `run` handler, and it must never gain one: Confirm.tsx
      // suppresses its own Escape while a `run` promise is in flight, and the
      // Expand overlay defers Escape to any open dialog (`.modal-back`) — so a
      // `run` that hangs would wedge BOTH layers at once, leaving no key that
      // closes anything. The delete is fired after this resolves instead.
      confirmLabel: "Delete",
    });
    if (!ok) return;
    const r = await deleteFileAction(id, fp);
    if (r.ok) await reloadThenReport("Deleted");
    else setMsg(r.error ?? "Error");
  }

  // Bulk delete: the single-delete gate above, applied to a whole selection.
  // Every selected FOLDER gets its own StatPath measurement (files carry
  // their size already, in the row — no RPC needed for those); the sum ->
  // gate decision itself lives in lib/files.ts (bulkDeleteGate), next to
  // folderDeleteBody, so it gets a direct unit test instead of only being
  // reachable through a rendered dialog's text.
  async function bulkDelete() {
    if (bulkBusy || deleteBusy) return; // "Delete selected" has no modal
    // over it until confirm() opens one below — a fast double-click before
    // then would otherwise start a second measure/dialog cycle on top of
    // this one. Also refused while a single del() is already running, for
    // the same reason del()'s own guard refuses this while a bulk delete is
    // running: the two must never run concurrently.
    // Resolved against `entries` (the full current-folder listing), not
    // `visibleEntries` (filtered by the search box): the selection survives
    // a filter change (it's only cleared on folder change / after a
    // delete), and BulkBar's "N selected" counts the whole Set regardless of
    // what the filter currently shows. Resolving against the filtered list
    // would silently skip a selected-but-now-hidden entry — the bar would
    // still say "3 selected" while only 2 actually got deleted.
    const selEntries = entries.filter(e => selected.has(e.name));
    if (selEntries.length === 0) {
      // A backstop, not the fix: load() prunes vanished names out of the
      // selection, so reaching this means the Set and the listing disagree for
      // some reason we did not anticipate. It must not be SILENT — the bare
      // `return` here left a bar claiming a selection, a button that printed
      // nothing and changed nothing, and no way to tell a failure from an
      // ignored click. Clearing the selection takes the bar down with it, so
      // the message and the screen agree.
      clearSelection();
      setMsg("Nothing to delete. The selected entries are no longer in this folder.");
      return;
    }
    const dirEntries = selEntries.filter(e => e.isDir);
    // Frozen at click time, not read live from `selected` later: the
    // checkboxes stay interactive while Measuring… runs, so without this
    // snapshot a selection change mid-measurement would make bulkDeleteGate
    // recompute a DIFFERENT set of selected entries than the one statResults
    // was actually measured for, desyncing the sum from what was walked.
    const selectedSnapshot = new Set(selEntries.map(e => e.name));

    setBulkBusy(true);
    try {
      setMsg("Measuring…");
      const statResults = await Promise.all(dirEntries.map(async e => {
        try {
          const r = await statPathAction(id, join(path, e.name));
          return { name: e.name, stat: r.stat ?? null };
        } catch {
          // Same reasoning as del() above: a rejected transport tells us
          // exactly as much as an { error } response — nothing — so it
          // takes the same branch rather than throwing out of this handler.
          return { name: e.name, stat: null };
        }
      }));
      setMsg("");

      const gate = bulkDeleteGate(entries, selectedSnapshot, levelName, statResults);

      const consequences: string[] = [];
      if (running && dirEntries.length > 0) {
        consequences.push("The server is running and may be writing into these folders right now. What survives a delete during that is up to the running server, so stop it first if the selection includes a folder it uses.");
      }

      const ok = await confirm({
        tone: "danger",
        icon: createElement(IconTrash, { size: 16 }),
        title: `Delete ${gate.count} item${gate.count === 1 ? "" : "s"}?`,
        body: gate.body,
        consequences: consequences.length ? consequences : undefined,
        requireText: gate.requireText,
        // Same rule as del(): no `run` handler, ever — see the comment there.
        confirmLabel: "Delete",
      });
      if (!ok) return;

      // Sequential, not Promise.all: a partial failure has to be
      // attributable to a specific path, and deleting several things on a
      // live server at once is exactly the kind of "many operations at
      // once" this codebase has already been burned by elsewhere.
      const failed: string[] = [];
      let succeeded = 0;
      for (const e of selEntries) {
        const fp = join(path, e.name);
        const r = await deleteFileAction(id, fp);
        if (r.ok) succeeded++; else failed.push(fp);
      }
      clearSelection();
      // reloadThenReport does the reload FIRST and the message after, and
      // knows the difference between a reload that failed (its error stays,
      // this result is dropped) and one the owner cancelled to keep unsaved
      // edits (this result is reported, plus the fact that the list is
      // stale). Deletes that already happened must never go unreported.
      await reloadThenReport(failed.length === 0
        ? `Deleted ${succeeded} item${succeeded === 1 ? "" : "s"}`
        : `Deleted ${succeeded} of ${selEntries.length}. Failed: ${failed.join(", ")}`);
    } finally {
      setBulkBusy(false);
    }
  }

  return { del, bulkDelete, bulkBusy, deleteBusy };
}
