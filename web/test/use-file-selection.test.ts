import { describe, it, expect } from "vitest";
import { renderHook, act } from "@testing-library/react";
import { useFileSelection } from "@/lib/useFileSelection";

// The list rendered on screen right now, in order — index 0..4. Matches the
// shape toggleSelect/selectAllVisible are actually called with in
// FileBrowser (visibleEntries.map(e => e.name)), without pulling FileEntry
// into a hook that has no other reason to know about it.
const VISIBLE = ["backups", "notes", "readme.txt", "todo.txt", "world"];

describe("useFileSelection", () => {
  it("starts with nothing selected", () => {
    const { result } = renderHook(() => useFileSelection());
    expect(result.current.selected.size).toBe(0);
  });

  it("a plain toggle selects, and toggling the same name again deselects", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("notes", 1, false, VISIBLE));
    expect(result.current.selected.has("notes")).toBe(true);
    act(() => result.current.toggleSelect("notes", 1, false, VISIBLE));
    expect(result.current.selected.has("notes")).toBe(false);
  });

  it("a plain toggle leaves other selected names alone", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("backups", 0, false, VISIBLE));
    act(() => result.current.toggleSelect("world", 4, false, VISIBLE));
    expect([...result.current.selected].sort()).toEqual(["backups", "world"]);
  });

  it("Shift+click selects the range downward, from the last plain click to this one", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("backups", 0, false, VISIBLE)); // anchor = 0
    act(() => result.current.toggleSelect("world", 4, true, VISIBLE)); // shift -> 0..4
    expect([...result.current.selected].sort()).toEqual(VISIBLE.slice().sort());
  });

  it("Shift+click selects the range upward too, same span in reverse", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("world", 4, false, VISIBLE)); // anchor = 4
    act(() => result.current.toggleSelect("backups", 0, true, VISIBLE)); // shift -> 0..4
    expect([...result.current.selected].sort()).toEqual(VISIBLE.slice().sort());
  });

  it("Shift+click with no prior anchor behaves like a plain toggle", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("notes", 1, true, VISIBLE));
    expect([...result.current.selected]).toEqual(["notes"]);
  });

  it("a later plain click resets the anchor, so the next Shift+click ranges from there", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("backups", 0, false, VISIBLE)); // anchor = 0
    act(() => result.current.toggleSelect("world", 4, true, VISIBLE)); // range 0..4, anchor -> 4
    act(() => result.current.clear());
    act(() => result.current.toggleSelect("readme.txt", 2, false, VISIBLE)); // anchor = 2
    act(() => result.current.toggleSelect("world", 4, true, VISIBLE)); // range 2..4, not 0..4
    expect([...result.current.selected].sort()).toEqual(["readme.txt", "todo.txt", "world"]);
  });

  it("selectAllVisible(true) selects exactly the passed list, not anything outside it", () => {
    const { result } = renderHook(() => useFileSelection());
    const filtered = ["readme.txt", "todo.txt"]; // a filtered subset, e.g. "txt" typed into the search box
    act(() => result.current.selectAllVisible(filtered, true));
    expect([...result.current.selected].sort()).toEqual(["readme.txt", "todo.txt"]);
  });

  it("selectAllVisible(false) clears only the passed list, leaving a selected-but-hidden name untouched", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("world", 4, false, VISIBLE)); // selected while unfiltered
    const filtered = ["readme.txt", "todo.txt"]; // "world" is not in this filtered view
    act(() => result.current.selectAllVisible(filtered, true));
    act(() => result.current.selectAllVisible(filtered, false));
    expect([...result.current.selected]).toEqual(["world"]);
  });

  it("pruneToListing on a same-folder refresh drops vanished names and keeps the ones still present", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("readme.txt", 2, false, VISIBLE));
    act(() => result.current.toggleSelect("todo.txt", 3, false, VISIBLE));
    // readme.txt got renamed away in the refresh; todo.txt is still there.
    act(() => result.current.pruneToListing(["backups", "notes", "todo.txt", "world"], false));
    expect([...result.current.selected]).toEqual(["todo.txt"]);
  });

  it("pruneToListing on a folder change drops the whole selection, even names the new listing also happens to contain", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("readme.txt", 2, false, VISIBLE));
    // The new folder happens to also contain a file named readme.txt — a
    // DIFFERENT file that only shares a name. folderChanged=true must not
    // carry the old selection over onto it.
    act(() => result.current.pruneToListing(["readme.txt"], true));
    expect(result.current.selected.size).toBe(0);
  });

  it("pruneToListing resets the anchor, so a Shift+click right after ranges from nowhere until a plain click sets a new anchor", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("backups", 0, false, VISIBLE)); // anchor = 0
    act(() => result.current.pruneToListing(VISIBLE, false)); // same names survive, anchor still resets
    // Shift+click with the anchor gone behaves like a plain toggle, not a
    // range from the stale index 0.
    act(() => result.current.toggleSelect("world", 4, true, VISIBLE));
    expect([...result.current.selected].sort()).toEqual(["backups", "world"]);
  });

  it("resetAnchor alone leaves the selection itself untouched", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("backups", 0, false, VISIBLE));
    act(() => result.current.resetAnchor());
    expect([...result.current.selected]).toEqual(["backups"]);
    // …but the next Shift+click ranges from nowhere, since the anchor is gone.
    act(() => result.current.toggleSelect("world", 4, true, VISIBLE));
    expect([...result.current.selected].sort()).toEqual(["backups", "world"]);
  });

  it("clear empties the selection and resets the anchor", () => {
    const { result } = renderHook(() => useFileSelection());
    act(() => result.current.toggleSelect("backups", 0, false, VISIBLE));
    act(() => result.current.toggleSelect("world", 4, true, VISIBLE)); // range 0..4
    act(() => result.current.clear());
    expect(result.current.selected.size).toBe(0);
    act(() => result.current.toggleSelect("world", 4, true, VISIBLE)); // no anchor -> plain toggle
    expect([...result.current.selected]).toEqual(["world"]);
  });
});
