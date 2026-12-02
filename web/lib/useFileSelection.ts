"use client";
import { useRef, useState } from "react";

// Bulk selection, by name — names are unique within one folder listing, so a
// Set of them is enough without needing per-row ids. This hook is a pure
// move of that state and its four operations out of FileBrowser.tsx: every
// comment below explains behavior a caller depends on, carried over from
// where it used to live, not new reasoning written for the move itself.
export function useFileSelection() {
  const [selected, setSelected] = useState<Set<string>>(new Set());
  // The index (within whatever order a caller is currently rendering) of the
  // last row a plain click touched — Shift+click extends the selection from
  // here. A ref because it's an interaction anchor, not something any render
  // depends on. Callers must invalidate it (via resetAnchor, or implicitly
  // via pruneToListing) whenever the visible order can change without a
  // selection change causing it — filtering, sorting, a fresh listing —
  // because a stale index into a reordered list would silently span the
  // wrong range on the next Shift+click.
  const lastSelectedIndexRef = useRef<number | null>(null);

  // A plain click toggles one row; Shift+click extends from the last row a
  // plain click touched to this one, in whichever direction that is (the
  // lo/hi swap below). `index` and `visibleNames` describe the SAME rendered
  // order the caller is showing on screen right now, not raw fetch order —
  // the range is resolved against what's actually visible.
  function toggleSelect(name: string, index: number, shiftKey: boolean, visibleNames: string[]) {
    // Read the anchor into a local BEFORE scheduling the state update, and
    // close over THAT rather than the ref. setSelected's updater runs later
    // (React defers it past the rest of this synchronous handler) — writing
    // `lastSelectedIndexRef.current = index` below happens first regardless,
    // so an updater that read the ref live would see this click's own index
    // as "the anchor", collapsing every Shift+click range to a single row.
    const anchor = lastSelectedIndexRef.current;
    setSelected(prev => {
      const next = new Set(prev);
      if (shiftKey && anchor !== null) {
        const lo = Math.min(anchor, index);
        const hi = Math.max(anchor, index);
        for (let i = lo; i <= hi; i++) {
          const n = visibleNames[i];
          if (n) next.add(n);
        }
      } else if (next.has(name)) {
        next.delete(name);
      } else {
        next.add(name);
      }
      return next;
    });
    lastSelectedIndexRef.current = index;
  }

  // Only touches the names CURRENTLY rendered (visibleNames — already
  // filtered) — a name hidden by the filter is left exactly as it was, so
  // toggling select-all while filtered can never select (or deselect) a row
  // the caller cannot see.
  function selectAllVisible(visibleNames: string[], checked: boolean) {
    setSelected(prev => {
      const next = new Set(prev);
      for (const n of visibleNames) {
        if (checked) next.add(n); else next.delete(n);
      }
      return next;
    });
  }

  // The Shift+click anchor is an INDEX into the rendered order, so anything
  // that changes which row sits at a given index — a re-sort, a filter
  // change — invalidates it whether or not the selection itself changes: a
  // different row can land at that same index, and a stale anchor would
  // silently span the wrong range on the next Shift+click.
  function resetAnchor() {
    lastSelectedIndexRef.current = null;
  }

  // The anchor and the whole selection, cleared together — the shape every
  // caller that empties the selection outright (a bulk delete that
  // succeeded, "Clear", the empty-selection backstop) needs, so the pairing
  // can't be forgotten at a new call site the way it would if each one had
  // to repeat both statements itself.
  function clear() {
    setSelected(new Set());
    lastSelectedIndexRef.current = null;
  }

  // Called with every fresh listing, whether or not the folder itself
  // changed. On a real folder change (`folderChanged`), the old selection
  // cannot mean anything in the new folder, so it's dropped outright. On a
  // same-folder refresh (rename/copy/mkdir/newFile/uploadFiles all reload
  // the folder they're already standing in), a selection made moments
  // before is meant to survive — but surviving is not the same as surviving
  // INTACT: that same refresh is exactly how a selected entry can stop
  // existing (renamed out from under it, deleted by someone else), and a
  // Set that keeps a name nobody can see anymore would count a row that
  // isn't there. `nextNames` is the fresh listing's own names; anything
  // selected that isn't in it is dropped, everything that is stays. The
  // anchor is reset either way — it's an index into a listing that just
  // changed underneath it.
  function pruneToListing(nextNames: string[], folderChanged: boolean) {
    if (folderChanged) {
      setSelected(new Set());
    } else {
      const present = new Set(nextNames);
      setSelected(prev => {
        const kept = [...prev].filter(n => present.has(n));
        return kept.length === prev.size ? prev : new Set(kept);
      });
    }
    lastSelectedIndexRef.current = null;
  }

  return { selected, toggleSelect, selectAllVisible, resetAnchor, clear, pruneToListing };
}
