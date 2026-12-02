import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({
    entries: [{ name: "server.properties", isDir: false, size: 120, modTime: 0 }],
  })),
  readFileAction: vi.fn(async () => ({ content: "original" })),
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

beforeEach(() => vi.clearAllMocks());

// vi.clearAllMocks() (above) only clears call history — it does NOT restore
// an implementation swapped in via .mockImplementation() (needs mockReset/
// resetAllMocks, neither used here). The one test below that installs its
// own listFilesAction body (per-id distinguishable listings — the whole
// point of that test) would otherwise leak into every test that runs after
// it in this file. Same gotcha, same fix, as file-browser-tree.test.tsx.
afterEach(() => {
  (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(async () => ({
    entries: [{ name: "server.properties", isDir: false, size: 120, modTime: 0 }],
  }));
  (actions.deleteFileAction as ReturnType<typeof vi.fn>).mockImplementation(async () => ({ ok: true }));
});

// ServerSections.tsx (web/components/servers/ServerSections.tsx) keys panes
// by SECTION id ("files"), not by server — the same FileBrowser instance,
// including its editorRef, survives a server switch: React re-renders it
// with a new `id` prop instead of unmounting/remounting it. Review finding
// (S2b-2d Task 1, post-merge): lib/useFileListing.ts used to self-trigger
// its own first load on mount/id-change by calling its OWN internal load()
// directly (`useEffect(() => { load(""); }, [id])` living INSIDE the hook).
// That structurally cannot reach FileBrowser's WRAPPED load() — the one
// that closes the editor on a successful reload — because that wrapper is
// defined one scope up in FileBrowser.tsx and does not exist yet from
// inside the hook's own body.
//
// Reproduced against the unfixed code: open a file on server A, dirty it,
// switch to server B (id prop change on the live instance) — a "Discard
// unsaved changes?" prompt appears (hasUnsaved()/confirmDiscard() still
// work, since those are hook args, not part of the wrapper), but clicking
// Discard left the editor OPEN, still showing server A's just-discarded
// content, while the list below already showed server B. A Save from there
// would write server A's stale content into server B's file via
// writeFileAction(id, ...) — id already being server B's.
describe("FileBrowser closes the editor when the id prop changes (server switch)", () => {
  it("closes a dirty editor after Discard, on a live instance whose id just changed", async () => {
    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited on A" } }); });

    // ServerSections re-renders the SAME FileBrowser instance with a new
    // id — this is a prop change on a live instance, not a remount.
    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});

    // The id-change load() finds unsaved edits (from server A) and asks
    // before refreshing to server B's listing.
    expect(screen.getByRole("heading", { name: "Discard unsaved changes?" })).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Discard" })); });

    // The editor must actually be closed — not still showing server A's
    // stale content under server B's file list.
    expect(screen.queryByLabelText("Edit server.properties")).toBeNull();
  });
});

// Whole-branch review (Critical, C1): the "close only on ok" rule above is
// correct for a SAME-SERVER refresh (the network-blip test right below this
// one) but wrong for a SERVER SWITCH — ServerSections keeps one FileBrowser
// instance mounted across a switch, so the id-triggered effect's own load("")
// can come back "failed" (node unreachable, server stopped, a transient
// blip) with server A's dirty editor still open. Before this test's fix, that
// left the editor open showing server A's content while the list below
// already showed server B — a Save from there calls
// writeFileAction("serverB", "server.properties", "edited on A"), silently
// overwriting server B's file with server A's edits. The axis that hid this:
// a FAILED fetch crossed with an id change — the pre-existing "closes on
// Discard" test above only exercises id-change x success, and the
// network-blip test below only exercises failure x SAME id.
describe("FileBrowser closes the editor after a server switch even when the new server's listing fetch fails", () => {
  it("closes a dirty editor from server A once Discard is confirmed, even though server B's own reload failed", async () => {
    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited on A" } }); });

    // server B's listing fetch (fired by the id-change effect) fails —
    // unreachable node, stopped server, or a transient blip.
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: "Could not list files",
    });
    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});

    expect(screen.getByRole("heading", { name: "Discard unsaved changes?" })).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Discard" })); });

    // The editor must close regardless — staying open here is what let A's
    // content be written into B's file.
    expect(screen.queryByLabelText("Edit server.properties")).toBeNull();
    // And nothing ever wrote A's stale content anywhere.
    expect(actions.writeFileAction).not.toHaveBeenCalled();
  });
});

// The reviewer judged this an acceptable — arguably better — deviation from
// the pre-extraction behavior: the original load() closed the editor
// unconditionally before even attempting the listing fetch, so a plain
// network error on an unrelated refresh could silently throw away unsaved
// work the owner had just been told would be kept. FileBrowser.tsx's
// load()/reloadThenReport() wrappers only close the editor when the
// underlying reload actually returns "ok" — never on "failed" — for a
// SAME-SERVER refresh (the id did not change). This test locks that behavior
// in so a future change can't silently reintroduce (or silently keep) either
// direction without a test noticing.
describe("FileBrowser leaves the editor and its edits alone when a reload's own fetch fails", () => {
  it("does not close the editor when the listing fetch fails, even after the owner agreed to discard", async () => {
    render(<ConfirmProvider><FileBrowser id="srv1" /></ConfirmProvider>);
    await act(async () => {});

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "still editing" } }); });

    // The breadcrumb's own reload — the "/" root button — is the plainest
    // load() call site. Its own fetch fails this one time.
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ error: "network blip" });
    await act(async () => { fireEvent.click(screen.getByText("/")); });

    expect(screen.getByRole("heading", { name: "Discard unsaved changes?" })).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Discard" })); });

    // load() reported its own error…
    expect(screen.getByText("network blip")).toBeTruthy();
    // …and, because the reload never reached "ok", the wrapper never closed
    // the editor: the owner's edits are exactly where they left them,
    // despite having agreed to lose them a moment ago.
    expect(screen.getByLabelText("Edit server.properties")).toBeTruthy();
    expect((screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement).value).toBe("still editing");
  });
});

// Whole-branch review round 3 (Important 3): the "cancel" carve-out above
// (switching && r === "cancelled") correctly leaves the editor open and its
// edits intact — but it left the LIST showing the NEW server's entries next
// to an editor still showing the OLD server's file, with no message
// anywhere explaining why the screen looks like that. reloadThenReport
// already has this exact sentence for a same-server cancel; the switch path
// said nothing at all.
describe("FileBrowser explains a stale-but-visible editor after a switch's discard prompt is declined", () => {
  it("shows a message naming the previous server, and Save still refuses through this exact path (Minor 4)", async () => {
    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited on A" } }); });

    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});

    expect(screen.getByRole("heading", { name: "Discard unsaved changes?" })).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    // The editor legitimately stayed open, still showing server A's edits...
    expect(screen.getByLabelText("Edit server.properties")).toBeTruthy();
    expect((screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement).value).toBe("edited on A");
    // ...and now the status line says why the screen disagrees with itself,
    // instead of leaving the owner to discover it by trying something.
    expect(screen.getByText(/previous server/i)).toBeTruthy();

    // Minor 4: the composed proof — going through the REAL switch -> decline
    // -> Save path, not file-editor.test.tsx's version (which pokes
    // FileEditor's own `id` prop directly). Save must still be refused here.
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /save/i })); });
    expect(actions.writeFileAction).not.toHaveBeenCalled();
    expect(screen.getByText(/reopen it here/i)).toBeTruthy();
  });
});

// Whole-branch review round 4 (Critical): the round-3 message above claimed
// the list already shows the NEW server while only the editor lags behind —
// but every test in this file up to this point uses ONE listing for every
// id (the module mock's default, and the round-3 test's own listings all
// return the same server.properties row for A and B alike), so "did the
// list actually refresh to the NEW server" was never observable. It was
// not: `listing.load("")`'s confirmDiscard() gate returned "cancelled"
// BEFORE ever calling listFilesAction for the new id, so `path`/`entries`
// stayed exactly as they were for the OLD server while `id` — and every
// mutation hook built from it (useFileDeletion/useFileMutations/
// useFileUpload) — had already moved to the NEW one. A row click on that
// stale list would fire a mutation at the NEW server carrying a name only
// ever valid on the OLD one. This is the axis that hides it: listings that
// DIFFER per id, so a leftover old-server row is directly observable.
describe("FileBrowser's listing reload on a server switch is unconditional (Critical, round 4)", () => {
  it("shows the NEW server's own entries after a switch, even when the editor's discard prompt is declined", async () => {
    const listings: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
      serverA: {
        entries: [
          { name: "server.properties", isDir: false, size: 120, modTime: 0 },
          { name: "a-only.txt", isDir: false, size: 1, modTime: 0 },
        ],
      },
      serverB: {
        entries: [
          { name: "server.properties", isDir: false, size: 120, modTime: 0 },
          { name: "b-only.txt", isDir: false, size: 1, modTime: 0 },
        ],
      },
    };
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (id: string) => listings[id] ?? { entries: [] },
    );

    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});
    expect(screen.getByText("a-only.txt")).toBeTruthy();

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited on A" } }); });

    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});

    expect(screen.getByRole("heading", { name: "Discard unsaved changes?" })).toBeTruthy();
    // Minor (round 5): pin the dialog's own BODY, not just its heading —
    // the heading is identical to the ordinary same-folder discard dialog's,
    // and two rounds on this branch have now turned on a dialog's wording
    // being false. Exact text from askDiscardOnSwitch (FileBrowser.tsx).
    expect(screen.getByText(
      "You have unsaved edits in the file that was open on the previous server. The file list below already shows the new server. Discard closes the editor and loses the edits; declining keeps the editor open, but it will not save until you reopen the file here.",
    )).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    // The list must reflect server B now, regardless of the editor
    // decision — A's own file gone, B's own file present. Before this fix,
    // the fetch for B never even ran: a-only.txt was still on screen.
    expect(screen.queryByText("a-only.txt")).toBeNull();
    expect(screen.getByText("b-only.txt")).toBeTruthy();

    // ...while the editor legitimately still shows A's stale content — that
    // part of round 3's fix was correct and stays exactly as it was.
    expect(screen.getByLabelText("Edit server.properties")).toBeTruthy();
    expect((screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement).value).toBe("edited on A");
    expect(screen.getByText(/previous server/i)).toBeTruthy();
  });

  it("closes the editor and shows the NEW server's entries when the discard prompt is accepted", async () => {
    const listings: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
      serverA: { entries: [{ name: "server.properties", isDir: false, size: 120, modTime: 0 }] },
      serverB: { entries: [{ name: "server.properties", isDir: false, size: 120, modTime: 0 }, { name: "b-only.txt", isDir: false, size: 1, modTime: 0 }] },
    };
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (id: string) => listings[id] ?? { entries: [] },
    );

    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited on A" } }); });

    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});

    expect(screen.getByRole("heading", { name: "Discard unsaved changes?" })).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Discard" })); });

    expect(screen.getByText("b-only.txt")).toBeTruthy();
    expect(screen.queryByLabelText("Edit server.properties")).toBeNull();
  });
});

// Whole-branch review round 5 (Critical): round 4 fixed the DECLINED-discard
// door (loadUnconditional has no gate, so the list always reflects the
// current id) but left a second door wide open — a FAILED fetch during a
// switch. commitLoad's "failed" branch deliberately leaves path/entries
// untouched for a SAME-SERVER refresh (correct: a network blip on an
// unrelated reload must not make a correct listing disappear), but
// loadUnconditional's ONLY caller is a SWITCH, where those leftover entries
// belong to the OLD server while `id` (and every mutation hook) already
// point at the NEW one. Worse than the decline case: if the editor happens
// to be CLEAN, there is no dialog at all — just an unattributed error next
// to what looks like an ordinary, clickable file list. The trigger needs no
// owner mistake: node unreachable, server stopped, a transient blip.
describe("FileBrowser clears a stale server's listing on a switch whose reload fails (Critical, round 5)", () => {
  it("removes the old server's entries and offers no row action when the new server's fetch fails, with a clean editor (no dialog)", async () => {
    const listings: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
      serverA: { entries: [{ name: "a-only.txt", isDir: false, size: 1, modTime: 0 }] },
    };
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (id: string) => (id === "serverB" ? { error: "Could not list files" } : (listings[id] ?? { entries: [] })),
    );

    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});
    expect(screen.getByText("a-only.txt")).toBeTruthy();

    // No file opened anywhere — the editor is clean, so no discard dialog
    // can fire; the switch effect must handle a failed reload on its own.
    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});

    expect(screen.queryByRole("heading", { name: "Discard unsaved changes?" })).toBeNull();

    // The OLD server's entry must be gone — not live, not clickable — even
    // though the fetch for the new server failed. Before this fix, it
    // stayed on screen fully interactive while `id` already named server B.
    expect(screen.queryByText("a-only.txt")).toBeNull();
    expect(screen.queryByRole("button", { name: "Actions for a-only.txt" })).toBeNull();
    // The fetch's own error is reported honestly, instead of a stale list.
    expect(screen.getByText("Could not list files")).toBeTruthy();
  });
});

// Minor (round 5): the id guard inside commitLoad (shared by load() and
// loadUnconditional()) is otherwise only proven through load()'s own unit
// tests (use-file-listing.test.ts) — valid today since loadUnconditional
// calls the same shared body, but nothing at this integration level pins
// that loadUnconditional's OWN callers stay protected if a future edit ever
// stopped routing it through commitLoad.
describe("FileBrowser's id guard survives a rapid third switch through loadUnconditional (Minor, round 5)", () => {
  it("keeps only the third server's data when a switch happens again before the second one's fetch resolves", async () => {
    let resolveB!: (v: { entries?: { name: string; isDir: boolean; size: number; modTime: number }[]; error?: string }) => void;
    const pendingB = new Promise<{ entries?: { name: string; isDir: boolean; size: number; modTime: number }[]; error?: string }>(res => { resolveB = res; });
    const listings: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
      serverA: { entries: [{ name: "a-only.txt", isDir: false, size: 1, modTime: 0 }] },
      serverC: { entries: [{ name: "c-only.txt", isDir: false, size: 1, modTime: 0 }] },
    };
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (id: string) => (id === "serverB" ? pendingB : (listings[id] ?? { entries: [] })),
    );

    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});
    expect(screen.getByText("a-only.txt")).toBeTruthy();

    // Switch to B — its fetch is issued but held pending.
    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});

    // Switch AGAIN to C before B's fetch ever resolves — an id prop change
    // on the SAME live instance, same shape ServerSections produces.
    rerender(<ConfirmProvider><FileBrowser id="serverC" /></ConfirmProvider>);
    await act(async () => {});
    expect(screen.getByText("c-only.txt")).toBeTruthy();

    // NOW B's stale fetch resolves — commitLoad's `forId !== idRef.current`
    // guard must discard it silently, not overwrite C's already-current list.
    await act(async () => {
      resolveB({ entries: [{ name: "b-only.txt", isDir: false, size: 1, modTime: 0 }] });
    });

    expect(screen.getByText("c-only.txt")).toBeTruthy();
    expect(screen.queryByText("b-only.txt")).toBeNull();
    expect(screen.queryByText("a-only.txt")).toBeNull();
  });
});

// Whole-branch review round 6 (H1, Critical): the switch effect always loads
// `p = ""`, and the pane is normally already sitting at `path = ""` (the
// common case, not an edge one) — so `folderChanged` (computed as
// `p !== path` before this fix) read FALSE on an ordinary switch,
// pruneToListing took the INTERSECTION branch instead of dropping the
// selection outright, and every selected name that also exists on the NEW
// server stayed selected — bound to the NEW `id`. The axis that hides it: a
// name selected on the OLD server that ALSO exists on the NEW one (the same
// near-universal names this file's other comments already name —
// server.properties/plugins/world/logs).
describe("FileBrowser's bulk selection does not survive a server switch (H1, whole-branch review round 6)", () => {
  it("clears a selected name that also exists on the new server, instead of leaving it bound to the new id", async () => {
    const listings: Record<string, { entries: { name: string; isDir: boolean; size: number; modTime: number }[] }> = {
      serverA: { entries: [{ name: "server.properties", isDir: false, size: 120, modTime: 0 }] },
      serverB: {
        entries: [
          { name: "server.properties", isDir: false, size: 120, modTime: 0 },
          { name: "b-only.txt", isDir: false, size: 1, modTime: 0 },
        ],
      },
    };
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (id: string) => listings[id] ?? { entries: [] },
    );

    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});

    await act(async () => {
      fireEvent.click(screen.getByRole("checkbox", { name: "Select server.properties" }));
    });
    expect(screen.getByText("1 selected")).toBeTruthy();

    // A successful switch — the OLD bug fires regardless of whether the
    // switch's own reload succeeds or fails (H1 is about `folderChanged`
    // being computed wrong, not about the reload's outcome), so the
    // ordinary success path alone is enough to reproduce it.
    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});

    expect(screen.getByText("b-only.txt")).toBeTruthy();
    // The bulk bar must not survive the switch — "server.properties" exists
    // on BOTH servers, so the old (wrong) `folderChanged` comparison kept it
    // selected. It has to be dropped outright, the same as any other real
    // navigation.
    expect(screen.queryByText(/selected/i)).toBeNull();
    expect(screen.getByRole("checkbox", { name: "Select server.properties" })).not.toBeChecked();
  });
});

// Whole-branch review round 6 (H2, Important): `setMsg("")`/`setLoading(true)`
// used to run BEFORE the id check in commitLoad, and "superseded" never
// restored them. The axis that hides it: a mutation's OWN reload (invoked
// from a closure that captured `id` on the OLD server) resolving LATE — after
// a switch has ALREADY happened AND the new server's own load has ALREADY
// settled — reaches commitLoad's prologue and clobbers whatever the new
// server had already put on screen, with nothing left to fix it afterward.
describe("FileBrowser's listing-reload id guard survives a mutation whose own reload resolves after a switch already settled (H2, whole-branch review round 6)", () => {
  it("does not wedge server B's view on 'Loading…' or erase its own honest error, when server A's stale delete-reload resolves late", async () => {
    let resolveDelete!: (v: { ok?: boolean; error?: string }) => void;
    const pendingDelete = new Promise<{ ok?: boolean; error?: string }>(res => { resolveDelete = res; });

    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (id: string) => {
        if (id === "serverA") return { entries: [{ name: "target.txt", isDir: false, size: 1, modTime: 0 }] };
        if (id === "serverB") return { error: "Could not list files" };
        return { entries: [] };
      },
    );
    (actions.deleteFileAction as ReturnType<typeof vi.fn>).mockImplementation(() => pendingDelete);

    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});
    expect(screen.getByText("target.txt")).toBeTruthy();

    // Start deleting target.txt on server A — deleteFileAction is held
    // pending, so del()'s own reloadThenReport has not run yet.
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Actions for target.txt" })); });
    await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Delete" })); });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Delete" })); });

    // Switch to server B while the delete is still pending — B's OWN fetch
    // fails and settles honestly: loading false, its own error in msg.
    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});
    expect(screen.getByText("Could not list files")).toBeTruthy();

    // NOW server A's stale delete finally resolves — del() resumes off a
    // closure that still thinks `id` is "A", and its own reload runs.
    await act(async () => {
      resolveDelete({ ok: true });
    });

    // Server B's own honest error must survive — not wiped by a stale
    // prologue that thinks it's still refreshing server A.
    expect(screen.getByText("Could not list files")).toBeTruthy();
    // And the list must not be stuck showing "Loading…" forever.
    expect(screen.queryByText("Loading…")).toBeNull();
  });
});

// Whole-branch review round 6 (H4, Important): Confirm/Prompt's own provider
// stacks live ABOVE FileBrowser, and nothing dismissed them on an id change
// before this fix — a rename dialog opened while looking at server A stayed
// open, fully interactive, over server B's now-current list after a switch.
// Confirming it still mutated server A (renameFileAction's own closure is
// frozen on whichever id was current when the dialog opened) while the
// reload it triggers is superseded and reports nothing.
describe("FileBrowser dismisses an open dialog left over from the previous server on a switch (H4, whole-branch review round 6)", () => {
  it("closes a rename prompt opened on the old server and refuses to rename on the new one", async () => {
    const { rerender } = render(
      <ConfirmProvider><PromptProvider><FileBrowser id="serverA" /></PromptProvider></ConfirmProvider>,
    );
    await act(async () => {});

    // Open the rename dialog for server.properties, on server A — never
    // confirmed.
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Actions for server.properties" })); });
    await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Rename" })); });
    expect(screen.getByRole("heading", { name: "Rename server.properties" })).toBeTruthy();

    // Switch to server B with the dialog still open — no click, no Escape.
    rerender(
      <ConfirmProvider><PromptProvider><FileBrowser id="serverB" /></PromptProvider></ConfirmProvider>,
    );
    await act(async () => {});

    // The stale dialog must be gone, not left sitting over server B's list.
    expect(screen.queryByRole("heading", { name: "Rename server.properties" })).toBeNull();
    // And nothing it could have gone on to confirm ever reached the server.
    expect(actions.renameFileAction).not.toHaveBeenCalled();
  });
});

// Whole-branch review round 6 (H8, Important): the switch-discard dialog's
// body unconditionally claimed "the file list below already shows the new
// server" — true when the switch's own reload succeeds, but round 5 taught
// this file a switch's reload can also FAIL (and, on failure, EMPTIES the
// list rather than showing the new server at all). The message shown AFTER
// a decline was correctly gated on the outcome; the DIALOG shown before that
// was left making the unconditional claim.
describe("FileBrowser's switch-discard dialog does not claim the list refreshed when it didn't (H8, whole-branch review round 6)", () => {
  it("says the new server's list could not be loaded, instead of claiming it already shows it", async () => {
    (actions.listFilesAction as ReturnType<typeof vi.fn>).mockImplementation(
      async (id: string) => (id === "serverB" ? { error: "Could not list files" } : {
        entries: [{ name: "server.properties", isDir: false, size: 120, modTime: 0 }],
      }),
    );

    const { rerender } = render(
      <ConfirmProvider><FileBrowser id="serverA" /></ConfirmProvider>,
    );
    await act(async () => {});

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText("Edit server.properties") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited on A" } }); });

    rerender(<ConfirmProvider><FileBrowser id="serverB" /></ConfirmProvider>);
    await act(async () => {});

    expect(screen.getByRole("heading", { name: "Discard unsaved changes?" })).toBeTruthy();
    // The false claim must be gone...
    expect(screen.queryByText(/already shows the new server/i)).toBeNull();
    // ...replaced with something that names the actual failure.
    expect(screen.getByText(/could not be loaded/i)).toBeTruthy();
  });
});
