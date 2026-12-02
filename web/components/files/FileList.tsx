"use client";
import { useEffect, useRef } from "react";
import type { FileEntry } from "@/lib/api";
import { humanSize, formatMtime, mtimeTitle, type SortKey, type SortDir } from "@/lib/files";
import { FileRowMenu, type MenuItem } from "@/components/files/FileRowMenu";
import { SearchBox, cx } from "@/components/ui";

export type FileListProps = {
  /** Already filtered (by `query`) AND sorted (by `sortKey`/`sortDir`) — FileBrowser owns that state, this component only renders the result and forwards the gestures that change it. */
  entries: FileEntry[];
  /** Count of entries in the current folder BEFORE the filter is applied — the "of M" half of the "N of M" counter. */
  totalCount: number;
  loading: boolean;
  /** Whole-branch review round 6 (H7, Important): true when the CURRENT
   *  (empty) `entries` does not reflect a listing that was actually read —
   *  a failed first load, or a server switch whose own reload failed (see
   *  useFileListing.ts's `unread`, this prop's source) — as opposed to a
   *  folder that was genuinely read and found to have nothing in it. Only
   *  changes anything when `entries` AND `totalCount` are both zero (see
   *  `emptyBecauseUnread` below); a filtered-to-nothing or a genuinely empty
   *  folder is unaffected either way. Defaults to `false` so every existing
   *  caller (there is one today — FileBrowser.tsx — but this component's own
   *  tests render it standalone too) keeps behaving exactly as before
   *  without having to pass a value that was never wrong for them. */
  unread?: boolean;
  /** Expanded mode sets NO inline height — the overlay's flex column owns it. */
  expanded: boolean;
  /** A file open in the editor shrinks the list so both fit on screen. */
  editorOpen: boolean;
  dragActive: boolean;
  onDragActive: (active: boolean) => void;
  /** The whole DataTransfer, not just `.files`: a dropped FOLDER is only
   *  reachable through `.items[].webkitGetAsEntry()`, and in `.files` it
   *  appears as a pseudo-File of size 0 that no request can carry. The caller
   *  owns the walk (lib/dropEntries) and the fallback to `.files`. */
  onDropFiles: (data: DataTransfer) => void;
  /** Fired instead of onDropFiles when a drop lands while `busy` — a blocked
   *  drop used to be silent (whole-branch re-review, cheap item): the owner
   *  drags a file, nothing visibly happens, and nothing says why. FileList
   *  only reports the GESTURE (same as every other callback here); it is
   *  FileBrowser's job to decide what to say, so this stays optional and
   *  message-free rather than this component inventing user-facing copy. */
  onBlockedDrop?: () => void;
  onOpenDir: (name: string) => void;
  onOpenFile: (name: string) => void;
  /** The row's ⋯ items. Kept in FileBrowser so the action wiring stays with the state it mutates. */
  rowMenu: (e: FileEntry) => MenuItem[];
  /** True for the whole span of any in-flight mutation with no modal
   *  currently covering the screen — a folder delete's measurement, a bulk
   *  delete, an upload loop, or a rename/copy/create's action+reload tail
   *  (FileBrowser's own derived `busy`). Gates BOTH doors a second mutation
   *  could otherwise open through, from this ONE prop, on purpose (review,
   *  round 2 — a whole-branch re-review found the two doors previously read
   *  TWO separately-named props carrying the same value, `rowActionsDisabled`
   *  and `busy`, with nothing structurally stopping a future caller from
   *  passing them inconsistently; collapsed to one prop so that mistake
   *  cannot happen):
   *   - The row ⋯ menu (every row's `FileRowMenu`) — the door a second
   *     mutation could open by starting a Rename on a DIFFERENT row while a
   *     delete the owner already confirmed is still running with nothing on
   *     screen disabled.
   *   - The drop zone (whole-branch review, Important 1) — it had no busy
   *     check at all before that review, so a drag-and-drop during (for one
   *     example) a folder delete's own "Measuring…" window could start an
   *     upload race on top of it: two `load()` calls and two
   *     `reloadThenReport()` calls racing on the same state, whichever lands
   *     last overwriting the report of whatever the OTHER one did, including
   *     an irreversible delete that already happened. Gates both the actual
   *     drop (`onDrop` becomes a no-op) and the visual affordance
   *     (`onDragOver`/`onDragEnter` stop reporting a would-be drop target as
   *     active) — a green "you can drop here" border that then silently
   *     swallows the drop would be its own small lie.
   *  Defaults to false so a caller that never passes it (none currently do
   *  besides FileBrowser) keeps behaving exactly as before. */
  busy?: boolean;
  query: string;
  onQueryChange: (v: string) => void;
  sortKey: SortKey;
  sortDir: SortDir;
  /** FileBrowser decides what clicking a header MEANS (same column toggles direction, a different one starts ascending) — this only reports which one was clicked. */
  onSort: (key: SortKey) => void;
  /** Selection lives in FileBrowser as a `Set<string>` of names — this component only renders it and reports raw gestures. */
  selected: Set<string>;
  /** `index` is the row's position within `entries` (already filtered+sorted) — FileBrowser resolves a Shift+click range against that same order, since it's the order actually on screen. */
  onToggleSelect: (name: string, index: number, shiftKey: boolean) => void;
  /** Selects (or clears) every entry CURRENTLY rendered — i.e. only what the filter shows, never what it hides. A "select all" that also grabbed hidden rows would delete files the owner never saw. */
  onSelectAllChange: (checked: boolean) => void;
};

// One clickable column header. `aria-sort` is only meaningful on the column
// currently driving the order — every other header says "none", not a
// direction it isn't actually sorted by.
//
// No `role="columnheader"` here (and no `role="row"` on the row it sits in,
// below): the brief asked only for aria-sort on the active header, and this
// list is a `<ul>/<li>`, not a table — completing real ARIA table semantics
// would mean a `role="grid"`/`"table"` ancestor plus `role="row"` on every
// data row and `role="gridcell"` on every cell, none of which exist here.
// columnheader/row with no such ancestor is invalid per the ARIA spec and
// reads as finished accessibility work that isn't — worse than plain
// buttons, which at least announce correctly as buttons.
function Th({
  label, sortKey, active, dir, onSort, style, className,
}: { label: string; sortKey: SortKey; active: boolean; dir: SortDir; onSort: (key: SortKey) => void; style?: React.CSSProperties; className?: string }) {
  return (
    <button
      type="button"
      aria-sort={active ? (dir === "asc" ? "ascending" : "descending") : "none"}
      onClick={() => onSort(sortKey)}
      className={cx("mono", "fm-th", className)}
      style={{ color: active ? "var(--text)" : "var(--text-mute)", fontSize: 12, cursor: "pointer", textAlign: "left", ...style }}
    >
      {label}{active ? (dir === "asc" ? " ▲" : " ▼") : ""}
    </button>
  );
}

export function FileList({
  entries,
  totalCount,
  loading,
  unread = false,
  expanded,
  editorOpen,
  dragActive,
  onDragActive,
  onDropFiles,
  onBlockedDrop,
  onOpenDir,
  onOpenFile,
  rowMenu,
  busy = false,
  query,
  onQueryChange,
  sortKey,
  sortDir,
  onSort,
  selected,
  onToggleSelect,
  onSelectAllChange,
}: FileListProps) {
  const filtering = query.trim() !== "";
  // Both zero: only "Empty folder" is true. The filter can only ever REMOVE
  // rows, so totalCount === 0 already implies the filtered list is empty too
  // — no need to also check `filtering` here.
  const emptyBecauseFiltered = entries.length === 0 && totalCount > 0;
  // Whole-branch review round 6 (H7, Important): `unread` splits what used
  // to be one "both zero -> Empty folder" case into two DIFFERENT sentences
  // — same reasoning FileTree.tsx's own "Could not read"/"No subfolders"
  // split already documents (and the incident it cites, folderDeleteBody's
  // partial-read-printed-as-zero bug): a folder that could not be read and
  // one that genuinely has nothing in it must never look interchangeable.
  const emptyBecauseUnread = entries.length === 0 && totalCount === 0 && unread;
  const emptyBecauseFolderIsEmpty = entries.length === 0 && totalCount === 0 && !unread;
  // "All" and "some" are about the entries ON SCREEN right now, matching
  // onSelectAllChange's own contract (visible only) — computing this against
  // some other set (e.g. every name ever selected) would desync the header
  // checkbox from what clicking it is actually about to do.
  const allSelected = entries.length > 0 && entries.every(e => selected.has(e.name));
  const someSelected = entries.some(e => selected.has(e.name));
  const selectAllRef = useRef<HTMLInputElement>(null);
  // `indeterminate` has no HTML attribute — it can only be set as a DOM
  // property, so a partial selection (not all, not none) has to be pushed in
  // via a ref rather than expressed in the JSX below. Left at its default
  // (false) would render the header checkbox fully unchecked while rows ARE
  // selected — the honest reading of "some selected" is neither box state on
  // its own.
  useEffect(() => {
    if (selectAllRef.current) selectAllRef.current.indeterminate = someSelected && !allSelected;
  }, [someSelected, allSelected]);
  return (
    <div
      className="fm-list-wrap"
      onDragOver={e => { e.preventDefault(); if (!busy) onDragActive(true); }}
      onDragEnter={e => { e.preventDefault(); if (!busy) onDragActive(true); }}
      onDragLeave={() => onDragActive(false)}
      onDrop={e => {
        e.preventDefault();
        onDragActive(false);
        // Short-circuit here, not just in the disabled affordance above: a
        // drop event can still land even when nothing visually invited it
        // (a drag that started before `busy` flipped true), and the
        // guarantee has to live in code, same reasoning as del()'s own
        // `if (deleteBusy || bulkBusy) return;` (useFileDeletion.ts) — what
        // renders disabled is not itself the guarantee.
        if (busy) { onBlockedDrop?.(); return; }
        onDropFiles(e.dataTransfer);
      }}
      style={{ border: dragActive ? "2px solid var(--grass-bright)" : "2px solid var(--line)" }}
    >
    {/* Filter box + honest count, as the FIRST CHILD of .fm-list-wrap rather
        than a sibling before it. .fm-list-wrap has to stay the component's
        OUTER element: `.fm-expanded .fm-list-wrap { flex: 1 1 0; … }`
        (components.css) only does anything when .fm-list-wrap's direct
        parent is the `.fm-expanded` flex column — wrapping it in another div
        here would put an unstyled, non-flex box between them and silently
        break Expanded mode's one-viewport layout (list/editor sharing the
        screen), the same failure class as the height comment below, reached
        through the DOM structure instead of an inline height. */}
    <div style={{ marginBottom: 8, display: "flex", gap: 10, alignItems: "center" }}>
      <SearchBox value={query} onChange={onQueryChange} placeholder="Filter this folder…" />
      {/* Only shown while a filter is actually typed: an always-on "7 of 7"
          would train the eye to stop reading it, which is exactly the moment
          it needs to be read — the instant it stops matching totalCount. */}
      {filtering && (
        <span className="mono" style={{ color: "var(--text-mute)", fontSize: 12, flex: "none" }}>{entries.length} of {totalCount}</span>
      )}
    </div>
    {/* Column headers. Laid out with the same flex geometry as a row below
        (name flex:1, size/modified fixed widths, a spacer matching the ⋯
        menu column) so the labels land over the columns they sort. */}
    <div className="fm-header" style={{ display: "flex", gap: 10, alignItems: "center", padding: "6px 10px", borderBottom: "2px solid var(--line)" }}>
      <input
        ref={selectAllRef}
        type="checkbox"
        // The label follows the SCOPE, which is the rows currently shown (see
        // onSelectAllChange's contract). Labelled "Select all" while a filter
        // is on, clicking the checked box deselects everything visible and
        // leaves a hidden selected row behind — a bar reading "1 selected"
        // with nothing checked on screen, from a control that just said it
        // was acting on "all".
        aria-label={filtering ? "Select all shown" : "Select all"}
        checked={allSelected}
        disabled={entries.length === 0}
        // Plain onChange, not onClick+preventDefault: React fires a
        // checkbox's onChange off the native CLICK event (its own
        // ChangeEventPlugin quirk), so the DOM's own toggle-then-possibly-
        // revert dance around a prevented click never happens here — a real
        // bug this file hit (see the row checkbox below for the story).
        onChange={() => onSelectAllChange(!allSelected)}
        style={{ flex: "none", cursor: entries.length === 0 ? "default" : "pointer" }}
      />
      <Th label="Name" sortKey="name" active={sortKey === "name"} dir={sortDir} onSort={onSort} className="fm-col-name" />
      <Th label="Size" sortKey="size" active={sortKey === "size"} dir={sortDir} onSort={onSort} className="fm-col-size" />
      <Th label="Modified" sortKey="modified" active={sortKey === "modified"} dir={sortDir} onSort={onSort} className="fm-col-mtime" />
      <span aria-hidden="true" style={{ flex: "none", width: 28 }} />
    </div>
    {/*
      Expanded mode sets NO inline height: the overlay is one viewport tall
      and `.fm-expanded` shares it between this list and the editor as a flex
      column. An inline height here would beat the stylesheet and pin the
      list to a viewport of its own again — which is exactly how the list
      (calc(100vh - 190px)) and the editor (calc(100vh - 260px)) came to ask
      for 200vh - 450px of space inside 100vh, putting the editor below the
      fold of the mode built to make editing bigger.

      Inline mode still needs a number, because nothing there bounds the
      pane. `calc(100vh - 420px)` is the page chrome above it; with a file
      open the list gives most of that back (40vh) so the 320px editor lands
      on screen with it instead of a screenful below.
    */}
    <ul className="styled-scroll" style={{
      listStyle: "none", padding: 0, overflow: "auto",
      ...(expanded ? {} : { height: editorOpen ? "40vh" : "calc(100vh - 420px)", minHeight: editorOpen ? 200 : 320 }),
    }}>
      {loading
        ? <li style={{ padding: "10px 12px", color: "var(--text-mute)" }}>Loading…</li>
        // Whole-branch review round 6 (H7, Important): "Could not read this
        // folder" — reusing FileTree.tsx's own wording for the identical
        // distinction (minus its "click ▼ above to retry" tail, which names
        // a control that does not exist here) — must be checked BEFORE
        // emptyBecauseFolderIsEmpty: an unread folder is ALSO zero/zero, and
        // claiming it is simply empty is the exact lie this split exists to
        // avoid. The status line above this list (FileBrowser's own `msg`)
        // carries the specific error; this line only has to avoid claiming
        // the wrong THING happened.
        : emptyBecauseUnread
          ? <li style={{ padding: "10px 12px", color: "var(--bad)" }}>Could not read this folder</li>
          // Empty-because-empty and empty-because-filtered read as different
          // sentences on purpose: this panel exists so an owner can check
          // their files are still there, and a filter silently emptying the
          // view would look exactly like the files having vanished.
          : emptyBecauseFolderIsEmpty
            ? <li style={{ padding: "10px 12px", color: "var(--text-mute)" }}>Empty folder</li>
            : emptyBecauseFiltered
              ? <li style={{ padding: "10px 12px", color: "var(--text-mute)" }}>No matches</li>
              : entries.map((e, idx) => (
            <li key={e.name} style={{ padding: "7px 10px", display: "flex", gap: 10, alignItems: "center", minWidth: 0, borderTop: "1px solid var(--line-soft)" }}>
              <input
                type="checkbox"
                aria-label={`Select ${e.name}`}
                checked={selected.has(e.name)}
                // A first version of this used onClick + preventDefault() +
                // readOnly, matching a pattern that "should" work for a
                // controlled checkbox with custom click logic. It didn't:
                // preventDefault cancels the native checkbox's own toggle,
                // but that toggle-then-cancel round trip happens OUTSIDE
                // React's input-value tracker, and left the DOM checkbox
                // stuck unchecked even after React re-rendered `checked`
                // true — reproduced with a Shift+click range where the far
                // endpoint of the range silently stayed unchecked. Plain
                // onChange sidesteps it entirely: React derives a
                // checkbox's onChange from the native click event itself
                // (its own long-standing internal quirk), so
                // `ev.nativeEvent` here IS the click and still carries
                // `shiftKey` — no preventDefault, no revert, no tracker
                // desync.
                onChange={ev => onToggleSelect(e.name, idx, (ev.nativeEvent as MouseEvent).shiftKey)}
                style={{ flex: "none", cursor: "pointer" }}
              />
              {/* Name + its narrow-viewport meta line, stacked. The wrapper is
                  the shrinkable cell (.fm-col-name); the button inside it can
                  then ellipsise without the meta line widening the row. */}
              <span className="fm-col-name">
                <button className="mono fm-name-btn" onClick={() => (e.isDir ? onOpenDir(e.name) : onOpenFile(e.name))}
                  style={{ color: e.isDir ? "var(--grass-bright)" : "var(--text)" }}>
                  {e.isDir ? `${e.name}/` : e.name}
                </button>
                {/* Hidden by default, shown only where the two columns to the
                    right are dropped (components.css, ≤600px), so the size and
                    time do not disappear on a phone — they move under the
                    name. Built from the SAME helpers the columns use: a second
                    formatting path here would be a second truth about the same
                    bytes and instant. A folder has no size (the column is
                    empty by design), so it contributes no separator either. */}
                <span className="mono fm-row-meta" title={mtimeTitle(e.modTime)}>
                  {[e.isDir ? "" : humanSize(e.size), formatMtime(e.modTime)].filter(Boolean).join(" · ")}
                </span>
              </span>
              <span className="mono fm-col-size">{e.isDir ? "" : humanSize(e.size)}</span>
              {/* The visible time is the viewer's own timezone; the title
                  carries the same instant in UTC so a row can be reconciled
                  with a server log without a second column. Absent entirely
                  for an unknown time (mtimeTitle returns undefined) rather
                  than inventing one. */}
              <span className="mono fm-col-mtime" title={mtimeTitle(e.modTime)}>{formatMtime(e.modTime)}</span>
              <FileRowMenu
                label={e.name}
                items={rowMenu(e)}
                disabled={busy}
              />
            </li>
          ))
      }
    </ul>
    </div>
  );
}
