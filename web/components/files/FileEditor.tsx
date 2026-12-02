"use client";
import { forwardRef, useEffect, useImperativeHandle, useRef, useState } from "react";
import { readFileAction, writeFileAction } from "@/app/actions";
import { useConfirm } from "@/components/ui";

// Pure move out of FileBrowser.tsx (S2b-2a Task 4): the open file, its saved
// content, the dirty flag, saving, the save message, and the unsaved-edits
// beforeunload warning. Every comment below explains behavior a caller
// depends on, carried over from where it used to live, not new reasoning
// written for the move itself.
//
// `dirty` is the one thing that has to stay visible OUTSIDE this component —
// load() (folder navigation / a listing refresh) asks it before discarding an
// open file, and rename() asks it before renaming the file that's currently
// open. For a call arriving from a DIFFERENT browser event than whatever last
// edited the textarea (a later click), this component has already re-rendered
// and committed at least once since that edit by the time the caller asks —
// `isDirty()` below reads a closure rebuilt every render (no dependency
// array on the useImperativeHandle below), so it can never observe a value
// older than the component's last commit, for that case.
//
// A NEWER caller shape (whole-branch re-review, Important A) breaks that
// assumption: rename()/copy() (lib/useFileMutations.ts) call `close()` and
// then, with NO browser event and NO render in between — the very next
// line, in the SAME promise continuation — `await reloadThenReport(...)`
// which enters `load()` synchronously and reads `isDirty()` before this
// component has had any chance to re-render. React's state setters
// (`setOpen(null)` inside close(), below) only SCHEDULE a re-render; they do
// not run it inline. Verified against this worktree's React 19.2.7:
// immediately after calling close(), `isDirty()` still answered `true` —
// stale by exactly one render. `dirtyRef` below exists ONLY for this
// same-tick case: closed IMPERATIVELY sets it false the instant close() body
// runs, not on the next render, so a caller with no gap between "mutate"
// and "ask" gets the post-mutation truth. It is kept in sync with `dirty` on
// every render too (the line right before useImperativeHandle), so the
// ORIGINAL "later browser event" case above still reads the same live value
// it always did — this is strictly additive, not a second source of truth
// that can disagree with `dirty` once a render has actually happened.
//
// That is deliberately an imperative pull (the parent asks at the moment it
// needs to know) rather than a reactive push (a `useEffect` mirroring
// `dirty` into a piece of parent state) — the latter would work too by the
// same reasoning, but it would also re-render the parent on every keystroke
// for a value the parent never puts in its own JSX.
export interface FileEditorHandle {
  /** Always reflects the CURRENT render's dirty state — see the file comment above. */
  isDirty(): boolean;
  /**
   * The full "open a file" flow: confirms discarding unsaved edits (if any),
   * fetches the content, and takes the editor over. `fp` is the full
   * server-relative path — the caller (FileBrowser) already has `path` and
   * does the `join()`, so this component doesn't need to know about folders
   * at all.
   */
  openFile(fp: string): Promise<void>;
  /**
   * Takes the editor over directly, with content the caller already has —
   * no confirm, no fetch. Used by "New File": the owner already went through
   * (and possibly declined) the discard prompt as part of the listing
   * refresh that precedes this call, so asking again here would be a second,
   * redundant prompt for the same edits.
   */
  forceOpen(fp: string, content: string, truncated: boolean): void;
  /** Resets to closed — no open file, no saved content, no save message. */
  close(): void;
}

interface FileEditorProps {
  id: string;
  /** Expanded mode sets NO inline height on the textarea — the overlay's flex column owns it. */
  expanded: boolean;
  /** Fired whenever the open file changes (opened, force-opened, or closed) — FileBrowser mirrors this into its own state so FileList can shrink the list while an editor is open. */
  onOpenChange: (name: string | null) => void;
  /** A fetch error from openFile() — reported through the caller's own status line, since that state (`msg`) did not move here. */
  onError: (msg: string) => void;
}

export const FileEditor = forwardRef<FileEditorHandle, FileEditorProps>(function FileEditor(
  { id, expanded, onOpenChange, onError },
  ref,
) {
  // `forId` records which server this content was actually fetched from —
  // whole-branch review (Critical, C1), defense in depth. FileBrowser.tsx's
  // own id-triggered effect is the PRIMARY fix (closing this editor on any
  // server switch, not just an "ok" reload), but this component is the ONLY
  // place that knows which server its open content came from — a future
  // caller bug, or a refactor of FileBrowser's own guard, would otherwise
  // have no backstop at all. save() below refuses once `id` (the CURRENT
  // prop, read fresh every render — no staleness the way an awaited value
  // could have) no longer matches the id recorded here.
  const [open, setOpen] = useState<{ name: string; content: string; truncated: boolean; forId: string } | null>(null);
  const [savedContent, setSavedContent] = useState("");
  const [saving, setSaving] = useState(false);
  const [saveMsg, setSaveMsg] = useState("");
  const confirm = useConfirm();
  // Mirrors `id` for openFile (below) to read AFTER an in-flight
  // readFileAction resolves — whole-branch review round 6 (H3/H5,
  // Important): same pattern as useFileListing.ts's own `idRef`, and for the
  // identical reason: a plain closure over the `id` prop only ever sees the
  // value from the render that STARTED the call, which is exactly the stale
  // value a just-resolved fetch must detect. Assigned directly during render
  // (not in an effect), same as that hook's mirrors.
  const idRef = useRef(id);
  idRef.current = id;

  const dirty = !!open && !open.truncated && open.content !== savedContent;
  // Mirrors `dirty`, PLUS gets forced false imperatively inside close() —
  // see the file-level comment above (Important A) for why the mirror alone
  // isn't enough. Written unconditionally on every render (not inside an
  // effect, which would itself be one render too late) so it is always
  // caught up to the value that just rendered, same guarantee `dirty` itself
  // has for a caller with a render in between.
  const dirtyRef = useRef(false);
  dirtyRef.current = dirty;

  // Warn before navigating away with unsaved changes
  useEffect(() => {
    if (!dirty) return;
    const handler = (e: BeforeUnloadEvent) => { e.preventDefault(); };
    window.addEventListener("beforeunload", handler);
    return () => window.removeEventListener("beforeunload", handler);
  }, [dirty]);

  // No dependency array: see the file-level comment on FileEditorHandle for
  // why that's load-bearing, not an oversight.
  useImperativeHandle(ref, () => ({
    isDirty: () => dirtyRef.current,
    async openFile(fp: string) {
      const forId = id; // the id THIS call was issued for, not whatever id is current when it resolves
      if (dirty) {
        const ok = await confirm({
          title: "Discard unsaved changes?",
          body: "You have unsaved edits. Opening another file will lose them.",
          confirmLabel: "Discard",
        });
        if (!ok) return;
      }
      const r = await readFileAction(id, fp);
      // Whole-branch review round 6 (H3/H5, Important): FileBrowser's switch
      // effect closes this editor the instant a switch is detected, but this
      // call can already be in flight when that happens — readFileAction
      // resolving AFTER the switch used to reopen the editor under the NEW
      // id anyway, holding content fetched for the OLD one. save() already
      // refused it via the `forId` check below (layer 2, C1), but the
      // WRITE-BACK itself (`onOpenChange(fp)`) still fed FileBrowser's
      // `openName` a path that only ever existed on the OLD server — and
      // `openName` feeds useFileMutations' rename()/copy() identity checks
      // (`openName === fp`), so a rename on the NEW server could match that
      // stale path, run its OWN "Discard unsaved changes?" for edits that
      // belong to a DIFFERENT server entirely, and — on confirm — call
      // close(), destroying the OLD server's unsaved edits as a side effect
      // of a gesture that had nothing to do with them. Dropped here,
      // uniformly for both a successful and a failed read: reporting either
      // one against the wrong server would be equally wrong.
      if (forId !== idRef.current) return;
      if (r.error) { onError(r.error); return; }
      const content = r.content ?? "";
      setOpen({ name: fp, content, truncated: !!r.truncated, forId });
      setSavedContent(content);
      setSaveMsg("");
      onOpenChange(fp);
    },
    forceOpen(fp: string, content: string, truncated: boolean) {
      setOpen({ name: fp, content, truncated, forId: id });
      setSavedContent(content);
      setSaveMsg("");
      onOpenChange(fp);
    },
    close() {
      // Imperative, ahead of the setOpen(null) below: `open` becomes null
      // (and `dirty` false) only once React re-renders, which has not
      // happened by the time this function returns. A caller with no gap
      // before its own next line (rename()/copy() closing the editor, then
      // synchronously entering reloadThenReport -> load() -> isDirty(), all
      // in the same promise continuation) needs the post-close truth NOW,
      // not after a render this call cannot force. See the file-level
      // comment (Important A) for the measured proof.
      dirtyRef.current = false;
      setOpen(null);
      setSavedContent("");
      setSaveMsg("");
      onOpenChange(null);
    },
  }));

  async function save() {
    if (!open || saving) return;
    // The backstop itself (see the `forId` doc comment above): this content
    // was fetched for a DIFFERENT server than the one `id` now names. Saving
    // anyway would write it there via writeFileAction(id, …) — the exact
    // cross-server write C1 exists to prevent. FileBrowser's own switch
    // handling should have closed this editor already; reaching this branch
    // means it didn't (a caller bug, or a future edit to that guard), so this
    // refuses rather than trusting that guarantee held.
    if (open.forId !== id) {
      setSaveMsg("This file was opened on a different server. Reopen it here before saving.");
      return;
    }
    setSaving(true);
    try {
      const r = await writeFileAction(id, open.name, open.content);
      if (r.ok) {
        setSavedContent(open.content);
        setSaveMsg("Saved");
      } else {
        setSaveMsg(r.error ?? "Error");
      }
    } finally {
      setSaving(false);
    }
  }

  if (!open) return null;

  return (
    <div className="fm-editor" style={{ marginTop: 10 }}>
      <div>{open.name}{open.truncated && " (too large to edit)"}</div>
      {!open.truncated && (
        <>
          <textarea value={open.content} onChange={e => setOpen({ ...open, content: e.target.value })}
            aria-label={`Edit ${open.name}`}
            className="field" style={{ width: "100%", ...(expanded ? {} : { height: 320 }) }} />
          <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
            <button className="btn btn-primary" onClick={save} disabled={saving}>{saving ? "Saving…" : "Save"}</button>
            {saveMsg && <span style={{ color: "var(--text-mute)" }}>{saveMsg}</span>}
          </div>
        </>
      )}
    </div>
  );
});
