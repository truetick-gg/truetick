import { describe, it, expect, vi, beforeEach } from "vitest";
import { renderHook, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({ entries: [] })),
}));

import { useFileListing, type UseFileListingArgs, type LoadResult } from "@/lib/useFileListing";
import * as actions from "@/app/actions";

function entry(name: string, size = 1) {
  return { name, isDir: false, size, modTime: 0 };
}

function baseArgs(overrides: Partial<UseFileListingArgs> = {}): UseFileListingArgs {
  return {
    id: overrides.id ?? "srv1",
    onListing: overrides.onListing ?? vi.fn(),
    confirmDiscard: overrides.confirmDiscard ?? vi.fn(async () => true),
    hasUnsaved: overrides.hasUnsaved ?? vi.fn(() => false),
  };
}

// Renders the hook. Unlike an earlier version of this hook, it does NOT
// self-trigger a first load("") on mount (that responsibility moved to
// FileBrowser.tsx — see useFileListing.ts's own comment on why: an effect
// firing INSIDE this hook can only ever call the hook's own RAW load, never
// a caller's wrapped version, which broke a live server switch). So every
// load()/reloadThenReport()/silentReload() call below is one the test
// triggers on purpose; nothing happens automatically after render.
async function renderListing(overrides: Partial<UseFileListingArgs> = {}) {
  const args = baseArgs(overrides);
  const { result } = renderHook(() => useFileListing(args));
  await act(async () => {});
  return { result, args };
}

beforeEach(() => {
  vi.clearAllMocks();
  (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(async () => ({ entries: [] }));
});

describe("useFileListing", () => {
  // The whole point of the callback (over a plain "call it after" hook): a
  // caller pruning a bulk-selection Set against the fresh names has to see
  // them before the render that shows the new folder, or a delete fired in
  // that gap targets whatever the SELECTION still thinks is on screen, not
  // what actually is. This test proves the ORDERING, not just that
  // onListing eventually runs.
  it("calls onListing synchronously before the new entries are readable", async () => {
    const seenEntriesAtCallTime: string[][] = [];
    // renderHook() called directly (not through the renderListing helper) so
    // `result` is assigned SYNCHRONOUSLY before the explicit load() call
    // below fires onListing — closing over a not-yet-returned `result` from
    // inside renderListing would read it before initialization.
    const args = baseArgs({
      onListing: vi.fn(() => {
        seenEntriesAtCallTime.push(result.current.entries.map(e => e.name));
      }),
    });
    const { result } = renderHook(() => useFileListing(args));

    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      entries: [entry("new.txt")],
    });

    await act(async () => { await result.current.load("folder"); });

    // At the moment onListing ran, `entries` still held the OLD (empty)
    // listing — proving the callback fires BEFORE setEntries commits, not
    // merely that it fires at some point during load().
    expect(seenEntriesAtCallTime).toEqual([[]]);
    // …and by the time load() has returned, the new listing is in fact readable.
    expect(result.current.entries.map(e => e.name)).toEqual(["new.txt"]);
  });

  it("returns 'cancelled' and keeps the old listing when the owner declines to lose edits", async () => {
    let dirty = false;
    const confirmDiscard = vi.fn(async () => false);
    const { result } = await renderListing({ hasUnsaved: () => dirty, confirmDiscard });

    // Establish a real listing first, while nothing is at risk.
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      entries: [entry("a.txt")],
    });
    await act(async () => { await result.current.load("folderA"); });
    expect(result.current.path).toBe("folderA");
    const entriesBefore = result.current.entries;

    // Now there is something to lose, and the owner declines.
    dirty = true;
    let outcome: LoadResult | undefined;
    await act(async () => { outcome = await result.current.load("folderB"); });

    expect(outcome).toBe("cancelled");
    expect(confirmDiscard).toHaveBeenCalledTimes(1);
    // Half a transition is worse than no transition: path did NOT move to
    // folderB, and the listing is exactly what it was before.
    expect(result.current.path).toBe("folderA");
    expect(result.current.entries).toBe(entriesBefore);
    // The fetch for folderB must never even have been attempted — the gate
    // is checked before any network call, not after.
    expect(actions.listFilesAction).toHaveBeenCalledTimes(1); // folderA only
  });

  it("returns 'failed' and says so in msg when the listing call rejects", async () => {
    const { result } = await renderListing();
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: "Could not list files",
    });

    let outcome: LoadResult | undefined;
    await act(async () => { outcome = await result.current.load("folder"); });

    expect(outcome).toBe("failed");
    expect(result.current.msg).toBe("Could not list files");
    // A failed fetch must not silently keep whatever loading state it left behind.
    expect(result.current.loading).toBe(false);
  });

  it("does not ask about unsaved edits when hasUnsaved() is false", async () => {
    const confirmDiscard = vi.fn(async () => true);
    const { result } = await renderListing({ hasUnsaved: () => false, confirmDiscard });

    await act(async () => { await result.current.load("folder"); });

    expect(confirmDiscard).not.toHaveBeenCalled();
  });

  it("tells onListing whether the folder changed, not just what is in it", async () => {
    const onListing = vi.fn();
    const { result } = await renderListing({ onListing });

    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      entries: [entry("a.txt")],
    });
    await act(async () => { await result.current.load("folderA"); }); // "" -> "folderA": real navigation
    expect(onListing).toHaveBeenLastCalledWith(["a.txt"], true);

    onListing.mockClear();
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      entries: [entry("a.txt"), entry("b.txt")],
    });
    await act(async () => { await result.current.load("folderA"); }); // same folder: a refresh
    expect(onListing).toHaveBeenLastCalledWith(["a.txt", "b.txt"], false);
  });

  describe("reloadThenReport", () => {
    it("reports `done` as-is after a normal ('ok') reload", async () => {
      const { result } = await renderListing();
      let outcome: LoadResult | undefined;
      await act(async () => { outcome = await result.current.reloadThenReport("Created readme.txt"); });
      expect(outcome).toBe("ok");
      expect(result.current.msg).toBe("Created readme.txt");
    });

    it("appends the 'was not refreshed' caveat, and still returns 'cancelled', when the owner declines", async () => {
      const { result } = await renderListing({ hasUnsaved: () => true, confirmDiscard: async () => false });
      let outcome: LoadResult | undefined;
      await act(async () => { outcome = await result.current.reloadThenReport("Created readme.txt"); });
      expect(outcome).toBe("cancelled");
      expect(result.current.msg).toMatch(/^Created readme\.txt\. The list below was not refreshed/);
    });

    it("does not overwrite load()'s own error message on a failed reload", async () => {
      const { result } = await renderListing();
      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ error: "disk full" });
      let outcome: LoadResult | undefined;
      await act(async () => { outcome = await result.current.reloadThenReport("Created readme.txt"); });
      expect(outcome).toBe("failed");
      // The more current fact (the fetch's own error) wins, not the caller's "done" claim.
      expect(result.current.msg).toBe("disk full");
      expect(result.current.msg).not.toMatch(/Created readme\.txt/);
    });
  });

  describe("silentReload", () => {
    it("refreshes entries without asking confirmDiscard, even when hasUnsaved() is true", async () => {
      const confirmDiscard = vi.fn(async () => true);
      const { result } = await renderListing({ hasUnsaved: () => true, confirmDiscard });
      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
        entries: [entry("fresh.txt")],
      });

      await act(async () => { await result.current.silentReload(); });

      expect(confirmDiscard).not.toHaveBeenCalled();
      expect(result.current.entries.map(e => e.name)).toEqual(["fresh.txt"]);
      // msg is untouched by a silent reload — no clear, no set.
      expect(result.current.msg).toBe("");
    });

    it("does not paint a stale folder's listing over one the owner already navigated to", async () => {
      const { result } = await renderListing();

      let resolveStale!: (v: { entries: unknown[] }) => void;
      const stale = new Promise<{ entries: unknown[] }>(res => { resolveStale = res; });
      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementationOnce(() => stale);
      // Start silentReload for the CURRENT folder ("") but don't let it resolve yet.
      let silentReloadDone: Promise<void>;
      act(() => { silentReloadDone = result.current.silentReload(); });

      // Navigate away while that fetch is still in flight.
      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
        entries: [entry("in-new-folder.txt")],
      });
      await act(async () => { await result.current.load("elsewhere"); });
      expect(result.current.entries.map(e => e.name)).toEqual(["in-new-folder.txt"]);

      // NOW resolve the stale fetch — it must not overwrite the current view.
      await act(async () => {
        resolveStale({ entries: [entry("root-file.txt")] });
        await silentReloadDone;
      });
      expect(result.current.entries.map(e => e.name)).toEqual(["in-new-folder.txt"]);
    });

    // Whole-branch review (Critical, C2): the guard above only ever checks
    // `pathRef.current !== forPath` — it says nothing about `id`. ServerSections
    // keeps one FileBrowser (and this hook) instance mounted across a SERVER
    // switch, only changing the `id` constructor arg on re-render, and the
    // id-triggered effect (FileBrowser.tsx) always navigates to path "" — so
    // `pathRef.current === forPath` (both "") is the NORMAL case for a switch,
    // not a guard against one. Driving `id` instead of `path`, same shape as
    // the "does not paint a stale folder's listing" test above.
    it("does not paint a stale SERVER's listing via silentReload after the owner switched servers", async () => {
      const onListing = vi.fn();
      const { result, rerender } = renderHook(
        (props: UseFileListingArgs) => useFileListing(props),
        { initialProps: baseArgs({ onListing }) },
      );
      await act(async () => {});

      let resolveStaleA!: (v: { entries: unknown[] }) => void;
      const staleA = new Promise<{ entries: unknown[] }>(res => { resolveStaleA = res; });
      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementationOnce(() => staleA);
      // Start silentReload for server A's current folder ("") but don't let it resolve yet.
      let silentReloadDone: Promise<void>;
      act(() => { silentReloadDone = result.current.silentReload(); });

      // The owner switches servers — a live `id` prop change on the SAME
      // instance, not a remount.
      rerender(baseArgs({ id: "serverB", onListing }));
      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
        entries: [entry("B-only.txt")],
      });
      await act(async () => { await result.current.load(""); });
      expect(result.current.entries.map(e => e.name)).toEqual(["B-only.txt"]);
      onListing.mockClear();

      // NOW server A's stale fetch resolves. Both calls target path "" —
      // the path-only guard sees no difference and would let this through.
      await act(async () => {
        resolveStaleA({ entries: [entry("A-secret.txt")] });
        await silentReloadDone;
      });
      expect(result.current.entries.map(e => e.name)).toEqual(["B-only.txt"]);
      // Downstream (FileBrowser.tsx) wires onListing straight to
      // pruneToListing — a stale call reaching it hands the bulk-selection
      // pruning server A's names while the list shows server B.
      expect(onListing).not.toHaveBeenCalled();
    });

    // Same defect, `load()`'s own path (:94-116) — it has NO id (or path)
    // guard at all after its await, so a `load("")` issued for server A that
    // resolves after the owner has already switched to server B silently
    // overwrites B's freshly-loaded listing with A's.
    it("reports 'superseded' and leaves the current server's listing alone when load() resolves after an id switch", async () => {
      const { result, rerender } = renderHook(
        (props: UseFileListingArgs) => useFileListing(props),
        { initialProps: baseArgs({ id: "serverA" }) },
      );
      await act(async () => {});

      let resolveStaleA!: (v: { entries: unknown[] }) => void;
      const staleA = new Promise<{ entries: unknown[] }>(res => { resolveStaleA = res; });
      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementationOnce(() => staleA);
      let staleLoadDone!: Promise<LoadResult>;
      act(() => { staleLoadDone = result.current.load(""); }); // in flight for server A

      rerender(baseArgs({ id: "serverB" }));
      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
        entries: [entry("B-only.txt")],
      });
      await act(async () => { await result.current.load(""); });
      expect(result.current.entries.map(e => e.name)).toEqual(["B-only.txt"]);
      // A message the fresh (B) load is responsible for — the stale A
      // resolution below must leave it exactly alone, msg included.
      act(() => { result.current.setMsg("current for B"); });

      let outcome: LoadResult | undefined;
      await act(async () => {
        resolveStaleA({ entries: [entry("A-secret.txt")] });
        outcome = await staleLoadDone;
      });

      expect(outcome).toBe("superseded");
      expect(result.current.entries.map(e => e.name)).toEqual(["B-only.txt"]);
      expect(result.current.msg).toBe("current for B");
    });

    // Whole-branch review round 3 (Minor 3): `forId` is captured before
    // confirmDiscard() — but the id check that uses it only ran AFTER the
    // fetch, past setMsg("")/setLoading(true). A discard prompt opened for a
    // stale server A, left on screen while the owner switches to B and B's
    // own load() finishes normally, then resolves: the prologue ran anyway,
    // clobbering B's msg and flipping loading true — and because the (only)
    // id check sits after the await, the stale call still issued its own
    // fetch AND returned "superseded" without ever setting loading back to
    // false, leaving B's screen stuck on "Loading…" forever.
    it("does not stomp server B's state via a confirmDiscard() prompt left open from a stale server A call", async () => {
      let resolveConfirm!: (v: boolean) => void;
      const pendingConfirm = new Promise<boolean>(res => { resolveConfirm = res; });
      const confirmDiscard = vi.fn(() => pendingConfirm);
      let dirty = true; // true only for server A's call below
      const { result, rerender } = renderHook(
        (props: UseFileListingArgs) => useFileListing(props),
        { initialProps: baseArgs({ id: "serverA", hasUnsaved: () => dirty, confirmDiscard }) },
      );
      await act(async () => {});

      // Server A's load() finds unsaved edits and opens the discard prompt —
      // held pending, never resolved yet.
      let staleLoadDone!: Promise<LoadResult>;
      act(() => { staleLoadDone = result.current.load("folderA"); });
      expect(confirmDiscard).toHaveBeenCalledTimes(1);

      // The owner switches servers while that prompt is still open on
      // screen (ServerSections keeps this hook's instance mounted across
      // the switch) — server B's own load has nothing to lose.
      dirty = false;
      rerender(baseArgs({ id: "serverB", hasUnsaved: () => dirty, confirmDiscard }));
      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
        entries: [entry("B-only.txt")],
      });
      await act(async () => { await result.current.load(""); });
      expect(result.current.entries.map(e => e.name)).toEqual(["B-only.txt"]);
      expect(result.current.loading).toBe(false);
      const callsAfterB = (actions.listFilesAction as ReturnType<typeof vi.fn>).mock.calls.length;
      // A message B's own load is responsible for — the stale A prompt
      // resolving below must leave it exactly alone.
      act(() => { result.current.setMsg("current for B"); });

      // NOW the stale A prompt resolves (owner finally clicks something on
      // a dialog that, in the real UI, is no longer even on screen).
      let outcome: LoadResult | undefined;
      await act(async () => {
        resolveConfirm(true);
        outcome = await staleLoadDone;
      });

      expect(outcome).toBe("superseded");
      // Never got stuck — the stale call must not touch loading at all.
      expect(result.current.loading).toBe(false);
      // Never clobbered — the stale call must not touch msg at all.
      expect(result.current.msg).toBe("current for B");
      expect(result.current.entries.map(e => e.name)).toEqual(["B-only.txt"]);
      // The id check must happen BEFORE the fetch, not just before writing
      // the result — the stale call must never even call listFilesAction.
      expect((actions.listFilesAction as ReturnType<typeof vi.fn>).mock.calls.length).toBe(callsAfterB);
    });
  });
});
