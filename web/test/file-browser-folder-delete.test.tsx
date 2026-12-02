import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
// Path-aware, deliberately: every earlier test in this file ran at the data
// root, where join(path, name) is the identity, so nothing here could tell a
// correct join from a dropped one. `plugins/` has its own listing, and one of
// its children is NAMED THE SAME as a folder at the root — a dropped join
// would delete the root sibling while the dialog still read correctly.
vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async (_id: string, p: string) => ({
    entries: p === "plugins"
      ? [
          { name: "notes", isDir: true, size: 0 },
          { name: "config.yml", isDir: false, size: 12 },
        ]
      : [
          { name: "plugins", isDir: true, size: 0 },
          { name: "notes", isDir: true, size: 0 },
          { name: "smp", isDir: true, size: 0 },
          { name: "server.properties", isDir: false, size: 7 },
        ],
  })),
  readFileAction: vi.fn(async () => ({ content: "" })),
  writeFileAction: vi.fn(async () => ({ ok: true })),
  deleteFileAction: vi.fn(async () => ({ ok: true })),
  renameFileAction: vi.fn(async () => ({ ok: true })),
  mkdirAction: vi.fn(async () => ({ ok: true })),
  copyFileAction: vi.fn(async () => ({ ok: true })),
  statPathAction: vi.fn(async () => ({ stat: { files: 4, dirs: 1, bytes: 2048, truncated: false } })),
}));

import { FileBrowser } from "@/components/FileBrowser";
import { ConfirmProvider } from "@/components/ui";
import * as actions from "@/app/actions";

function renderBrowser(props: { running?: boolean; levelName?: string } = {}) {
  return render(<ConfirmProvider><FileBrowser id="srv1" {...props} /></ConfirmProvider>);
}

async function openFolderMenu(name: string) {
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: new RegExp(`actions for ${name}`, "i") })); });
  await act(async () => { fireEvent.click(screen.getByText("Delete")); });
}

beforeEach(() => vi.clearAllMocks());

describe("FileBrowser folder delete", () => {
  it("offers Delete on a folder at all", async () => {
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /actions for notes/i })); });
    expect(screen.getByText("Delete")).toBeTruthy();
  });

  it("states a measured count before destroying anything", async () => {
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("notes");
    expect(actions.statPathAction).toHaveBeenCalledWith("srv1", "notes");
    expect(screen.getByText(/4 files/)).toBeTruthy();
    expect(screen.getByText(/2\.0 KB|2 KB/)).toBeTruthy();
    expect(actions.deleteFileAction).not.toHaveBeenCalled();
  });

  it("marks an unfinished walk as unfinished, and does not state its counts as a total", async () => {
    (actions.statPathAction as any).mockResolvedValueOnce({ stat: { files: 100000, dirs: 12, bytes: 5e9, truncated: true } });
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("notes");
    expect(screen.getByText(/could not finish measuring/i)).toBeTruthy();
    expect(screen.getByText(/not a total/i)).toBeTruthy();
  });

  // The case the old copy got wrong. The backend's statWalk aborts the WHOLE
  // walk at the first unreadable subdirectory, so a huge world can measure
  // {files: 0, dirs: 1, bytes: 0, truncated: true} — and the old line rendered
  // "more than 0 files, 1 folder, 0 B — all of it. This cannot be undone.",
  // which reads as "this folder is empty" right before an irreversible
  // recursive delete. An assertion for /more than/i passed on that string.
  it("does not read as empty when the walk stopped before it counted anything", async () => {
    (actions.statPathAction as any).mockResolvedValueOnce({ stat: { files: 0, dirs: 1, bytes: 0, truncated: true } });
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("notes");
    const dialog = screen.getByText(/could not finish measuring/i).textContent ?? "";
    expect(dialog).toMatch(/not a total/);
    expect(dialog).toMatch(/may be far larger/);
    expect(dialog).toMatch(/counted or not/);
    expect(dialog).not.toMatch(/all of it/);
    expect(dialog).not.toMatch(/more than/i);
    // The gate still tightens: a walk we could not finish demands the name.
    expect((screen.getByRole("button", { name: /^Delete$/ }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("demands the folder name for a known-dangerous folder", async () => {
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("plugins");
    const confirmBtn = screen.getByRole("button", { name: /^Delete$/ });
    expect((confirmBtn as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(screen.getByPlaceholderText("plugins"), { target: { value: "plugins" } });
    expect((screen.getByRole("button", { name: /^Delete$/ }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("tightens rather than loosens when the measurement fails", async () => {
    // Not measuring is not permission to guess: a folder we could not look
    // into is treated as the dangerous case, not the harmless one.
    // Fixture deliberately shares no words with the dialog's own "could not
    // measure" copy — statPathAction discards the raw error text today, but
    // an echoing fixture would let a future change that started surfacing
    // the raw error pass this assertion for the wrong reason.
    (actions.statPathAction as any).mockResolvedValueOnce({ error: "upstream 503" });
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("notes");
    expect(screen.getByText(/could not measure/i)).toBeTruthy();
    expect((screen.getByRole("button", { name: /^Delete$/ }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("demands the folder name once the walk exceeds 1000 files, even for a harmless-sounding name", async () => {
    // The three trigger conditions (dangerous name / >1000 files / truncated)
    // are independent. The other tests exercise the name check (via
    // "plugins", which is dangerous BY NAME) and the truncated flag — this is
    // the only one that isolates the file-count threshold on a folder name
    // that is not in DANGEROUS at all, so a broken `> 1000` check can't hide
    // behind the name match.
    (actions.statPathAction as any).mockResolvedValueOnce({ stat: { files: 1500, dirs: 3, bytes: 50_000_000, truncated: false } });
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("notes");
    const confirmBtn = screen.getByRole("button", { name: /^Delete$/ });
    expect((confirmBtn as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(screen.getByPlaceholderText("notes"), { target: { value: "notes" } });
    expect((screen.getByRole("button", { name: /^Delete$/ }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("does NOT demand the folder name for a small, non-dangerous, non-truncated folder", async () => {
    // Mirror of the three tests above: with none of the trigger conditions
    // met, the gate must not fire. Without this case, an "always require the
    // name" implementation would pass every test above while quietly
    // training owners to stop reading the dialog — the same failure mode as
    // annotating a real bug as intentional.
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("notes");
    expect((screen.getByRole("button", { name: /^Delete$/ }) as HTMLButtonElement).disabled).toBe(false);
  });

  // Every other test in this file stops at the dialog, and the only
  // deleteFileAction assertion is a negative one — so nothing proved that a
  // CONFIRMED delete targets the path the dialog described. Nothing navigated
  // either, so join(path, name) was only ever exercised at path === "", where
  // it is the identity. A regression dropping the join would delete the
  // same-named sibling at the data root while the dialog read correctly, and
  // the suite would stay green. `plugins/notes` and `notes` exist on purpose.
  it("deletes the child of the folder it navigated into, not the same-named sibling at the root", async () => {
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("plugins/")); });
    expect(actions.listFilesAction).toHaveBeenLastCalledWith("srv1", "plugins");

    await openFolderMenu("notes");
    expect(actions.statPathAction).toHaveBeenCalledWith("srv1", "plugins/notes");
    expect(actions.statPathAction).not.toHaveBeenCalledWith("srv1", "notes");

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /^Delete$/ })); });
    expect(actions.deleteFileAction).toHaveBeenCalledTimes(1);
    expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "plugins/notes");
    // …and the listing reloads the folder we are standing in, not the root.
    expect(actions.listFilesAction).toHaveBeenLastCalledWith("srv1", "plugins");
    expect(actions.listFilesAction).toHaveBeenCalledTimes(3); // mount, navigate, post-delete reload
  });

  it("confirms the delete on screen instead of erasing its own message with the reload", async () => {
    // `setMsg("Deleted")` then `load(path)` — and load()'s synchronous
    // prologue clears msg before its first await, so the confirmation never
    // reached a frame. Pre-existing, but bulkDelete fixed exactly this for
    // itself in this branch (it reloads first, then reports), which left the
    // two delete paths disagreeing about whether a delete says anything at
    // all. The row vanishing is not a substitute: on a long listing it is the
    // one thing the owner may not be looking at.
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("notes");
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /^Delete$/ })); });

    expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "notes");
    expect(screen.getByText("Deleted")).toBeTruthy();
  });

  // ResetServerWorld refuses outright while the server runs and says so. This
  // branch newly exposes recursive folder deletion with no state check at all,
  // so an owner can delete world/ out from under a running JVM that keeps its
  // handles and autosaves into the half-deleted tree. Editing configs live is
  // normal and must keep working — so the dialog is told, not blocked.
  it("says the server is running when it is", async () => {
    renderBrowser({ running: true });
    await act(async () => {});
    await openFolderMenu("notes");
    expect(screen.getByText(/server is running/i)).toBeTruthy();
  });

  it("says nothing about a running server when it is stopped", async () => {
    renderBrowser({ running: false });
    await act(async () => {});
    await openFolderMenu("notes");
    expect(screen.queryByText(/server is running/i)).toBeNull();
  });

  it("demands the name for the server's own level-name, not just a folder called world", async () => {
    renderBrowser({ levelName: "smp" });
    await act(async () => {});
    await openFolderMenu("smp");
    expect((screen.getByRole("button", { name: /^Delete$/ }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByPlaceholderText("smp")).toBeTruthy();
  });

  it("leaves an ordinary folder alone when it is not the level-name", async () => {
    // The mirror of the case above: proves the gate follows level-name rather
    // than having quietly become "always require the name".
    renderBrowser({ levelName: "smp" });
    await act(async () => {});
    await openFolderMenu("notes");
    expect((screen.getByRole("button", { name: /^Delete$/ }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("still opens a dialog when the measuring call itself rejects", async () => {
    // statPathAction returns { error } for an API failure, but the server-action
    // TRANSPORT can reject outright (offline, deploy mid-flight). Unhandled,
    // that throws out of a fire-and-forget click handler: "Measuring…" stays on
    // screen forever and no dialog ever opens.
    (actions.statPathAction as any).mockRejectedValueOnce(new Error("Failed to fetch"));
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("notes");
    expect(screen.queryByText(/measuring…/i)).toBeNull();
    expect(screen.getByText(/could not measure/i)).toBeTruthy();
    expect((screen.getByRole("button", { name: /^Delete$/ }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("tells the owner a failed measurement may be worth retrying", async () => {
    // S1 answers a node whose agent predates the StatPath RPC with "this node
    // is updating, try again shortly". Escalating straight to
    // type-the-name-and-delete would push owners past a temporary condition.
    // Fixture shares no words with the dialog copy — see the identical note
    // on "tightens rather than loosens when the measurement fails" above.
    (actions.statPathAction as any).mockResolvedValueOnce({ error: "upstream 503" });
    renderBrowser();
    await act(async () => {});
    await openFolderMenu("notes");
    expect(screen.getByText(/again shortly/i)).toBeTruthy();
  });

  it("shows a status message while measuring, and clears it once the dialog opens", async () => {
    // del() awaits statPathAction before anything appears on screen. On a
    // slow tree that is a silent pause: the ⋯ menu closes and nothing
    // visibly happens until the dialog pops in. Resolve the mock manually so
    // the test can observe the state DURING the await, not just before/after.
    let resolveStat!: (v: { stat: { files: number; dirs: number; bytes: number; truncated: boolean } }) => void;
    (actions.statPathAction as any).mockImplementationOnce(
      () => new Promise(res => { resolveStat = res; }),
    );
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /actions for notes/i })); });
    act(() => { fireEvent.click(screen.getByText("Delete")); });
    expect(screen.getByText(/measuring/i)).toBeTruthy();
    expect(screen.queryByText(/Delete notes\?/i)).toBeNull();
    await act(async () => { resolveStat({ stat: { files: 4, dirs: 1, bytes: 2048, truncated: false } }); });
    expect(screen.queryByText(/measuring/i)).toBeNull();
    expect(screen.getByText(/Delete notes\?/i)).toBeTruthy();
  });
});
