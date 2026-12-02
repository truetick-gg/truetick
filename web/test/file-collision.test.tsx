import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({
    entries: [
      { name: "server.properties", isDir: false, size: 120, modTime: 0 },
      // A second FILE — the collision target for the file-onto-file
      // confirm/replace tests below. "plugins" (a directory) used to fill
      // that role; a review (S2b-2b Task 2, 2026-08-13) found that renaming
      // or copying onto a directory is a collision the backend refuses
      // outright (internal/files.Copy/Rename each have their own pre-flight
      // check now) and used to silently delete the pre-existing directory
      // on the way out — so a directory now belongs in the REFUSED tests,
      // not the confirmed ones.
      { name: "old-config.txt", isDir: false, size: 40, modTime: 0 },
      { name: "plugins", isDir: true, size: 0, modTime: 0 },
    ],
  })),
  readFileAction: vi.fn(async () => ({ content: "" })),
  // writeFileAction is Save's own call (FileEditor.tsx), unchanged by this
  // task. "New File" below calls createFileAction (S2b-2c Task 3,
  // CreateFile's exclusive-create wrapper) instead.
  writeFileAction: vi.fn(async () => ({ ok: true })),
  createFileAction: vi.fn(async () => ({ ok: true })),
  deleteFileAction: vi.fn(async () => ({ ok: true })),
  renameFileAction: vi.fn(async () => ({ ok: true })),
  mkdirAction: vi.fn(async () => ({ ok: true })),
  copyFileAction: vi.fn(async () => ({ ok: true })),
}));

import { FileBrowser } from "@/components/FileBrowser";
import { ConfirmProvider, PromptProvider } from "@/components/ui";
import * as actions from "@/app/actions";

// The defect this file closes: "New File"/"New Folder" happily accepted a
// name that already existed, and the backend's write/mkdir OVERWRITES in
// place — so typing "server.properties" into New File truncated the real
// server.properties, and the panel then printed "Created server.properties",
// a false statement about what had just happened. The panel's own upload
// path already asks "Overwrite X?" before replacing a file (FileBrowser's
// uploadFiles); these four name inputs never got the same rule. This task
// gives New File/New Folder a REFUSAL (not a confirm — that's rename/copy,
// Task 2) live as the owner types, the same way entryNameError already gates
// a path-shaped name.
function renderBrowser() {
  return render(
    <ConfirmProvider>
      <PromptProvider>
        <FileBrowser id="srv1" />
      </PromptProvider>
    </ConfirmProvider>,
  );
}

function promptField(label: string) {
  return screen.getByLabelText(label) as HTMLInputElement;
}

// Rename/Copy live behind the row's "⋯" menu (FileRowMenu), not a toolbar
// button — same helper as file-browser-name-guard.test.tsx.
async function openRowMenu(itemLabel: string, fileLabel = "server.properties") {
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: `Actions for ${fileLabel}` }));
  });
  await act(async () => {
    fireEvent.click(screen.getByRole("menuitem", { name: itemLabel }));
  });
}

beforeEach(() => {
  vi.clearAllMocks();
});

describe("FileBrowser name-collision guard", () => {
  it("refuses to create a file over an existing entry, before it can be confirmed", async () => {
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "server.properties" } });
    });
    const createBtn = screen.getByRole("button", { name: "Create" });
    expect(createBtn).toBeDisabled();
    expect(screen.getByText(/A file or folder named "server\.properties" already exists here\./)).toBeTruthy();
    fireEvent.click(createBtn);
    expect(actions.createFileAction).not.toHaveBeenCalled();
  });

  it("refuses a folder name that collides with an existing FILE, and vice versa", async () => {
    renderBrowser();
    await act(async () => {});

    // mkdir over an existing FILE.
    await act(async () => { fireEvent.click(screen.getByText("New Folder")); });
    await act(async () => {
      fireEvent.change(promptField("Folder name"), { target: { value: "server.properties" } });
    });
    const mkdirBtn = screen.getByRole("button", { name: "Create" });
    expect(mkdirBtn).toBeDisabled();
    expect(screen.getByText(/A file or folder named "server\.properties" already exists here\./)).toBeTruthy();
    fireEvent.click(mkdirBtn);
    expect(actions.mkdirAction).not.toHaveBeenCalled();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    // write a FILE over an existing folder.
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "plugins" } });
    });
    const writeBtn = screen.getByRole("button", { name: "Create" });
    expect(writeBtn).toBeDisabled();
    expect(screen.getByText(/A file or folder named "plugins" already exists here\./)).toBeTruthy();
    fireEvent.click(writeBtn);
    expect(actions.createFileAction).not.toHaveBeenCalled();
  });

  // The collision check is ADDED to entryNameError, not swapped in for it —
  // the firsmp regression (a pasted Skript body becoming a directory tree)
  // must keep its own message, not get silently replaced by the collision
  // wording just because both validators happen to run on the same value.
  it("still refuses a path-shaped name, with the path reason and not the collision reason", async () => {
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "scripts/evil.sk" } });
    });
    const createBtn = screen.getByRole("button", { name: "Create" });
    expect(createBtn).toBeDisabled();
    expect(screen.getByText(/can't contain \/ or \\/)).toBeTruthy();
    expect(screen.queryByText(/already exists here/)).toBeNull();
    fireEvent.click(createBtn);
    expect(actions.createFileAction).not.toHaveBeenCalled();
  });

  // Taken-ness has to come from the FULL listing (`entries`), not from
  // whatever the filter currently shows — a filter hides rows, it does not
  // free up the name. Building the set from the visible list would recreate
  // the exact defect this task closes, just gated behind an active filter.
  it("does not treat the filter as reality: a name hidden by the active filter still collides", async () => {
    renderBrowser();
    await act(async () => {});
    // Filter down to "plugins" — server.properties drops out of view.
    fireEvent.change(screen.getByPlaceholderText(/filter this folder/i), { target: { value: "plugins" } });
    expect(screen.queryByText("server.properties")).toBeNull();

    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "server.properties" } });
    });
    const createBtn = screen.getByRole("button", { name: "Create" });
    expect(createBtn).toBeDisabled();
    expect(screen.getByText(/A file or folder named "server\.properties" already exists here\./)).toBeTruthy();
    fireEvent.click(createBtn);
    expect(actions.createFileAction).not.toHaveBeenCalled();
  });

  // The brief's own point (S2b-2c Task 3): the live guard above refuses
  // from a LISTING SNAPSHOT — this test is the case that snapshot cannot
  // see at all. "new-server-file.txt" is free per the mounted listing (not
  // in the fixture at the top of this file), so the "New File" button is
  // never disabled and the prompt submits straight through — but the
  // backend's CreateFile still 409s (a race, a stale listing, or a second
  // tab that created it a moment ago). This must surface the server's own
  // destinationExistsText, not writeFileAction's flat "Could not save" (the
  // catch-all a plain WriteFile-backed create would have produced) — the
  // whole reason CreateFile exists as a distinct RPC from WriteFile.
  // What this test mechanically demonstrates: a name the live guard's snapshot
  // never contained, plus a 409 from the action. It does NOT simulate a race —
  // nothing here interleaves two writers. That distinction matters because the
  // component cannot tell the two apart (it only checks membership in
  // takenNames), so this exercises the real path a race would take, but the
  // evidence is "the second layer answers", not "a race was reproduced".
  it("surfaces the server's own collision message for a name the live guard's snapshot never had", async () => {
    (actions.createFileAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: "a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry.",
    });
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "new-server-file.txt" } });
    });
    const createBtn = screen.getByRole("button", { name: "Create" });
    expect(createBtn).not.toBeDisabled(); // the live guard saw nothing wrong
    await act(async () => { fireEvent.click(createBtn); });

    expect(actions.createFileAction).toHaveBeenCalledWith("srv1", "new-server-file.txt", "");
    expect(screen.getByText(/a file or folder is already occupying this path — nothing was changed/)).toBeTruthy();
    expect(screen.queryByText(/could not save/i)).toBeNull();
  });

  // Re-review Important 2: the test above proves the 409's MESSAGE reaches
  // the owner, but not that silentReload (FileBrowser.tsx, whole-branch
  // review I4) actually did anything — every prior assertion on it was
  // `expect(args.silentReload).toHaveBeenCalled()` against a `vi.fn()`
  // mock, which a no-op body satisfies just as well as a real one. This
  // renders the REAL FileBrowser with a mocked listFilesAction that changes
  // its answer between calls (simulating the same race the 409 above
  // represents: a second writer created "new-server-file.txt" between the
  // live guard's snapshot and the server call), so a no-op silentReload
  // fails it two different ways — the row never appears, and the retry's
  // live guard stays silent because takenNames is still the stale snapshot.
  it("silentReload actually refreshes the listing after a 409, re-arming the live guard for a retry", async () => {
    (actions.createFileAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: "a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry.",
    });
    const listFilesAction = actions.listFilesAction as ReturnType<typeof vi.fn>;
    // 1st call: the initial mount's load(""), the original fixture (no
    // "new-server-file.txt" yet — that's what lets the live guard through).
    listFilesAction.mockResolvedValueOnce({
      entries: [
        { name: "server.properties", isDir: false, size: 120, modTime: 0 },
        { name: "old-config.txt", isDir: false, size: 40, modTime: 0 },
        { name: "plugins", isDir: true, size: 0, modTime: 0 },
      ],
    });
    // 2nd call: silentReload's own fetch, after the 409 — the colliding
    // entry is now present, exactly what a real reload would see.
    listFilesAction.mockResolvedValueOnce({
      entries: [
        { name: "server.properties", isDir: false, size: 120, modTime: 0 },
        { name: "old-config.txt", isDir: false, size: 40, modTime: 0 },
        { name: "plugins", isDir: true, size: 0, modTime: 0 },
        { name: "new-server-file.txt", isDir: false, size: 5, modTime: 0 },
      ],
    });

    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "new-server-file.txt" } });
    });
    const createBtn = screen.getByRole("button", { name: "Create" });
    expect(createBtn).not.toBeDisabled(); // the live guard's stale snapshot saw nothing wrong
    await act(async () => { fireEvent.click(createBtn); });

    // The row silentReload fetched is actually on screen — not just "some
    // reload function was invoked".
    expect(await screen.findByText("new-server-file.txt")).toBeTruthy();

    // Reopening New File with the SAME name must now be refused LIVE — the
    // entire point of reloading before reporting. A no-op silentReload
    // leaves takenNames stale, the guard stays silent, and the retry would
    // hit the identical 409 wall.
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "new-server-file.txt" } });
    });
    expect(screen.getByRole("button", { name: "Create" })).toBeDisabled();
    expect(screen.getByText(/A file or folder named "new-server-file\.txt" already exists here\./)).toBeTruthy();
  });

  // Re-review Minor 3: silentReload's OWN fetch can reject at the transport
  // level even though listFilesAction already catches its own errors
  // internally — an uncaught rejection there would throw straight out of
  // `await silentReload(); setMsg(r.error)` (every failure branch in
  // useFileMutations.ts runs them in that order), so the owner would see
  // NOTHING instead of the create's own, more specific 409 message.
  it("silentReload's own transport failure does not swallow the mutation's error message", async () => {
    (actions.createFileAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: "a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry.",
    });
    const listFilesAction = actions.listFilesAction as ReturnType<typeof vi.fn>;
    listFilesAction.mockResolvedValueOnce({
      entries: [
        { name: "server.properties", isDir: false, size: 120, modTime: 0 },
        { name: "old-config.txt", isDir: false, size: 40, modTime: 0 },
        { name: "plugins", isDir: true, size: 0, modTime: 0 },
      ],
    });
    // silentReload's own fetch rejects outright — not the honest {error}
    // shape listFilesAction normally returns.
    listFilesAction.mockRejectedValueOnce(new Error("network blip"));

    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "new-server-file.txt" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });

    expect(screen.getByText(/a file or folder is already occupying this path — nothing was changed/)).toBeTruthy();
  });

  // Re-review Minor 4: silentReload is async, and folder navigation
  // (FileList's row-open button, and breadcrumbs) is NOT gated by
  // mutationBusy — an owner can click into a different folder while a
  // failed mutation's silentReload fetch (for the OLD folder) is still in
  // flight. Without a path check, that stale fetch resolving later would
  // overwrite `entries` with the OLD folder's rows out from under the NEW
  // breadcrumb.
  it("silentReload does not paint the wrong folder if the owner navigates away while it is in flight", async () => {
    (actions.createFileAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: "a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry.",
    });
    const listFilesAction = actions.listFilesAction as ReturnType<typeof vi.fn>;

    // 1st call: initial mount, the root folder.
    listFilesAction.mockResolvedValueOnce({
      entries: [
        { name: "server.properties", isDir: false, size: 120, modTime: 0 },
        { name: "old-config.txt", isDir: false, size: 40, modTime: 0 },
        { name: "plugins", isDir: true, size: 0, modTime: 0 },
      ],
    });

    // 2nd call: silentReload's own fetch for the ROOT folder — deliberately
    // left pending so the test can navigate away before it resolves.
    let resolveStaleReload!: (v: { entries: unknown[] }) => void;
    const staleReload = new Promise<{ entries: unknown[] }>(res => { resolveStaleReload = res; });
    listFilesAction.mockImplementationOnce(() => staleReload);

    // 3rd call: the navigation into "plugins/" — resolves promptly.
    listFilesAction.mockResolvedValueOnce({
      entries: [{ name: "plugin1.jar", isDir: false, size: 999, modTime: 0 }],
    });

    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "race.txt" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });
    // silentReload's fetch for "" is now in flight, unresolved.

    // Navigate into "plugins/" while that stale fetch is still pending.
    await act(async () => { fireEvent.click(screen.getByText("plugins/")); });
    expect(await screen.findByText("plugin1.jar")).toBeTruthy();

    // NOW resolve the stale root-folder fetch, with a listing that would be
    // visibly wrong if painted over the current view.
    await act(async () => {
      resolveStaleReload({
        entries: [
          { name: "server.properties", isDir: false, size: 120, modTime: 0 },
          { name: "old-config.txt", isDir: false, size: 40, modTime: 0 },
          { name: "plugins", isDir: true, size: 0, modTime: 0 },
          { name: "race.txt", isDir: false, size: 0, modTime: 0 },
        ],
      });
    });

    // The stale fetch must not have overwritten the "plugins" folder view
    // with root's rows.
    expect(screen.getByText("plugin1.jar")).toBeTruthy();
    expect(screen.queryByText("race.txt")).toBeNull();
    expect(screen.queryByText("old-config.txt")).toBeNull();
  });
});

// Task 2: rename/copy replacing an existing entry is not wrong the way New
// File/New Folder overwriting one is — a refusal here would block a legitimate
// "replace this with a copy/rename of that" — but it must be NAMED, not
// silent. The backend already lets it happen for a FILE replacing a FILE
// (root.Rename replaces; Copy's copyRoot opens the destination O_TRUNC,
// which truncates it in place) and the panel's own upload path already asks
// "Overwrite X?" before replacing a file (FileBrowser.tsx's uploadFiles) —
// this reuses that pattern rather than inventing a new one.
//
// A directory on EITHER side is a different story (review finding, S2b-2b
// Task 2, 2026-08-13): both Copy and Rename refuse this shape up front now
// (a Stat-based pre-check, before attempting anything) — Copy used to
// attempt it and silently delete the pre-existing destination on its way
// out instead. Those collisions are covered separately below, under
// "FileBrowser rename/copy onto a directory".
describe("FileBrowser rename/copy onto an existing name", () => {
  it("asks before a rename replaces an existing entry, and does nothing on cancel", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Rename");
    await act(async () => {
      fireEvent.change(promptField("Rename to"), { target: { value: "old-config.txt" } });
    });
    // entryNameError/dirCollisionError together gate this field —
    // "old-config.txt" is a FILE colliding with a FILE, the one collision
    // shape the backend can resolve, so the Rename button is not disabled.
    const renameBtn = screen.getByRole("button", { name: "Rename" });
    expect(renameBtn).not.toBeDisabled();
    await act(async () => { fireEvent.click(renameBtn); });

    expect(screen.getByRole("heading", { name: "Overwrite old-config.txt?" })).toBeTruthy();
    expect(actions.renameFileAction).not.toHaveBeenCalled();

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    expect(actions.renameFileAction).not.toHaveBeenCalled();
    // The listing was never touched by this — only the initial mount load ran.
    expect(actions.listFilesAction).toHaveBeenCalledTimes(1);
  });

  it("says what it replaced, not just what it created", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Rename");
    await act(async () => {
      fireEvent.change(promptField("Rename to"), { target: { value: "old-config.txt" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Rename" })); });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Overwrite" })); });

    expect(actions.renameFileAction).toHaveBeenCalledWith("srv1", "server.properties", "old-config.txt");
    // Not "Renamed to old-config.txt" — that would claim a plain rename over
    // a name that, a moment before, belonged to a different, now-gone file.
    expect(screen.getByText(/Replaced old-config\.txt/)).toBeTruthy();
    expect(screen.queryByText(/Renamed to old-config\.txt/)).toBeNull();
  });

  it("asks before a copy overwrites, matching the wording upload already uses", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Copy");
    await act(async () => {
      fireEvent.change(promptField("Copy to"), { target: { value: "old-config.txt" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Copy" })); });

    // Same pattern uploadFiles already uses for its own "Overwrite X?" confirm
    // (FileBrowser.tsx's uploadFiles) — title shape, danger tone, and confirm
    // label, not a dialog invented fresh for this pair of inputs.
    const heading = screen.getByRole("heading", { name: "Overwrite old-config.txt?" });
    expect(heading).toBeTruthy();
    expect((heading as HTMLElement).style.color).toBe("var(--bad)");
    expect(actions.copyFileAction).not.toHaveBeenCalled();

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Overwrite" })); });

    expect(actions.copyFileAction).toHaveBeenCalledWith("srv1", "server.properties", "old-config.txt");
    expect(screen.getByText(/Replaced old-config\.txt/)).toBeTruthy();
    expect(screen.queryByText(/Copied to old-config\.txt/)).toBeNull();
  });

  it("does not ask when the destination is free", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Rename");
    await act(async () => {
      fireEvent.change(promptField("Rename to"), { target: { value: "new-name.properties" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Rename" })); });

    // Straight through — no overwrite confirm to click through, because a
    // confirm that fires every time trains the owner to click past it, and
    // then the one that mattered gets clicked past too.
    expect(screen.queryByRole("heading", { name: /^Overwrite/ })).toBeNull();
    expect(actions.renameFileAction).toHaveBeenCalledWith("srv1", "server.properties", "new-name.properties");
    expect(screen.getByText(/Renamed to new-name\.properties/)).toBeTruthy();
  });

  // The discard-guard (about the SOURCE file) and the overwrite-confirm
  // (about the DESTINATION) are two separate questions that can both fire in
  // one rename() call. Agreeing to "Discard unsaved changes?" is only
  // permission to PROCEED — rename()'s editorRef.current?.close() call sits
  // inside `if (r.ok)`, after renameFileAction has actually succeeded — so
  // cancelling the SECOND question must leave the edits exactly where they
  // were, even though the owner already agreed to lose them. Nothing pinned
  // this down before; a future change moving close() earlier would silently
  // start losing edits on a cancelled overwrite.
  it("cancelling the overwrite confirm after agreeing to discard leaves the editor's edits intact", async () => {
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited content" } }); });

    await openRowMenu("Rename");
    // The discard-confirm (source) must appear first.
    expect(screen.getByText(/Renaming this file will lose them/)).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Discard" })); });

    // Now the rename prompt — type a name colliding with an existing FILE.
    await act(async () => {
      fireEvent.change(promptField("Rename to"), { target: { value: "old-config.txt" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Rename" })); });

    // The overwrite-confirm (destination) appears second.
    expect(screen.getByRole("heading", { name: "Overwrite old-config.txt?" })).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    expect(actions.renameFileAction).not.toHaveBeenCalled();
    // Nothing was actually discarded: close() only runs after a SUCCESSFUL
    // rename, and this rename never happened.
    expect((screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement).value).toBe("edited content");
  });

  // The test above cancels the SECOND question, so renameFileAction is never
  // called at all — it does not reach the boundary this one targets: what
  // happens when the action IS called and FAILS. rename()'s
  // editorRef.current?.close() sits inside `if (r.ok)`, so a failed rename
  // must leave the editor open with its edits intact, the same as a
  // cancelled one — closing it here would discard unsaved edits AND tell the
  // owner the rename failed in the same breath. Uses a FREE destination so
  // no overwrite-confirm is in the way — this is about the action's own
  // result, not the destination-collision guard.
  it("a FAILED rename must not close the editor or discard its edits", async () => {
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited content" } }); });

    await openRowMenu("Rename");
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Discard" })); });

    await act(async () => {
      fireEvent.change(promptField("Rename to"), { target: { value: "renamed.properties" } });
    });
    (actions.renameFileAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ ok: false, error: "disk error" });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Rename" })); });

    // No overwrite confirm was in the way — "renamed.properties" collides
    // with nothing — so the action ran and this is its own failure, not a
    // cancel.
    expect(actions.renameFileAction).toHaveBeenCalledWith("srv1", "server.properties", "renamed.properties");
    expect(screen.getByText("disk error")).toBeTruthy();
    // The editor must still be open, with the edits still in it.
    expect((screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement).value).toBe("edited content");
  });

  // Whole-branch re-review, Important A: closing the editor and then
  // synchronously asking load() "is the editor dirty?" is not actually two
  // sequential facts — FileEditor.close() only SCHEDULES setOpen(null), and
  // isDirty()'s closure is rebuilt on the NEXT render, which has not
  // happened yet by the time load() (inside reloadThenReport, called
  // synchronously after close() in the same promise continuation — no
  // `await` sits between them) reads it. Only an integration test through
  // the REAL FileEditor + REAL load() can see this: a hook-level test with
  // a mocked editorRef (constant isDirty()) or a mocked reloadThenReport
  // (bypassing the real load()) never brings the two halves together.
  //
  // Scenario: server.properties is open and dirty. A copy of old-config.txt
  // replaces it — "Overwrite server.properties? … it's currently open with
  // unsaved edits, which will be discarded" already told the owner what is
  // about to happen, and they agreed. If close() -> isDirty() is stale, a
  // SECOND "Discard unsaved changes?" fires for a file that is already
  // closed — contradicting the first dialog and, if the owner clicks
  // Cancel to (uselessly) protect edits that are already gone, silently
  // skipping the reload after a real destructive replace.
  it("a copy that replaces the open+dirty destination does not trigger a second, contradictory 'Discard unsaved changes?' prompt", async () => {
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited content" } }); });

    // Copy old-config.txt ONTO the open, dirty server.properties.
    await openRowMenu("Copy", "old-config.txt");
    await act(async () => {
      fireEvent.change(promptField("Copy to"), { target: { value: "server.properties" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Copy" })); });

    const overwriteHeading = screen.getByRole("heading", { name: "Overwrite server.properties?" });
    expect(overwriteHeading).toBeTruthy();
    // The Overwrite dialog already named the consequence (Important 2) —
    // agreeing to it is the owner's ONE answer about their unsaved edits.
    expect(screen.getByText(/unsaved edits/i)).toBeTruthy();

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Overwrite" })); });

    expect(actions.copyFileAction).toHaveBeenCalledWith("srv1", "old-config.txt", "server.properties");
    // No second dialog: the editor was closed by rename()/copy() itself
    // before reloadThenReport ever asked load() whether it's dirty.
    expect(screen.queryByRole("heading", { name: "Discard unsaved changes?" })).toBeNull();
    // The reload actually ran to completion (not blocked behind a second
    // confirm nobody answered): one call on mount, one from the reload.
    expect(actions.listFilesAction).toHaveBeenCalledTimes(2);
    expect(screen.getByText(/Replaced server\.properties/)).toBeTruthy();
    expect(screen.queryByText(/was not refreshed/)).toBeNull();
  });
});

// The other half of the review finding: a directory on EITHER side of the
// collision is refused LIVE, in the prompt — the same shape New File/New
// Folder refuse (Task 1) — rather than opening an "Overwrite?" confirm that
// promises a replacement the backend cannot actually perform. Backing this
// up server-side, internal/files.Copy refuses the same shape up front too
// (a Stat-based pre-check, before ever attempting the copy) — it used to
// attempt it and silently delete the pre-existing destination on the way
// out instead (fixed alongside this; a later review round also closed a
// narrower race window in that same pre-check, see files_test.go's
// TestCopyRootIgnoresStaleToExisted* — irrelevant to these tests, which
// exercise the LIVE client-side refusal, not the backend at all).
describe("FileBrowser rename/copy onto a directory", () => {
  // Round-2 review finding: both prompts pass `initial: name` (the SOURCE's
  // own name), and Prompt.tsx validates that value on every render,
  // including the first — before the owner has typed anything. The source's
  // own name is always present in takenNames (it's the row being
  // renamed/copied), and for a folder sourceIsDir is true, so without an
  // exemption for "value equals the source's own name", opening Rename or
  // Copy on ANY folder showed the refusal immediately, for a value that was
  // never a collision — "plugins" was never going to replace "plugins".
  // None of the tests below caught this: every one of them changes the
  // field before ever looking at the button, so the dialog's OPEN state —
  // before a single keystroke — went uninspected.
  it("opens the Rename dialog on a folder with the button enabled and no error, before any typing", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Rename", "plugins");
    const renameBtn = screen.getByRole("button", { name: "Rename" });
    expect(renameBtn).not.toBeDisabled();
    expect(screen.queryByText(/a folder is on one side of this name/)).toBeNull();
  });

  it("opens the Copy dialog on a folder with the button enabled and no error, before any typing", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Copy", "plugins");
    const copyBtn = screen.getByRole("button", { name: "Copy" });
    expect(copyBtn).not.toBeDisabled();
    expect(screen.queryByText(/a folder is on one side of this name/)).toBeNull();
  });

  it("refuses live to rename a file onto an existing folder — never opens an overwrite confirm", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Rename");
    await act(async () => {
      fireEvent.change(promptField("Rename to"), { target: { value: "plugins" } });
    });
    const renameBtn = screen.getByRole("button", { name: "Rename" });
    expect(renameBtn).toBeDisabled();
    expect(screen.getByText(/a folder is on one side of this name/)).toBeTruthy();
    fireEvent.click(renameBtn);
    expect(actions.renameFileAction).not.toHaveBeenCalled();
    expect(screen.queryByRole("heading", { name: /^Overwrite/ })).toBeNull();
  });

  it("refuses live to copy a file onto an existing folder — never opens an overwrite confirm", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Copy");
    await act(async () => {
      fireEvent.change(promptField("Copy to"), { target: { value: "plugins" } });
    });
    const copyBtn = screen.getByRole("button", { name: "Copy" });
    expect(copyBtn).toBeDisabled();
    expect(screen.getByText(/a folder is on one side of this name/)).toBeTruthy();
    fireEvent.click(copyBtn);
    expect(actions.copyFileAction).not.toHaveBeenCalled();
    expect(screen.queryByRole("heading", { name: /^Overwrite/ })).toBeNull();
  });

  // The mirror shape: the SOURCE is the folder, and the destination name
  // happens to belong to an existing FILE. Refused for the same reason —
  // dirCollisionError checks sourceIsDir, not just the destination's kind.
  it("refuses live to rename a folder onto an existing file", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Rename", "plugins");
    await act(async () => {
      fireEvent.change(promptField("Rename to"), { target: { value: "server.properties" } });
    });
    const renameBtn = screen.getByRole("button", { name: "Rename" });
    expect(renameBtn).toBeDisabled();
    expect(screen.getByText(/a folder is on one side of this name/)).toBeTruthy();
    fireEvent.click(renameBtn);
    expect(actions.renameFileAction).not.toHaveBeenCalled();
    expect(screen.queryByRole("heading", { name: /^Overwrite/ })).toBeNull();
  });

  it("refuses live to copy a folder onto an existing file", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Copy", "plugins");
    await act(async () => {
      fireEvent.change(promptField("Copy to"), { target: { value: "server.properties" } });
    });
    const copyBtn = screen.getByRole("button", { name: "Copy" });
    expect(copyBtn).toBeDisabled();
    expect(screen.getByText(/a folder is on one side of this name/)).toBeTruthy();
    fireEvent.click(copyBtn);
    expect(actions.copyFileAction).not.toHaveBeenCalled();
    expect(screen.queryByRole("heading", { name: /^Overwrite/ })).toBeNull();
  });
});
