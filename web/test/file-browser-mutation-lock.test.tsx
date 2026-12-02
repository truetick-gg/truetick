import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

// Three rows is enough to prove the lock is GLOBAL, not scoped to the row
// being deleted: "notes" is the one being deleted, "logs" and
// "server.properties" are innocent bystanders whose own ⋯ menu must be
// unreachable too — that second row's menu is exactly how the race in the
// task brief starts (open a DIFFERENT row's ⋯ menu, start a Rename, while a
// delete the owner already confirmed is still in flight with no modal on
// screen).
vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({
    entries: [
      { name: "notes", isDir: true, size: 0, modTime: 0 },
      { name: "logs", isDir: true, size: 0, modTime: 0 },
      { name: "server.properties", isDir: false, size: 7, modTime: 0 },
    ],
  })),
  readFileAction: vi.fn(async () => ({ content: "" })),
  writeFileAction: vi.fn(async () => ({ ok: true })),
  deleteFileAction: vi.fn(async () => ({ ok: true })),
  renameFileAction: vi.fn(async () => ({ ok: true })),
  mkdirAction: vi.fn(async () => ({ ok: true })),
  copyFileAction: vi.fn(async () => ({ ok: true })),
  statPathAction: vi.fn(async () => ({ stat: { files: 1, dirs: 0, bytes: 10, truncated: false } })),
}));

import { FileBrowser } from "@/components/FileBrowser";
import { ConfirmProvider, PromptProvider } from "@/components/ui";
import * as actions from "@/app/actions";

function renderBrowser() {
  return render(
    <ConfirmProvider>
      <PromptProvider>
        <FileBrowser id="srv1" />
      </PromptProvider>
    </ConfirmProvider>,
  );
}

function newFileBtn() {
  return screen.getByRole("button", { name: "New File" }) as HTMLButtonElement;
}
function newFolderBtn() {
  return screen.getByRole("button", { name: "New Folder" }) as HTMLButtonElement;
}
function rowMenuBtn(name: string) {
  return screen.getByRole("button", { name: new RegExp(`actions for ${name}`, "i") }) as HTMLButtonElement;
}

async function openDeleteFor(name: string) {
  await act(async () => { fireEvent.click(rowMenuBtn(name)); });
  await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Delete" })); });
}

beforeEach(() => vi.clearAllMocks());

describe("FileBrowser mutation lock (second mutation cannot start mid-operation)", () => {
  it("locks New File, New Folder, and every row's ⋯ menu for the whole span of a folder delete — measuring AND the confirm dialog — and unlocks once cancelled", async () => {
    let resolveStat!: (v: { stat: { files: number; dirs: number; bytes: number; truncated: boolean } }) => void;
    (actions.statPathAction as any).mockImplementationOnce(
      () => new Promise(res => { resolveStat = res; }),
    );
    renderBrowser();
    await act(async () => {});

    // Baseline: nothing is locked before any mutation starts.
    expect(newFileBtn().disabled).toBe(false);
    expect(newFolderBtn().disabled).toBe(false);
    expect(rowMenuBtn("logs").disabled).toBe(false);

    await act(async () => { fireEvent.click(rowMenuBtn("notes")); });
    act(() => { fireEvent.click(screen.getByRole("menuitem", { name: "Delete" })); });

    // Mid-measurement: statPathAction has not resolved, no modal is on
    // screen yet. This is the exact gap the brief describes.
    expect(screen.getByText(/measuring/i)).toBeTruthy();
    expect(newFileBtn().disabled).toBe(true);
    expect(newFolderBtn().disabled).toBe(true);
    expect(rowMenuBtn("logs").disabled).toBe(true);
    expect(rowMenuBtn("server.properties").disabled).toBe(true);
    // A click on a disabled trigger dispatches nothing — the menu must not
    // open even though the DOM node is present.
    fireEvent.click(rowMenuBtn("logs"));
    expect(screen.queryByRole("menuitem", { name: "Rename" })).toBeNull();

    await act(async () => { resolveStat({ stat: { files: 1, dirs: 0, bytes: 10, truncated: false } }); });
    // The confirm dialog is up now. del() has not returned yet — still locked.
    expect(screen.getByText(/Delete notes\?/i)).toBeTruthy();
    expect(newFileBtn().disabled).toBe(true);
    expect(rowMenuBtn("logs").disabled).toBe(true);

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    // Declined — the whole del() span is over. Controls come back.
    expect(newFileBtn().disabled).toBe(false);
    expect(newFolderBtn().disabled).toBe(false);
    expect(rowMenuBtn("logs").disabled).toBe(false);
  });

  // The failure branch: a control that never comes back is as broken as one
  // that never locks. Two distinct failures are covered — the delete action
  // itself failing, and the measurement rejecting outright — because a fix
  // that only unlocks on the happy path would pass a test that only checked
  // success.
  it("unlocks the controls after a delete that actually fails, not only after a successful or cancelled one", async () => {
    (actions.deleteFileAction as any).mockResolvedValueOnce({ ok: false, error: "disk error" });
    renderBrowser();
    await act(async () => {});

    await openDeleteFor("notes");
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Delete" })); });

    expect(screen.getByText("disk error")).toBeTruthy();
    expect(newFileBtn().disabled).toBe(false);
    expect(newFolderBtn().disabled).toBe(false);
    expect(rowMenuBtn("logs").disabled).toBe(false);
  });

  it("unlocks the controls after a measurement that rejects outright, not only one that resolves with {error}", async () => {
    (actions.statPathAction as any).mockRejectedValueOnce(new Error("Failed to fetch"));
    renderBrowser();
    await act(async () => {});

    await openDeleteFor("notes");
    // del() caught the rejection and still opened a (tightened) confirm
    // dialog rather than hanging on "Measuring…" forever.
    expect(screen.getByText(/could not measure/i)).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    expect(newFileBtn().disabled).toBe(false);
    expect(rowMenuBtn("logs").disabled).toBe(false);
  });

  // S2b-2b Task 5 review round 2, item 1: rename()/copy()/newFile()/
  // newFolder() (lib/useFileMutations.ts) contributed nothing to `busy`
  // before this — an owner could confirm a rename, and while
  // renameFileAction + reloadThenReport were still in flight with no modal
  // on screen, start a SECOND mutation from a different row's ⋯ menu. This
  // proves the fix actually reaches FileBrowser's controls, not just the
  // hook's own `mutationBusy` flag in isolation (use-file-mutations.test.ts
  // covers the flag's own start/stop timing, including its failure
  // branches, directly against the hook).
  it("locks New File, New Folder, and every OTHER row's ⋯ menu while a rename's own action+reload are in flight, and unlocks once it completes", async () => {
    let resolveRename!: (v: { ok: boolean; error?: string }) => void;
    (actions.renameFileAction as any).mockImplementationOnce(
      () => new Promise(res => { resolveRename = res; }),
    );
    renderBrowser();
    await act(async () => {});

    expect(newFileBtn().disabled).toBe(false);

    await act(async () => { fireEvent.click(rowMenuBtn("logs")); });
    await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Rename" })); });
    await act(async () => {
      fireEvent.change(screen.getByLabelText("Rename to"), { target: { value: "archive" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Rename" })); });

    // The prompt has closed (owner committed); renameFileAction is in
    // flight with nothing on screen disabling anything — the exact gap the
    // review found.
    expect(screen.queryByRole("heading", { name: "Rename logs" })).toBeNull();
    expect(newFileBtn().disabled).toBe(true);
    expect(newFolderBtn().disabled).toBe(true);
    expect(rowMenuBtn("notes").disabled).toBe(true);
    expect(rowMenuBtn("server.properties").disabled).toBe(true);

    await act(async () => { resolveRename({ ok: true }); });

    expect(newFileBtn().disabled).toBe(false);
    expect(newFolderBtn().disabled).toBe(false);
    expect(rowMenuBtn("notes").disabled).toBe(false);
  });

  // S2b-2b Task 5 review round 2, item 3: Clear only ever touches the local
  // selection Set — never the server — so it cannot conflict with a
  // mutation running on a DIFFERENT row. It must stay available while the
  // broader `busy` disables Delete selected, not go dark along with it.
  it("keeps Clear available during an unrelated single-delete measurement, while Delete selected is disabled", async () => {
    (actions.statPathAction as any).mockImplementationOnce(
      () => new Promise(() => {}), // never resolves — deleteBusy (not bulkBusy) stays true
    );
    renderBrowser();
    await act(async () => {});

    // Select a row so BulkBar mounts.
    fireEvent.click(screen.getByRole("checkbox", { name: "Select server.properties" }));
    expect(screen.getByText("1 selected")).toBeTruthy();

    // Start a SINGLE delete on a DIFFERENT row ("notes") — its own
    // measurement sets `deleteBusy`, part of the combined `busy`, but has
    // nothing to do with the selection Set Clear operates on.
    await act(async () => { fireEvent.click(rowMenuBtn("notes")); });
    act(() => { fireEvent.click(screen.getByRole("menuitem", { name: "Delete" })); });
    expect(screen.getByText(/measuring/i)).toBeTruthy();

    const deleteSelectedBtn = screen.getByRole("button", { name: /Delete selected|Working…/ }) as HTMLButtonElement;
    expect(deleteSelectedBtn.disabled).toBe(true);
    const clearBtn = screen.getByRole("button", { name: "Clear" }) as HTMLButtonElement;
    expect(clearBtn.disabled).toBe(false);
    // …and it still works: clicking it actually clears the selection.
    fireEvent.click(clearBtn);
    expect(screen.queryByText(/selected/)).toBeNull();
  });

  // Whole-branch review, Important 1: the drop zone was a FIFTH entry point
  // into a mutation that never read `busy` at all — every test above proves
  // the row ⋯ menu and the toolbar buttons lock during a delete's own
  // "Measuring…" window, but a drag-and-drop landed on top of it anyway.
  // Two load()/reloadThenReport() calls (the delete's own, and the upload's)
  // would then race on the same state, and whichever lands last overwrites
  // the status line — so "Uploaded 1 file" could silently overwrite the
  // report of an irreversible delete that already happened, the exact
  // contract useFileDeletion.ts's own comment (lines 280-287) says must
  // never be violated.
  it("a drop during a folder delete's Measuring window does not start an upload race", async () => {
    let resolveStat!: (v: { stat: { files: number; dirs: number; bytes: number; truncated: boolean } }) => void;
    (actions.statPathAction as any).mockImplementationOnce(
      () => new Promise(res => { resolveStat = res; }),
    );
    const fetchSpy = vi.fn(async () => new Response("ok", { status: 200 }));
    vi.stubGlobal("fetch", fetchSpy);
    const { container } = renderBrowser();
    await act(async () => {});

    await act(async () => { fireEvent.click(rowMenuBtn("notes")); });
    act(() => { fireEvent.click(screen.getByRole("menuitem", { name: "Delete" })); });

    // Mid-measurement: deleteBusy is true, nothing modal is on screen yet —
    // the exact gap the brief describes.
    expect(screen.getByText(/measuring/i)).toBeTruthy();

    const dropZone = container.querySelector(".fm-list-wrap") as HTMLElement;
    expect(dropZone).toBeTruthy();
    const file = new File(["x"], "new-plugin.jar");
    await act(async () => {
      fireEvent.drop(dropZone, { dataTransfer: { files: [file], items: [], types: ["Files"] } });
    });

    // The drop must be a complete no-op while deleteBusy holds: no upload
    // POST fired, no second reload race started.
    expect(fetchSpy).not.toHaveBeenCalled();
    // ...and not a SILENT no-op either (cheap item, same re-review): the
    // owner is told why nothing happened.
    expect(screen.getByText(/busy with another action/i)).toBeTruthy();

    await act(async () => { resolveStat({ stat: { files: 1, dirs: 0, bytes: 10, truncated: false } }); });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });
  });

  // Whole-branch re-review (cheap item): a drag that started BEFORE busy
  // flipped true keeps the drop zone's green "you can drop here" border lit
  // — dragOver/dragEnter are gated going forward, but neither fires again
  // on its own just because busy changed mid-drag, so nothing else would
  // ever turn the border off. FileBrowser now clears it the instant `busy`
  // becomes true, with no new drag event required.
  it("clears the drop-zone's active-drag affordance the instant busy becomes true, even with no new drag event", async () => {
    let resolveStat!: (v: { stat: { files: number; dirs: number; bytes: number; truncated: boolean } }) => void;
    (actions.statPathAction as any).mockImplementationOnce(
      () => new Promise(res => { resolveStat = res; }),
    );
    const { container } = renderBrowser();
    await act(async () => {});

    const dropZone = container.querySelector(".fm-list-wrap") as HTMLElement;
    expect(dropZone).toBeTruthy();

    // Drag enters while nothing is busy — the affordance lights up.
    await act(async () => { fireEvent.dragEnter(dropZone); });
    expect(dropZone.style.border).toContain("var(--grass-bright)");

    // Busy flips true (a delete's own Measuring window) with the drag still
    // "in progress" from the DOM's point of view — no dragLeave/dragOver
    // fired in between.
    await act(async () => { fireEvent.click(rowMenuBtn("notes")); });
    act(() => { fireEvent.click(screen.getByRole("menuitem", { name: "Delete" })); });
    expect(screen.getByText(/measuring/i)).toBeTruthy();

    expect(dropZone.style.border).not.toContain("var(--grass-bright)");

    await act(async () => { resolveStat({ stat: { files: 1, dirs: 0, bytes: 10, truncated: false } }); });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });
  });
});
