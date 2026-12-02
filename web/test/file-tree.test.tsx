import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({ entries: [] })),
}));

import { FileTree } from "@/components/files/FileTree";
import * as actions from "@/app/actions";

function entry(name: string, isDir: boolean) {
  return { name, isDir, size: isDir ? 0 : 1, modTime: 0 };
}

// Maps a FOLDER PATH to what listFilesAction should answer for it — the same
// per-path-one-call shape the real hook (useFileListing) already uses, just
// keyed by path instead of returning one fixed listing. A path with no entry
// in `map` answers with an empty listing (harmless default; every test below
// declares every path it actually visits).
function mockListing(map: Record<string, { entries?: ReturnType<typeof entry>[]; error?: string }>) {
  (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
    async (_id: string, path: string) => map[path] ?? { entries: [] },
  );
}

beforeEach(() => vi.clearAllMocks());

describe("FileTree", () => {
  it("shows only folders, never files", async () => {
    mockListing({
      "": { entries: [entry("plugins", true), entry("world", true), entry("server.properties", false)] },
    });
    render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    expect(screen.getByText("plugins")).toBeTruthy();
    expect(screen.getByText("world")).toBeTruthy();
    // The file must never render as a node — this is a FOLDER tree.
    expect(screen.queryByText("server.properties")).toBeNull();
  });

  it("loads a node's children once, on first expand", async () => {
    mockListing({
      "": { entries: [entry("plugins", true)] },
      "plugins": { entries: [entry("sub", true)] },
    });
    render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});
    // Root loads automatically (it starts expanded) — one call so far.
    expect(actions.listFilesAction).toHaveBeenCalledTimes(1);

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand plugins" }));
    });
    expect(actions.listFilesAction).toHaveBeenCalledTimes(2);
    expect(screen.getByText("sub")).toBeTruthy();

    // Collapse, then expand again — must read from cache, not refetch.
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Collapse plugins" }));
    });
    expect(screen.queryByText("sub")).toBeNull();

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand plugins" }));
    });
    expect(screen.getByText("sub")).toBeTruthy();
    expect(actions.listFilesAction).toHaveBeenCalledTimes(2); // still 2 — cached, not refetched
  });

  it("says a node could not be read, instead of drawing it empty", async () => {
    mockListing({
      "": { entries: [entry("broken", true)] },
      "broken": { error: "Could not list files" },
    });
    render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand broken" }));
    });

    // A failed read must say so — not render as though the folder were
    // simply empty. Different statements, so they must be different text.
    expect(screen.getByText(/could not read/i)).toBeTruthy();
    expect(screen.queryByText(/no subfolders/i)).toBeNull();
  });

  // Whole-branch review (Important, I1): the toggle button was rendered only
  // for `!forceOpen`, and the ROOT is always rendered with forceOpen — so a
  // root-level read failure (the FIRST fetch this component ever makes,
  // fired the instant Expand opens, and so the highest-probability error
  // state here) hit the SAME error row every other errored node gets,
  // telling the owner to "click ▼ above to retry" while no ▼ existed
  // anywhere on screen. toggle("") already retries correctly — the only
  // fix is rendering the control.
  it("renders a working retry control for a root-level read failure, not just text naming one", async () => {
    mockListing({ "": { error: "Could not list files" } });
    render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    expect(screen.getByText(/could not read this folder/i)).toBeTruthy();
    // The fix: a real control exists, named the same way every other errored
    // node's is (see "names the error node's control by what it does" below).
    const retry = screen.getByRole("button", { name: "Retry /" });
    expect(retry).toBeTruthy();

    mockListing({ "": { entries: [entry("recovered", true)] } });
    await act(async () => { fireEvent.click(retry); });
    expect(screen.queryByText(/could not read this folder/i)).toBeNull();
    expect(screen.getByText("recovered")).toBeTruthy();
  });

  it("marks the folder currently open in the list", async () => {
    mockListing({
      "": { entries: [entry("plugins", true), entry("world", true)] },
    });
    render(<FileTree id="srv1" selectedPath="plugins" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    expect(screen.getByRole("button", { name: "plugins" }).getAttribute("aria-current")).toBe("true");
    expect(screen.getByRole("button", { name: "world" }).getAttribute("aria-current")).toBeNull();
  });

  it("shows a node with no subfolders as a leaf, not as unread", async () => {
    mockListing({
      "": { entries: [entry("empty-ish", true)] },
      // A real, successful read — the folder just has no SUBFOLDERS (it has
      // a file, which the tree never shows anyway). This is "nothing here",
      // not "we don't know what's here", and must read as the former.
      "empty-ish": { entries: [entry("readme.txt", false)] },
    });
    render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand empty-ish" }));
    });

    expect(screen.queryByText(/could not read/i)).toBeNull();
    expect(screen.getByText(/no subfolders/i)).toBeTruthy();
  });

  // Review finding (Critical): ServerSections keeps a FileBrowser pane
  // MOUNTED across a server switch — the same shape as Task 1's own Critical
  // (useFileListing's id-triggered load) — so `id` changing on a LIVE
  // FileTree instance, with a fetch already in flight for the OLD id, is
  // ordinary use, not an edge case. Reproduced with a manually-controlled
  // promise the same way use-file-listing.test.ts's "does not paint a stale
  // folder's listing over one the owner already navigated to" does.
  it("discards a folder fetch that resolves after the server id changed underneath it", async () => {
    let resolveSrv1Plugins!: (v: { entries?: ReturnType<typeof entry>[]; error?: string }) => void;
    const srv1PluginsPending = new Promise<{ entries?: ReturnType<typeof entry>[]; error?: string }>(res => {
      resolveSrv1Plugins = res;
    });

    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (id: string, path: string) => {
        if (id === "srv1" && path === "") return { entries: [entry("plugins", true)] };
        if (id === "srv1" && path === "plugins") return srv1PluginsPending;
        if (id === "srv2" && path === "") return { entries: [entry("plugins", true)] };
        return { entries: [] };
      },
    );

    const { rerender } = render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    // Expand "plugins" on srv1 — the fetch is issued but held pending.
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand plugins" }));
    });

    // An id prop change on a LIVE instance, not a remount — same as
    // ServerSections re-rendering FileBrowser with a new id.
    rerender(<FileTree id="srv2" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    // NOW the stale srv1 fetch resolves.
    await act(async () => {
      resolveSrv1Plugins({ entries: [entry("modsA-from-srv1", true)] });
    });

    // srv1's data must never leak into srv2's tree...
    expect(screen.queryByText("modsA-from-srv1")).toBeNull();
    // ...and the discarded write must not silently auto-expand srv2's OWN
    // "plugins" node either — nobody clicked it.
    expect(screen.getByRole("button", { name: "Expand plugins" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Collapse plugins" })).toBeNull();
  });

  // Review finding (Important, round 2): `inFlightRef.current` is REASSIGNED
  // to a brand-new Set whenever `id` changes (the effect above resets it so a
  // new server's expand of a same-named folder is never blocked by a stale
  // marker). loadNode's `finally` used to read `inFlightRef.current` FRESH
  // rather than the Set it actually added itself to — so a fetch still in
  // flight from the OLD id, resolving after the switch, deleted from
  // whatever Set is current AT THAT MOMENT: the NEW id's Set, potentially
  // erasing a legitimate in-flight marker the new id's OWN fetch just added
  // for the same (colliding) path.
  //
  // Reproducing the double-fetch this reopens by racing two raw clicks (the
  // way the Minor finding's own test does) turns out NOT to be possible in
  // this harness: React here commits a pending `nodes` write within a single
  // microtask of the click that issued it (confirmed by probing tick-by-tick
  // before writing this), which is faster than a second promise's multi-hop
  // resolution chain can ever land — so by the time any stale fetch could
  // resolve, toggle()'s OWN "already loading" check (the "belt-and-braces"
  // comment above) has already taken over independently of inFlightRef, and
  // masks the bug from that angle. That does not make the bug harmless — a
  // slower promise chain, a different React version, or a future edit that
  // drops the "loading" check would all reopen the window for real — so this
  // tests the mechanism the fix actually changes: which Set instance a
  // fetch's cleanup targets. `Set.prototype.add`/`delete` are spied to record
  // the literal Set object each call landed on; the srv1 "plugins" fetch's
  // cleanup must land on the Set it added itself to (captured before the id
  // switch), never on srv2's Set (current at cleanup time only because of
  // the reassignment) — which is exactly the failure the finding describes,
  // made observable without needing to win a timing race.
  it("cleans up a fetch's own in-flight marker from the Set it was added to, never from whatever inFlightRef.current points at when it resolves", async () => {
    const addCalls: { target: Set<string>; path: string }[] = [];
    const deleteCalls: { target: Set<string>; path: string }[] = [];
    const origAdd = Set.prototype.add;
    const origDelete = Set.prototype.delete;
    const addSpy = vi.spyOn(Set.prototype, "add").mockImplementation(function (this: Set<string>, v: string) {
      addCalls.push({ target: this, path: v });
      return origAdd.call(this, v);
    });
    const deleteSpy = vi.spyOn(Set.prototype, "delete").mockImplementation(function (this: Set<string>, v: string) {
      deleteCalls.push({ target: this, path: v });
      return origDelete.call(this, v);
    });

    try {
      let resolveSrv1Plugins!: (v: { entries?: ReturnType<typeof entry>[]; error?: string }) => void;
      const srv1PluginsPending = new Promise<{ entries?: ReturnType<typeof entry>[]; error?: string }>(res => {
        resolveSrv1Plugins = res;
      });

      (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
        async (id: string, path: string) => {
          if (id === "srv1" && path === "") return { entries: [entry("plugins", true)] };
          if (id === "srv1" && path === "plugins") return srv1PluginsPending;
          if (id === "srv2" && path === "") return { entries: [entry("plugins", true)] };
          return { entries: [] };
        },
      );

      const { rerender } = render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
      await act(async () => {});
      // srv1's root fetch added "" to its Set — that Set's identity IS Set_A.
      const setA = addCalls.find(c => c.path === "")!.target;

      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: "Expand plugins" }));
      });
      // Confirm srv1's "plugins" fetch added itself to that SAME Set_A.
      expect(addCalls.some(c => c.target === setA && c.path === "plugins")).toBe(true);

      // Live id change (ServerSections keeps the pane mounted) — resets
      // inFlightRef.current to a brand-new Set (Set_B). srv1's "plugins"
      // fetch is still unresolved.
      rerender(<FileTree id="srv2" selectedPath="" onSelectFolder={vi.fn()} />);
      await act(async () => {});
      // srv2's root fetch adds "" to the NEW Set — identify Set_B as the
      // Set that received a "" add and is NOT Set_A.
      const setB = addCalls.find(c => c.path === "" && c.target !== setA)!.target;
      expect(setB).not.toBe(setA);

      // NOW the stale srv1 "plugins" fetch resolves and runs its cleanup.
      await act(async () => {
        resolveSrv1Plugins({ entries: [entry("modsA-from-srv1", true)] });
      });

      const staleCleanup = deleteCalls.find(c => c.path === "plugins");
      expect(staleCleanup).toBeTruthy();
      // The fix: cleanup targets the Set the fetch actually added itself to.
      expect(staleCleanup!.target).toBe(setA);
      // The bug this replaces: cleanup targeting whatever Set is CURRENT —
      // srv2's own Set — even though srv2 never had a "plugins" fetch here.
      expect(staleCleanup!.target).not.toBe(setB);
    } finally {
      addSpy.mockRestore();
      deleteSpy.mockRestore();
    }
  });

  // Review finding (Important): a transient failure (network blip — the
  // exact case file-browser-listing-wrapper.test.tsx already models for the
  // main listing) must not poison a node forever. The only way out used to
  // be switching servers and back, which the Critical above makes actively
  // dangerous, or reloading the whole page.
  it("retries a node whose previous read failed, without needing a server switch", async () => {
    let attempt = 0;
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (_id: string, path: string) => {
        if (path === "") return { entries: [entry("broken", true)] };
        if (path === "broken") {
          attempt++;
          return attempt === 1 ? { error: "network blip" } : { entries: [entry("recovered", true)] };
        }
        return { entries: [] };
      },
    );

    render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand broken" }));
    });
    expect(screen.getByText(/could not read/i)).toBeTruthy();

    // The SAME toggle, clicked again — no collapse round trip staged first —
    // must retry, not just keep replaying the cached failure forever. Named
    // "Retry broken", NOT "Collapse broken": see the accessible-name test
    // below for why the control must never claim to collapse here.
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Retry broken" }));
    });

    expect(screen.queryByText(/could not read/i)).toBeNull();
    expect(screen.getByText("recovered")).toBeTruthy();
  });

  // Review finding (Important, round 2): an errored node's toggle never
  // collapses anything — every click re-runs loadNode (see toggle(), and the
  // retry test above) — so keeping the "Collapse X" accessible name on it
  // told a screen-reader user the click would collapse when it actually
  // retries a failed fetch. The name must match what the click does, and the
  // visible line under an errored node must say the retry lives on the
  // control above (a hover-only title is invisible on touch and to anyone
  // who hasn't already guessed the arrow does something unusual).
  it("names the error node's control by what it does (retry), not by expand/collapse", async () => {
    mockListing({
      "": { entries: [entry("broken", true)] },
      "broken": { error: "Could not list files" },
    });
    render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand broken" }));
    });

    // The control's accessible name says "Retry", never "Collapse" — a
    // "Collapse broken" query must find nothing once the node has errored.
    expect(screen.getByRole("button", { name: "Retry broken" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Collapse broken" })).toBeNull();

    // The retry affordance is visible text, not something that only shows up
    // on hover (a `title` attribute) — findable without a mouse.
    expect(screen.getByText(/could not read this folder.*retry/i)).toBeTruthy();
  });

  // Review finding (Minor): two clicks on the same never-expanded node
  // dispatched inside one render batch both read `nodes[path]` as "never
  // fetched" (React hasn't committed the first click's "loading" write yet),
  // so a check against committed state alone lets both fire a fetch.
  // Whole-branch review (Minor, M1): while a node's fetch is in flight, its
  // toggle keeps the "Collapse X" name (expanded is set true the instant the
  // fetch starts, before it resolves) and stays enabled — clicking it in that
  // window is a no-op (toggle()'s own `if (node.status === "loading") return`
  // guard), but neither the name nor the disabled state says so. Same class
  // as the round-2 "Collapse vs Retry" fix (error state), one state over
  // (loading state).
  it("names and disables the toggle while a node's fetch is in flight, instead of calling it Collapse", async () => {
    let resolvePlugins!: (v: { entries: ReturnType<typeof entry>[] }) => void;
    const pending = new Promise<{ entries: ReturnType<typeof entry>[] }>(res => { resolvePlugins = res; });
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (_id: string, path: string) => {
        if (path === "") return { entries: [entry("plugins", true)] };
        if (path === "plugins") return pending;
        return { entries: [] };
      },
    );
    render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand plugins" }));
    });

    const btn = screen.getByRole("button", { name: "Loading plugins" });
    expect(btn).toBeTruthy();
    expect((btn as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole("button", { name: "Collapse plugins" })).toBeNull();

    await act(async () => { resolvePlugins({ entries: [] }); });
  });

  // Whole-branch review round 4 (Important): the invalidate effect used to
  // drop a stale DESCENDANT's cache without refetching it, even though it
  // was expanded on screen — TreeRow's `expanded` is `node?.expanded ??
  // false`, so a dropped key renders COLLAPSED immediately, not "cached
  // until the owner collapses/re-expands it" as an earlier comment claimed.
  // Root's own prefix is "" (matches every cached key — see FileTree.tsx's
  // own comment on why), so this fired on ANY root-level invalidation,
  // silently wiping every open branch in the whole tree.
  it("refetches (not silently collapses) an expanded descendant when an ancestor path is invalidated", async () => {
    mockListing({
      "": { entries: [entry("logs", true)] },
      logs: { entries: [entry("archive", true)] },
      "logs/archive": { entries: [] },
    });
    const { rerender } = render(
      <FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} invalidate={{ path: "", token: 0 }} />,
    );
    await act(async () => {});

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand logs" }));
    });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Expand archive" }));
    });
    expect(screen.getByRole("button", { name: "Collapse archive" })).toBeTruthy();

    const callsBefore = (actions.listFilesAction as ReturnType<typeof vi.fn>).mock.calls.length;

    // A root-level mutation invalidates "" — prefix "" matches every cached
    // key, including both expanded descendants above.
    rerender(
      <FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} invalidate={{ path: "", token: 1 }} />,
    );
    await act(async () => {});

    // Both branches are still OPEN — not silently collapsed...
    expect(screen.getByRole("button", { name: "Collapse logs" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Collapse archive" })).toBeTruthy();
    expect(screen.getByText("archive")).toBeTruthy();
    // ...because each was actually REFETCHED: three more calls (root, logs,
    // logs/archive), not the one (root only) the old code fired.
    expect((actions.listFilesAction as ReturnType<typeof vi.fn>).mock.calls.length).toBe(callsBefore + 3);
  });

  it("does not double-fetch when two clicks on the same never-expanded node land in one render batch", async () => {
    mockListing({
      "": { entries: [entry("plugins", true)] },
      "plugins": { entries: [entry("sub", true)] },
    });
    render(<FileTree id="srv1" selectedPath="" onSelectFolder={vi.fn()} />);
    await act(async () => {});
    expect(actions.listFilesAction).toHaveBeenCalledTimes(1); // root only

    const btn = screen.getByRole("button", { name: "Expand plugins" });
    await act(async () => {
      fireEvent.click(btn);
      fireEvent.click(btn);
    });

    expect(actions.listFilesAction).toHaveBeenCalledTimes(2); // root + ONE plugins fetch
  });
});
