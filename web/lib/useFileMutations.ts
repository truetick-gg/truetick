"use client";
import { useRef, useState, type RefObject } from "react";
import { createFileAction, mkdirAction, renameFileAction, copyFileAction, extractArchiveAction } from "@/app/actions";
import { entryNameError, nameTakenError, humanSize, type LoadResult } from "@/lib/files";
import { useConfirm, usePrompt } from "@/components/ui";
import type { FileEditorHandle } from "@/components/files/FileEditor";

interface UseFileMutationsArgs {
  id: string;
  /** Current folder — every mutated path is this joined with a typed name. */
  path: string;
  /** The open file's full path, or null. rename() only asks to discard
   *  unsaved edits when THIS is the file being renamed. */
  openName: string | null;
  editorRef: RefObject<FileEditorHandle | null>;
  /** Reloads the current folder and reports `done` (or a cancelled/failed
   *  variant of it) through the caller's own status line. Owned by
   *  FileBrowser (load()/reloadThenReport()) — see the comment on
   *  LoadResult (lib/files.ts) for what each outcome means. */
  reloadThenReport: (done: string) => Promise<LoadResult>;
  /** Refreshes the current folder's listing with none of reloadThenReport's
   *  (load()'s) side effects — no dirty-editor discard prompt, no editor
   *  close, no msg touched. Every FAILURE branch below calls this before
   *  setMsg (whole-branch review I4): a 409 (files.ErrDestinationExists) is
   *  the server proving takenNames/dirNames stale, and that's the moment to
   *  refresh so a retry off the same name doesn't hit the identical wall.
   *  Deliberately NOT reloadThenReport — see FileBrowser.tsx's silentReload
   *  doc comment for the double-dialog regression that reuse caused. */
  silentReload: () => Promise<void>;
  setMsg: (msg: string) => void;
  /** Names already present in the CURRENT folder's full listing (not the
   *  filtered/visible one — see newFile/newFolder below for why). Used to
   *  REFUSE a collision on create; rename()/copy() also consume it, but to
   *  ASK (a plain file replacing a plain file) or to REFUSE (a directory on
   *  either side — see dirNames) rather than to block every collision. */
  takenNames: ReadonlySet<string>;
  /** Which of those same taken names is a DIRECTORY. rename()/copy() need
   *  this alongside takenNames: the backend can resolve a file replacing a
   *  file (root.Create truncates it in place — Rename via the OS's own
   *  rename(), Copy via copyRoot's O_TRUNC open) — and, for Rename only, a
   *  directory replacing an EXISTING EMPTY directory (POSIX-legal; see
   *  internal/files/files.go's Rename doc, whole-branch review Important 4)
   *  — but nothing else with a directory on either side. Copy refuses that
   *  whole shape UP FRONT, before attempting anything; Rename refuses only a
   *  TYPE mismatch up front and leaves a same-type (dir-onto-dir) collision
   *  to the OS rename() call itself, mapping its ENOTEMPTY/EEXIST/ENOTDIR/
   *  EISDIR back to the same sentinel (ErrDestinationExists,
   *  isRenameDestinationCollisionErr) rather than attempting-then-surfacing
   *  it unmapped. This client-side guard doesn't make that distinction —
   *  it's deliberately the STRICTER of the two (see dirCollisionError's own
   *  comment below for why) — so every directory-involving collision is
   *  refused live here, the same way newFile/newFolder refuse — never
   *  offered as an "Overwrite?" that, for the empty-dir case, the backend
   *  would actually have honored, and for the non-empty case never would. */
  dirNames: ReadonlySet<string>;
}

// Create file/folder, rename, copy — a pure move out of FileBrowser.tsx
// (S2b-2a Task 5): every comment below explains behavior a caller depends on,
// carried over from where it used to live, not new reasoning written for the
// move itself.
//
// All four already run through usePrompt (Task 2, replacing window.prompt),
// each with a `validate` built on `entryNameError` — the guard that stops a
// path-shaped or multi-line name from reaching mkdir/rename/copy AS a path
// instead of a name (firsmp, 2026-07-27: a pasted Skript body became a
// directory tree). That wiring is unchanged by the move; confirm/prompt are
// obtained directly from their own context here (same pattern as
// FileEditor.tsx's `useConfirm()`), not threaded through as props.
// web/test/file-browser-name-guard.test.tsx exercises the guard through
// FileBrowser and is untouched by this move. newFile/newFolder additionally
// layer nameTakenError on top (S2b-2b Task 1, see createNameError below) —
// rename/copy layer dirCollisionError instead (S2b-2b Task 2), a narrower
// refusal that only fires when a directory is on either side of the
// collision; a file replacing a file is left for confirmOverwrite to ask
// about at submit time, not refused live.
export function useFileMutations({
  id,
  path,
  openName,
  editorRef,
  reloadThenReport,
  silentReload,
  setMsg,
  takenNames,
  dirNames,
}: UseFileMutationsArgs) {
  const confirm = useConfirm();
  const prompt = usePrompt();
  // Mirrors `id` for the four failure branches below (newFile/newFolder/
  // rename/copy) to read AFTER their own action's round trip resolves —
  // whole-branch review round 6 (Minor): each of those calls silentReload()
  // (already id-guarded — it will not write a stale server's entries) and
  // then setMsg(r.error) directly, OUTSIDE reloadThenReport's own protection
  // — a switch during that round trip left the OLD server's error message
  // rendering under the NEW server's now-current toolbar.
  const idRef = useRef(id);
  idRef.current = id;

  // S2b-2b Task 5 review round 2: closes the gap the task's own disclosure
  // named — rename()/copy()/newFile()/newFolder() contributed nothing to
  // FileBrowser's `busy`, so their own action+reload window (after every
  // prompt/confirm has already resolved, with no modal left on screen) was
  // exactly the kind of unguarded gap this task exists to close. Owner
  // confirms a rename, the Prompt closes, renameFileAction + reloadThenReport
  // are still in flight — and until this, a different row's ⋯ menu could
  // start a second mutation right there.
  //
  // Set ONLY from the moment the owner has committed (every prompt/confirm
  // this function still has to show has already resolved) — never while a
  // dialog is still open. Setting it earlier would disable the very controls
  // the dialog sits on top of, and if the dialog were then dismissed in some
  // unusual way, the flag would have no matching false left to run (the
  // `finally` below only wraps the committed tail, deliberately).
  const [mutationBusy, setMutationBusy] = useState(false);

  // The one place setMutationBusy(true)/(false) happens, for exactly the
  // reason del()/bulkDelete() (lib/useFileDeletion.ts) each use their own
  // try/finally: every exit — success, a failed action, a reload the owner
  // cancelled to keep unsaved edits — must clear it, or a failure leaves New
  // File/New Folder/every row's ⋯ menu disabled forever, which is as broken
  // as never disabling them at all.
  async function withBusy<T>(fn: () => Promise<T>): Promise<T> {
    setMutationBusy(true);
    try {
      return await fn();
    } finally {
      setMutationBusy(false);
    }
  }

  const join = (a: string, b: string) => (a ? `${a}/${b}` : b);

  // Composed, not substituted: entryNameError ("is this even a name?") stays
  // the regression net it always was (firsmp, 2026-07-27 — a path-shaped
  // paste becoming a directory tree), and nameTakenError ("is it free HERE?")
  // runs only once that first question is already answered — so a
  // path-shaped name still gets its own specific message instead of being
  // reported as a collision it may not even be. Only newFile/newFolder use
  // this, and it is a REFUSAL for every kind of collision alike, same-type
  // or not — matching what the SERVER now refuses too: create refused via
  // its O_CREATE|O_EXCL open from the start (S2b-2c), and mkdir refuses the
  // identical shape as of whole-branch review I1 via the mkdir(2) syscall's
  // own EEXIST on its final component (internal/files.FileStore.Mkdir) —
  // not a pre-flight Stat (re-review Minor 1: that would be TOCTOU-prone;
  // the creating syscall itself is the authority, so there is no gap for a
  // second writer to land in) — both return files.ErrDestinationExists
  // regardless of whether a file or a folder is already there. This live
  // check still matters even though the server
  // backstops both now: it runs BEFORE the create/mkdir dialog can even be
  // confirmed, off the same listing snapshot the panel already has, so the
  // owner sees the refusal without a round trip. rename()/copy() deliberately
  // do not take this path — they ask instead (Task 2), because replacing a
  // file with a copy or a rename can be exactly what the owner wants —
  // EXCEPT when a directory is on either side of the collision, which
  // dirCollisionError below refuses instead, live, the same shape as this
  // one (though, unlike this REFUSAL, dirCollisionError is stricter than the
  // backend now needs for Rename's own empty-dir case — see its own comment).
  const createNameError = (v: string) => entryNameError(v) ?? nameTakenError(v, takenNames);

  // rename()/copy()'s OWN collision guard, layered onto entryNameError the
  // same way createNameError layers nameTakenError onto it — but this one
  // only refuses the shapes the backend cannot resolve. A plain file
  // replacing a plain file is left alone here (returns null): that is
  // confirmOverwrite's job, asked at submit time, not refused live. Anything
  // else — sourceIsDir, or the existing entry at the destination name being a
  // directory — is refused before the dialog can even be confirmed. An
  // "Overwrite?" confirm promising a replacement neither operation will
  // actually perform (or, before the Copy fix landed, silently deleted the
  // pre-existing destination first — the review finding this guards) is
  // worse than never offering it.
  //
  // This client-side guard is DELIBERATELY more conservative than
  // internal/files.Rename now is (whole-branch review, Important 4):
  // internal/files.Copy still refuses every directory-involving collision up
  // front, unchanged, but Rename was narrowed to pre-refuse only a TYPE
  // mismatch (file vs. dir) — a directory renamed onto an EXISTING EMPTY
  // directory is POSIX-legal and the API allows it again, the same as
  // before Rename ever grew a pre-flight guard; a same-type collision the OS
  // itself refuses still comes back refused, mapped from rename(2)'s own
  // errno rather than from a Stat — the set of those errnos lives in
  // internal/files/rename_unix.go and is deliberately not restated here or
  // in the dirNames doc above. This function has no cheap way to tell "empty" from
  // "non-empty" — the listing snapshot it reads (takenNames/dirNames) has
  // names, not contents — so it keeps refusing the whole shape rather than
  // guessing: a false refusal here costs the owner one retry under a
  // different name, which is cheaper than offering a rename the API might
  // then 409 on for reasons this dialog never explained. This is a
  // client-side ADVANCE COPY of the STRICTER of the two backend rules (the
  // one Copy and Rename shared before this review), from a listing snapshot
  // that can itself go stale — see actions.ts's
  // renameFileAction/copyFileAction for the honest answer when it does.
  //
  // `name` is the SOURCE's own name, and must be exempted (review, round 2):
  // both prompts below pass `initial: name`, and Prompt.tsx validates that
  // initial value on first render, before the owner has typed anything. The
  // source's own name is always present in takenNames (it's the row being
  // renamed/copied), and for a folder sourceIsDir is true — so without this
  // exemption, opening the Rename/Copy dialog on ANY folder showed the
  // refusal immediately, for a value that was not a collision at all: rename
  // rejects the trimmed-equal-to-name case as a no-op before ever calling
  // this, so a value equal to the source's own name never reaches the
  // backend regardless of what this returns.
  const dirCollisionError = (dest: string, name: string, sourceIsDir: boolean): string | null => {
    const trimmed = dest.trim();
    if (!trimmed || trimmed === name || !takenNames.has(trimmed)) return null;
    if (sourceIsDir || dirNames.has(trimmed)) {
      return `Can't replace "${trimmed}" here: a folder is on one side of this name. Remove it first, or choose a different name.`;
    }
    return null;
  };

  // The browser had no way to CREATE a file — only upload one or edit an
  // existing one. That gap is what pushed an owner to paste a Skript body into
  // the "New folder" prompt (firsmp, 2026-07-27), turning their script into a
  // directory name. Creating an empty file and opening it in the editor is the
  // flow they were reaching for.
  //
  // Calls createFileAction (CreateFile's exclusive-create RPC), not
  // writeFileAction — S2b-2c Task 3. WriteFile overwrites in place with no
  // collision error of its own; createNameError's live nameTakenError refusal
  // above stops the common case before this ever runs, but it reads a
  // listing snapshot (takenNames) that can be stale, filtered, raced, or
  // simply never consulted by a caller that skips the panel entirely — this
  // is the server-side backstop for whatever gets past it. writeFileAction
  // remains Save's own call (FileEditor.tsx), unchanged: overwrite is its job.
  async function newFile() {
    const name = await prompt({
      title: "New file",
      label: "File name",
      confirmLabel: "Create",
      validate: createNameError,
    });
    if (name === null) return;
    // The prompt has resolved — nothing left to show the owner but the
    // result of an action already committed to. From here on, busy.
    await withBusy(async () => {
      const fp = join(path, name.trim());
      const r = await createFileAction(id, fp, "");
      // Whole-branch review I4: on a 409 the server has just proven
      // takenNames is stale (the live nameTakenError guard read a snapshot
      // that missed this name) — silentReload before reporting so a retry
      // under the same name sees it and doesn't hit the identical wall.
      if (!r.ok) { await silentReload(); if (id === idRef.current) setMsg(r.error ?? "Error"); return; }
      // Refresh the listing BEFORE opening the editor: load() clears the open file
      // and the status message, so doing it after would close the editor we just
      // opened.
      const result = await reloadThenReport(`Created ${name.trim()}`);
      // …and take over the editor ONLY if that reload actually proceeded. This is
      // the one mutation with work left to do after the reload, and it is the
      // destructive kind: "cancelled" means the owner was shown "Discard unsaved
      // changes?" and clicked Cancel — KEEP them — so opening the new file here
      // threw away the edits with the very action taken to protect them. (On
      // "failed" the file exists but the listing behind the editor is stale and
      // load()'s error says so; taking the screen over with an empty new file
      // would bury it.) The file itself was created either way, which
      // reloadThenReport has already reported.
      if (result !== "ok") return;
      editorRef.current?.forceOpen(fp, "", false);
    });
  }

  async function newFolder() {
    // This prompt takes a NAME, but it is joined onto the current folder as a
    // path — so a separator or a pasted multi-line body would silently create a
    // directory tree instead (firsmp, 2026-07-27). validate: entryNameError
    // stops that before the dialog can be confirmed at all.
    const name = await prompt({
      title: "New folder",
      label: "Folder name",
      confirmLabel: "Create",
      validate: createNameError,
    });
    if (name === null) return;
    await withBusy(async () => {
      const r = await mkdirAction(id, join(path, name.trim()));
      if (r.ok) await reloadThenReport(`Created ${name.trim()}`);
      // Same I4 reasoning as newFile() above: Mkdir now refuses a taken
      // final path server-side too (whole-branch review I1), so a 409 here
      // is the same "the snapshot was stale" evidence.
      else { await silentReload(); if (id === idRef.current) setMsg(r.error ?? "Error"); }
    });
  }

  // Asks — never refuses — before a rename/copy destination would REPLACE an
  // existing FILE with another file: unlike newFile/newFolder
  // (createFileAction/mkdirAction both refuse a taken name server-side, no
  // override — CreateFile from S2b-2c, Mkdir as of whole-branch review I1),
  // replacing a file with a rename or a copy of another is a legitimate
  // thing to want.
  // What is not legitimate is doing it SILENTLY: root.Rename replaces and
  // copyTree's writer opens with truncate, and the success line ("Renamed
  // to"/"Copied to") read exactly like every other rename/copy, saying
  // nothing about the file it just destroyed. Same pattern uploadFiles
  // already uses for its own "Overwrite X?" confirm (FileBrowser.tsx,
  // `tone: "danger"` included) — reused here rather than invented fresh.
  //
  // By the time this runs, dirCollisionError has already refused every
  // collision it does not cover (a directory on either side) — the caller
  // (rename()/copy()) only ever gets here with takenNames.has(dest) true when
  // the collision is file-onto-file, the one shape the backend can actually
  // resolve. Returns whether the owner went ahead, so the caller can also
  // change what it reports on success ("Replaced X", not "Renamed to
  // X"/"Copied to X" — that would claim a plain rename/copy over a name
  // that, a moment before, belonged to something else entirely).
  // `destFp` (the destination's full path) is optional and used for exactly
  // one thing: naming a SECOND consequence when the destination is also the
  // open file with unsaved edits (whole-branch review, Important 2 —
  // "consider naming it"). Without this, the owner confirms "it will be
  // replaced" not knowing that replacing it also throws away edits they
  // have not saved yet — a fact this function already knows (rename()/
  // copy() close the editor right after this resolves true, see above) but
  // never said out loud before now.
  async function confirmOverwrite(dest: string, destFp?: string): Promise<boolean> {
    if (!takenNames.has(dest)) return true;
    const replacesOpenDirtyFile = destFp !== undefined && openName === destFp && !!editorRef.current?.isDirty();
    return confirm({
      tone: "danger",
      title: `Overwrite ${dest}?`,
      body: replacesOpenDirtyFile
        ? `A file named "${dest}" already exists here. It will be replaced, and it's currently open with unsaved edits, which will be discarded.`
        : `A file named "${dest}" already exists here. It will be replaced.`,
      confirmLabel: "Overwrite",
    });
  }

  // sourceIsDir is REQUIRED, not defaulted: a caller that forgets to pass it
  // must fail to compile, not silently fall back to `false` and disable the
  // guard for a folder (review, round 2 — the false default was flagged as
  // the unsafe one to fall back to).
  async function rename(name: string, sourceIsDir: boolean) {
    const fp = join(path, name);
    // This asks about the SOURCE (the file being renamed) and must run
    // first, before the destination-collision questions below — the two are
    // about different files and neither substitutes for the other.
    if (openName === fp && editorRef.current?.isDirty()) {
      const ok = await confirm({
        title: "Discard unsaved changes?",
        body: "You have unsaved edits. Renaming this file will lose them.",
        confirmLabel: "Discard",
      });
      if (!ok) return;
    }
    const newName = await prompt({
      title: `Rename ${name}`,
      label: "Rename to",
      confirmLabel: "Rename",
      initial: name,
      validate: (v) => entryNameError(v) ?? dirCollisionError(v, name, sourceIsDir),
    });
    if (newName === null || newName.trim() === name) return;
    const dest = newName.trim();
    const destFp = join(path, dest);
    const overwriting = takenNames.has(dest);
    // confirmOverwrite is itself a dialog (Overwrite X?) — must resolve
    // before busy starts, same reasoning as the discard-confirm above and
    // the prompt before it.
    if (!(await confirmOverwrite(dest, destFp))) return;
    await withBusy(async () => {
      const r = await renameFileAction(id, fp, destFp);
      if (r.ok) {
        // Close the editor if it is open on EITHER side of this rename
        // (whole-branch review, Important 2): the SOURCE no longer exists
        // at its old path (openName === fp, the check this line always
        // had), and if the DESTINATION was open too, its pre-rename
        // content is about to be replaced on disk (openName === destFp —
        // the check that was missing). Closing here, before
        // reloadThenReport runs, matters beyond just clearing stale
        // content: a closed editor is never dirty, so load()'s own
        // "Discard unsaved changes?" has nothing left to ask about — no
        // second dialog contradicting the "Overwrite X?" this function
        // already asked (and the owner already answered) a moment ago.
        if (openName === fp || openName === destFp) editorRef.current?.close();
        await reloadThenReport(overwriting ? `Replaced ${dest}` : `Renamed to ${dest}`);
      } else {
        // I4: silentReload, not reloadThenReport — a failed rename has not
        // touched the SOURCE (still open, possibly dirty, exactly as
        // file-collision.test.tsx's "a FAILED rename must not close the
        // editor or discard its edits" pins), so this must not risk load()'s
        // own dirty-discard prompt. See silentReload's doc comment
        // (FileBrowser.tsx) for why reloadThenReport regressed that test.
        await silentReload();
        if (id === idRef.current) setMsg(r.error ?? "Error");
      }
    });
  }

  async function copy(name: string, sourceIsDir: boolean) {
    const destName = await prompt({
      title: `Copy ${name}`,
      label: "Copy to",
      confirmLabel: "Copy",
      initial: name,
      validate: (v) => entryNameError(v) ?? dirCollisionError(v, name, sourceIsDir),
    });
    if (destName === null || destName.trim() === name) return;
    const dest = destName.trim();
    const destFp = join(path, dest);
    const overwriting = takenNames.has(dest);
    if (!(await confirmOverwrite(dest, destFp))) return;
    await withBusy(async () => {
      const r = await copyFileAction(id, join(path, name), destFp);
      if (r.ok) {
        // Copy never touches the source, but a copy that REPLACES the
        // currently open DESTINATION needs the same close rename() gets
        // above (whole-branch review, Important 2) — this is the exact
        // "restore server.properties.bak onto server.properties while
        // server.properties is open and dirty" scenario the review
        // walked through: without this, load()'s own "Discard unsaved
        // changes?" (inside reloadThenReport, below) contradicts the
        // "Overwrite X?" the owner just confirmed, and clicking Cancel
        // there to protect the edits leaves the editor showing PRE-copy
        // content — one Save from there silently undoes the restore.
        if (openName === destFp) editorRef.current?.close();
        await reloadThenReport(overwriting ? `Replaced ${dest}` : `Copied to ${dest}`);
      } else {
        // Same I4 reasoning as rename()'s failure branch above.
        await silentReload();
        if (id === idRef.current) setMsg(r.error ?? "Error");
      }
    });
  }

  // Extract here (2026-09-07-extract-archive, Task 6): lays an already-
  // uploaded archive open into the folder it sits in, merging with what's
  // there and overwriting same-named files — the migration path Import can't
  // offer without replacing the whole /data tree (Import's ImportArchive
  // stages then RemoveAll(dst); this writes in place, on top of what's
  // already there). `name` is the row's own name; the archive's full path and
  // its destination folder are both derived from it and the current `path` —
  // there is no name dialog here, unlike rename/copy, so neither
  // dirCollisionError nor nameTakenError applies: the destination is fixed
  // (the archive's own folder), and the server already accepts a merge into
  // it by design (ExtractInto, internal/backup).
  //
  // One confirm, worded to make no claim about what's actually INSIDE the
  // archive — the panel has never looked — only the one consequence it can
  // state for certain up front, matching the design doc's own wording
  // verbatim (docs/superpowers/specs/2026-09-07-extract-archive-design.md).
  async function extractHere(name: string) {
    const ok = await confirm({
      tone: "danger",
      title: `Extract ${name}?`,
      body: "Files with the same names in this folder will be replaced.",
      confirmLabel: "Extract",
    });
    if (!ok) return;
    await withBusy(async () => {
      const r = await extractArchiveAction(id, join(path, name), path);
      if (r.ok) {
        // The report is built from the RPC's own counts, never a bare
        // "Done" — `dirs` deliberately left out here, matching the design
        // doc's own report line: it counts only NEWLY CREATED folders
        // (ExtractArchive's contract, internal/api/files.go), which is a
        // meaningful number to an auditor of the RPC but not a fact worth a
        // customer-facing sentence on its own.
        await reloadThenReport(`Extracted ${r.files} file${r.files === 1 ? "" : "s"} (${humanSize(r.bytes)})`);
      } else {
        // Surfaced as-is (honesty-invariant / panel-security): every failure
        // branch on the server already carries customer-facing text of its
        // own, INCLUDING the partial-write sentence a mid-way failure
        // appends ("N file(s) … were already written … and were NOT rolled
        // back" — ExtractArchive writes in place with no rollback). This
        // must reach the owner unedited, not collapse into a generic
        // failure message that would hide a real, already-on-disk change.
        await silentReload();
        if (id === idRef.current) setMsg(r.error);
      }
    });
  }

  return { newFile, newFolder, rename, copy, extractHere, mutationBusy };
}
