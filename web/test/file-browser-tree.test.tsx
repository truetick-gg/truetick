import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, within, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

// Keyed by folder path, same per-path-one-call shape file-tree.test.tsx
// already uses for FileTree's own listFilesAction calls — FileBrowser's main
// listing goes through the SAME action, so one mock covers both the tree's
// lazy-loaded nodes and the list's own navigation.
const LISTINGS: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
  "": {
    entries: [
      { name: "plugins", isDir: true, size: 0, modTime: 0 },
      { name: "server.properties", isDir: false, size: 7, modTime: 0 },
    ],
  },
  plugins: {
    entries: [{ name: "plugin.jar", isDir: false, size: 1, modTime: 0 }],
  },
};

vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async (_id: string, path: string) => LISTINGS[path] ?? { entries: [] }),
  readFileAction: vi.fn(async () => ({ content: "motd=hi" })),
  writeFileAction: vi.fn(async () => ({ ok: true })),
  deleteFileAction: vi.fn(async () => ({ ok: true })),
  renameFileAction: vi.fn(async () => ({ ok: true })),
  mkdirAction: vi.fn(async () => ({ ok: true })),
  copyFileAction: vi.fn(async () => ({ ok: true })),
  statPathAction: vi.fn(async () => ({ stat: { files: 0, dirs: 0, bytes: 0, truncated: false } })),
}));

import { FileBrowser } from "@/components/FileBrowser";
import { ConfirmProvider, PromptProvider } from "@/components/ui";
import * as actions from "@/app/actions";

function renderBrowser() {
  // PromptProvider is only needed by the I2 New-Folder regression test below
  // (useFileMutations' newFolder() reads usePrompt()) — every other test in
  // this file only exercises Confirm-backed flows, but nesting both here
  // (same order file-browser-name-guard.test.tsx already uses) keeps this
  // helper usable by any test added later without a silent no-op prompt.
  return render(<ConfirmProvider><PromptProvider><FileBrowser id="srv1" /></PromptProvider></ConfirmProvider>);
}

async function expand() {
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });
}

beforeEach(() => vi.clearAllMocks());

// vi.clearAllMocks() (above) only clears call history — it does NOT restore
// an implementation swapped in via .mockImplementation() inside a test (that
// needs mockReset/resetAllMocks, neither of which is used here). Two tests
// below (the I2 regression pair) install their own listFilesAction/
// deleteFileAction/mkdirAction bodies to script a mutation's effect on the
// listing; without restoring the module-mock's own default afterward, that
// override would silently leak into every test that runs after them in this
// file, including ones written long before this task that never touch these
// mocks themselves and rely entirely on the LISTINGS-based default above.
afterEach(() => {
  (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
    async (_id: string, path: string) => LISTINGS[path] ?? { entries: [] },
  );
  (actions.deleteFileAction as ReturnType<typeof vi.fn>).mockImplementation(async () => ({ ok: true }));
  (actions.mkdirAction as ReturnType<typeof vi.fn>).mockImplementation(async () => ({ ok: true }));
});

describe("FileBrowser + FileTree wiring (Expand only)", () => {
  it("does not render the folder tree in the inline pane", async () => {
    renderBrowser();
    await act(async () => {});
    expect(screen.queryByRole("list", { name: /folder tree/i })).toBeNull();
  });

  it("renders the folder tree only after switching to Expand", async () => {
    renderBrowser();
    await act(async () => {});
    expect(screen.queryByRole("list", { name: /folder tree/i })).toBeNull();

    await expand();
    const tree = screen.getByRole("list", { name: /folder tree/i });
    expect(tree).toBeTruthy();
    expect(within(tree).getByText("plugins")).toBeTruthy();
  });

  it("clicking a tree folder node changes the folder shown in the list", async () => {
    renderBrowser();
    await act(async () => {});
    await expand();

    // Still at root — the list shows "plugins" as a row, not its contents.
    expect(screen.queryByText("plugin.jar")).toBeNull();

    const tree = screen.getByRole("list", { name: /folder tree/i });
    await act(async () => {
      fireEvent.click(within(tree).getByRole("button", { name: "plugins" }));
    });

    // Navigation actually happened — the list now shows plugins' own entry.
    expect(screen.getByText("plugin.jar")).toBeTruthy();
  });

  // The load-bearing proof for this task: the tree click must go through the
  // SAME wrapped `load` every other navigation entry point uses (breadcrumbs,
  // FileList's onOpenDir), not the raw hook `load` — the wrapped version is
  // the only one that runs the discard-unsaved gate (hasUnsaved/
  // confirmDiscard) and closes the editor. If the tree were wired to
  // `listing.load` (or FileTree were handed `listing` itself) instead, this
  // prompt would never appear and the stale editor content would silently
  // survive the navigation — exactly Task 1's Critical, one call site over.
  it("asks before discarding unsaved edits when a tree node is clicked", async () => {
    renderBrowser();
    await act(async () => {});
    await expand();

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "dirty edit" } }); });

    const tree = screen.getByRole("list", { name: /folder tree/i });
    await act(async () => {
      fireEvent.click(within(tree).getByRole("button", { name: "plugins" }));
    });

    expect(screen.getByRole("heading", { name: "Discard unsaved changes?" })).toBeTruthy();

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Discard" })); });

    // The discard actually took effect: the editor closed AND the
    // navigation it was blocking went through.
    expect(screen.queryByLabelText(/Edit server\.properties/i)).toBeNull();
    expect(screen.getByText("plugin.jar")).toBeTruthy();
  });

  it("keeps the editor and its edits, and does not navigate, when the discard prompt is declined", async () => {
    renderBrowser();
    await act(async () => {});
    await expand();

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "dirty edit" } }); });

    const tree = screen.getByRole("list", { name: /folder tree/i });
    await act(async () => {
      fireEvent.click(within(tree).getByRole("button", { name: "plugins" }));
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    expect((screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement).value).toBe("dirty edit");
    expect(screen.queryByText("plugin.jar")).toBeNull();
  });

  // Whole-branch review (Important, I2): FileTree's `nodes` cache (its own
  // file, :73) is reset only by `[id]` — nothing invalidates it after a
  // mutation made through the LIST, 240px away. Deleting a folder from the
  // row menu left the tree still offering it as a live node; clicking it
  // navigated to a folder that no longer existed.
  it("drops a deleted folder from the tree once the row-menu delete completes", async () => {
    const listings: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
      "": {
        entries: [
          { name: "logs", isDir: true, size: 0, modTime: 0 },
          { name: "server.properties", isDir: false, size: 7, modTime: 0 },
        ],
      },
      logs: { entries: [] },
    };
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (_id: string, path: string) => listings[path] ?? { entries: [] },
    );
    (actions.deleteFileAction as ReturnType<typeof vi.fn>).mockImplementation(async () => {
      // The backend's own post-delete state — the row-menu delete's own
      // reload (reloadThenReport) picks this up for the LIST; the tree must
      // pick it up too, without a manual collapse/re-expand.
      listings[""] = { entries: [{ name: "server.properties", isDir: false, size: 7, modTime: 0 }] };
      return { ok: true };
    });

    renderBrowser();
    await act(async () => {});
    await expand();

    const tree = screen.getByRole("list", { name: /folder tree/i });
    expect(within(tree).getByRole("button", { name: "logs" })).toBeTruthy();

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Actions for logs" })); });
    await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Delete" })); });
    expect(screen.getByText(/Delete logs\?/i)).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Delete" })); });

    // The list no longer shows it...
    expect(screen.queryByText("logs/")).toBeNull();
    // ...and the tree, in the SAME render, must not still offer a folder
    // that navigating into would 404.
    expect(within(tree).queryByRole("button", { name: "logs" })).toBeNull();
  });

  // Same defect, the other direction: a folder created through the toolbar
  // (New Folder) must show up in the tree without the owner having to
  // collapse and re-expand its parent to force a refetch.
  it("shows a newly created folder in the tree without a manual collapse/re-expand", async () => {
    const listings: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
      "": {
        entries: [{ name: "server.properties", isDir: false, size: 7, modTime: 0 }],
      },
    };
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (_id: string, path: string) => listings[path] ?? { entries: [] },
    );
    (actions.mkdirAction as ReturnType<typeof vi.fn>).mockImplementation(async () => {
      listings[""] = {
        entries: [
          { name: "backups", isDir: true, size: 0, modTime: 0 },
          { name: "server.properties", isDir: false, size: 7, modTime: 0 },
        ],
      };
      return { ok: true };
    });

    renderBrowser();
    await act(async () => {});
    await expand();

    const tree = screen.getByRole("list", { name: /folder tree/i });
    expect(within(tree).queryByRole("button", { name: "backups" })).toBeNull();

    await act(async () => { fireEvent.click(screen.getByText("New Folder")); });
    await act(async () => {
      fireEvent.change(screen.getByLabelText("Folder name"), { target: { value: "backups" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });

    expect(within(tree).getByRole("button", { name: "backups" })).toBeTruthy();
  });

  // Whole-branch review round 3 (Important 2, blocking): the invalidation
  // signal used to bump ONLY on "ok" — but the mutation (the actual
  // deleteFileAction call below) already happened by the time
  // reloadThenReport runs at all. Declining the POST-delete discard prompt
  // (a dirty editor from an unrelated open file) makes the follow-up listing
  // reload come back "cancelled", not "ok" — under the old code that meant
  // the tree never heard about a deletion that had already taken effect on
  // the server, and stayed wrong even after a later successful reload (the
  // token never moves, so nothing tells the tree to drop its stale cache).
  it("drops a deleted folder from the tree even when the post-delete discard prompt is declined", async () => {
    const listings: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
      "": {
        entries: [
          { name: "logs", isDir: true, size: 0, modTime: 0 },
          { name: "server.properties", isDir: false, size: 7, modTime: 0 },
        ],
      },
      logs: { entries: [] },
    };
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (_id: string, path: string) => listings[path] ?? { entries: [] },
    );
    (actions.deleteFileAction as ReturnType<typeof vi.fn>).mockImplementation(async () => {
      // The backend already dropped it — same as the unconditional version
      // of this test above — regardless of how the LIST's own reload goes.
      listings[""] = { entries: [{ name: "server.properties", isDir: false, size: 7, modTime: 0 }] };
      return { ok: true };
    });

    renderBrowser();
    await act(async () => {});

    // Dirty an open file FIRST, so the delete's own follow-up reload hits
    // the discard gate.
    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "dirty edit" } }); });

    await expand();
    const tree = screen.getByRole("list", { name: /folder tree/i });
    expect(within(tree).getByRole("button", { name: "logs" })).toBeTruthy();

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Actions for logs" })); });
    await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Delete" })); });
    expect(screen.getByText(/Delete logs\?/i)).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Delete" })); });

    // The delete itself already went through...
    expect(actions.deleteFileAction).toHaveBeenCalledTimes(1);

    // ...but the follow-up reload (reloadThenReport -> load(path)) finds the
    // dirty editor and asks before refreshing the LIST. Decline it, keeping
    // the edits — the list stays stale on purpose, but the tree must not.
    expect(screen.getByRole("heading", { name: "Discard unsaved changes?" })).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    // The edits survived the decline...
    expect((screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement).value).toBe("dirty edit");
    // ...and the tree still must not go on offering a folder that no longer
    // exists, even though the LIST's own reload never happened.
    expect(within(tree).queryByRole("button", { name: "logs" })).toBeNull();
  });

  // Minor 7 (folded into Important 2's fix): invalidating a path used to
  // drop ONLY that exact key — a deleted-then-recreated folder's OWN cached
  // subtree (fetched while the OLD folder was expanded) never got dropped,
  // so the recreated (empty) folder inherited the old one's children the
  // instant its NAME reappeared in the parent's own refetched listing.
  it("does not show a deleted-then-recreated folder's old children", async () => {
    const listings: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
      "": {
        entries: [
          { name: "logs", isDir: true, size: 0, modTime: 0 },
          { name: "server.properties", isDir: false, size: 7, modTime: 0 },
        ],
      },
      logs: { entries: [{ name: "old-subfolder", isDir: true, size: 0, modTime: 0 }] },
    };
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (_id: string, path: string) => listings[path] ?? { entries: [] },
    );
    (actions.deleteFileAction as ReturnType<typeof vi.fn>).mockImplementation(async () => {
      listings[""] = { entries: [{ name: "server.properties", isDir: false, size: 7, modTime: 0 }] };
      delete listings["logs"];
      return { ok: true };
    });
    (actions.mkdirAction as ReturnType<typeof vi.fn>).mockImplementation(async () => {
      listings[""] = {
        entries: [
          { name: "logs", isDir: true, size: 0, modTime: 0 },
          { name: "server.properties", isDir: false, size: 7, modTime: 0 },
        ],
      };
      // The RECREATED logs is genuinely empty — nothing on disk under it.
      listings["logs"] = { entries: [] };
      return { ok: true };
    });

    renderBrowser();
    await act(async () => {});
    await expand();

    const tree = screen.getByRole("list", { name: /folder tree/i });
    // Cache logs' children BEFORE deleting it.
    await act(async () => { fireEvent.click(within(tree).getByRole("button", { name: "Expand logs" })); });
    expect(within(tree).getByText("old-subfolder")).toBeTruthy();

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Actions for logs" })); });
    await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Delete" })); });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Delete" })); });
    expect(within(tree).queryByRole("button", { name: "logs" })).toBeNull();

    // Recreate an EMPTY "logs" — the tree must not resurrect the old
    // subtree just because the name reappeared in the parent listing.
    await act(async () => { fireEvent.click(screen.getByText("New Folder")); });
    await act(async () => {
      fireEvent.change(screen.getByLabelText("Folder name"), { target: { value: "logs" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });

    expect(within(tree).getByRole("button", { name: "logs" })).toBeTruthy();
    expect(within(tree).queryByText("old-subfolder")).toBeNull();
  });

  it("keeps the open file and its unsaved edits when the tree is not touched, across Expand toggling", async () => {
    // Sanity companion to file-browser-expand.test.tsx's own pin for this —
    // asserting the tree's addition didn't turn Expand into a remount for
    // the case that test doesn't cover (tree present in the DOM at all).
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "still here" } }); });

    await expand();
    expect(screen.getByRole("list", { name: /folder tree/i })).toBeTruthy();
    expect((screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement).value).toBe("still here");
  });
});
