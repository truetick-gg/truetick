import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

// One folder ("world") is dangerous BY NAME (files.ts's DANGEROUS regex) so a
// selection that includes it must demand typed confirmation regardless of how
// small it measures. "notes" and "backups" are ordinary folders with real
// (small) measured contents. The three .txt files need no StatPath call at
// all — their size is already in the row.
vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({
    entries: [
      { name: "notes", isDir: true, size: 0, modTime: 0 },
      { name: "backups", isDir: true, size: 0, modTime: 0 },
      { name: "world", isDir: true, size: 0, modTime: 0 },
      { name: "readme.txt", isDir: false, size: 120, modTime: 0 },
      { name: "todo.txt", isDir: false, size: 30, modTime: 0 },
      { name: "changelog.txt", isDir: false, size: 15, modTime: 0 },
    ],
  })),
  readFileAction: vi.fn(async () => ({ content: "" })),
  writeFileAction: vi.fn(async () => ({ ok: true })),
  deleteFileAction: vi.fn(async () => ({ ok: true })),
  renameFileAction: vi.fn(async () => ({ ok: true })),
  mkdirAction: vi.fn(async () => ({ ok: true })),
  copyFileAction: vi.fn(async () => ({ ok: true })),
  statPathAction: vi.fn(async (_id: string, p: string) => {
    if (p === "notes") return { stat: { files: 3, dirs: 0, bytes: 300, truncated: false } };
    if (p === "backups") return { stat: { files: 5, dirs: 1, bytes: 700, truncated: false } };
    return { stat: { files: 0, dirs: 0, bytes: 0, truncated: false } };
  }),
}));

import { FileBrowser } from "@/components/FileBrowser";
import { ConfirmProvider, PromptProvider } from "@/components/ui";
import * as actions from "@/app/actions";

// The same six entries the mock factory above returns, available to tests that
// need to hand listFilesAction a DIFFERENT listing for one call (a refresh that
// dropped a row). It cannot be shared with the factory itself — vi.mock is
// hoisted above every module-level const, so a factory referencing this would
// throw before the first test ran.
const FIXTURE = [
  { name: "notes", isDir: true, size: 0, modTime: 0 },
  { name: "backups", isDir: true, size: 0, modTime: 0 },
  { name: "world", isDir: true, size: 0, modTime: 0 },
  { name: "readme.txt", isDir: false, size: 120, modTime: 0 },
  { name: "todo.txt", isDir: false, size: 30, modTime: 0 },
  { name: "changelog.txt", isDir: false, size: 15, modTime: 0 },
];

function renderBrowser(props: { running?: boolean; levelName?: string } = {}) {
  return render(
    <ConfirmProvider>
      <PromptProvider>
        <FileBrowser id="srv1" {...props} />
      </PromptProvider>
    </ConfirmProvider>,
  );
}

// New Folder now goes through usePrompt's modal (Task 2) instead of
// window.prompt — open it, fill in the name, and confirm, in one helper so
// the three "same-folder refresh" tests below don't each re-derive the flow.
async function createFolder(name: string) {
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "New Folder" })); });
  await act(async () => {
    fireEvent.change(screen.getByLabelText("Folder name"), { target: { value: name } });
  });
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });
}

function selectRow(name: string, opts: { shiftKey?: boolean } = {}) {
  fireEvent.click(screen.getByRole("checkbox", { name: `Select ${name}` }), opts);
}

function openBulkDelete() {
  return act(async () => { fireEvent.click(screen.getByRole("button", { name: "Delete selected" })); });
}

function confirmBulkDelete() {
  return act(async () => { fireEvent.click(screen.getByRole("button", { name: "Delete" })); });
}

// Confirm.tsx renders the body as a single <p class="mono"> inside .modal —
// read it directly rather than through screen.getByText, since the body can
// (deliberately, per fix #5 below) repeat a name that's ALSO on screen as a
// row label, which getByText would reject as ambiguous.
function dialogBodyText(): string {
  return document.querySelector(".modal p")?.textContent ?? "";
}

beforeEach(() => vi.clearAllMocks());

describe("FileBrowser bulk delete", () => {
  it("measures every selected folder before offering to delete", async () => {
    renderBrowser();
    await act(async () => {});
    selectRow("notes");
    selectRow("backups");
    await openBulkDelete();

    expect(actions.statPathAction).toHaveBeenCalledWith("srv1", "notes");
    expect(actions.statPathAction).toHaveBeenCalledWith("srv1", "backups");
    // notes {files:3,dirs:0,bytes:300} + backups {files:5,dirs:1,bytes:700},
    // summed: 8 files, 1000 B. Dirs is 3, not 1: stat.dirs is strictly NESTED
    // content (statWalk never counts the root of its own walk), so the one
    // nested dir backups reports has to be added to the two selected folders
    // THEMSELVES — notes and backups are each one folder about to be
    // destroyed too. A version that only summed stat.dirs (1) would
    // undercount what's actually being deleted.
    expect(screen.getByText(/8 files/)).toBeTruthy();
    expect(screen.getByText(/3 folders/)).toBeTruthy();
    expect(screen.getByText(/1000 B/)).toBeTruthy();
    expect(actions.deleteFileAction).not.toHaveBeenCalled();
  });

  // "Delete selected" has no modal over it until confirm() actually opens
  // one — the Measuring… phase is a window where a fast second click could
  // otherwise start an independent measure/dialog cycle on top of the first.
  it("disables Delete selected for the whole bulk-delete span, so a second click during Measuring… can't start a duplicate cycle", async () => {
    let resolveStat!: (v: { stat: { files: number; dirs: number; bytes: number; truncated: boolean } }) => void;
    (actions.statPathAction as any).mockImplementationOnce(
      () => new Promise(res => { resolveStat = res; }),
    );
    renderBrowser();
    await act(async () => {});
    selectRow("notes");
    act(() => { fireEvent.click(screen.getByRole("button", { name: "Delete selected" })); });

    const btn = screen.getByRole("button", { name: "Working…" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    fireEvent.click(btn); // disabled -> the DOM itself won't dispatch a click handler call

    await act(async () => { resolveStat({ stat: { files: 1, dirs: 0, bytes: 1, truncated: false } }); });
    // Exactly one measure — a duplicate cycle would have called this twice.
    expect(actions.statPathAction).toHaveBeenCalledTimes(1);
  });

  // The old copy for this branch prefixed "more than " onto the numbers, which
  // does not distribute over a comma list in English and read the trailing
  // folder/byte counts as exact (files.ts's folderDeleteBody doc explains the
  // incident). The dialog reuses folderDeleteBody verbatim for the bulk sum —
  // asserting on ITS wording, not a re-invented "more than", is what proves
  // the reuse actually happened rather than a parallel (and possibly
  // regressed) implementation.
  it("treats an incompletely measured folder as a lower bound for the whole sum, not the sum itself", async () => {
    (actions.statPathAction as any)
      .mockResolvedValueOnce({ stat: { files: 3, dirs: 0, bytes: 300, truncated: false } }) // notes
      .mockResolvedValueOnce({ stat: { files: 5, dirs: 1, bytes: 700, truncated: true } }); // backups: walk stopped early
    renderBrowser();
    await act(async () => {});
    selectRow("notes");
    selectRow("backups");
    await openBulkDelete();

    expect(screen.getByText(/could not finish measuring/i)).toBeTruthy();
    expect(screen.getByText(/not a total/i)).toBeTruthy();
    // The gate tightens too — an unfinished walk is not a small, safe delete.
    expect((screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("demands confirmation text when the selection includes a dangerous folder", async () => {
    renderBrowser();
    await act(async () => {});
    selectRow("world"); // matches files.ts's DANGEROUS name regex
    selectRow("readme.txt"); // …and a second entry, so there is no single name to ask for
    await openBulkDelete();

    const confirmBtn = screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement;
    expect(confirmBtn.disabled).toBe(true);
    fireEvent.change(screen.getByPlaceholderText("delete"), { target: { value: "delete" } });
    expect((screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(false);
  });

  // Deleting `world` from the row menu has always demanded the word "world".
  // Selecting only `world` and using Delete selected demanded "delete" — the
  // same irreversible act behind a weaker word, and specifically the weaker
  // word: "delete" is what a bulk-deleting owner types reflexively, while the
  // folder's own name is what makes them look at what they picked. Which door
  // they came through must not change the gate.
  it("asks for the folder's own name when the selection is exactly one folder, same as the row menu does", async () => {
    renderBrowser();
    await act(async () => {});
    selectRow("world");
    await openBulkDelete();

    expect(screen.getByPlaceholderText("world")).toBeTruthy();
    expect(screen.queryByPlaceholderText("delete")).toBeNull();
    // The generic word is not accepted for it.
    fireEvent.change(screen.getByPlaceholderText("world"), { target: { value: "delete" } });
    expect((screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(screen.getByPlaceholderText("world"), { target: { value: "world" } });
    expect((screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("tightens the gate when any measurement failed", async () => {
    // Not measuring is not permission to guess, and it must not silently drop
    // the unmeasurable folder from the count either — the whole selection
    // moves to the "we don't know" branch.
    // The fixture's error string is deliberately unrelated to the dialog's
    // own "could not measure" copy — statPathAction discards the raw error
    // text today, but a fixture that happened to echo the dialog's own
    // wording would make the assertion below pass even if a future change
    // started surfacing the raw error instead of the dialog's own gate copy.
    (actions.statPathAction as any)
      .mockResolvedValueOnce({ stat: { files: 3, dirs: 0, bytes: 300, truncated: false } }) // notes
      .mockResolvedValueOnce({ error: "upstream 503" }); // backups
    renderBrowser();
    await act(async () => {});
    selectRow("notes");
    selectRow("backups");
    await openBulkDelete();

    expect(screen.getByText(/could not measure/i)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("deletes every selected entry and reports what actually went", async () => {
    renderBrowser();
    await act(async () => {});
    selectRow("notes"); // folder, measured small and safe -> no requireText
    selectRow("readme.txt");
    selectRow("todo.txt");
    await openBulkDelete();
    // Small selection, nothing dangerous/truncated/unmeasured -> Delete is
    // enabled without typing anything.
    expect((screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(false);
    await confirmBulkDelete();

    expect(actions.deleteFileAction).toHaveBeenCalledTimes(3);
    expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "notes");
    expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "readme.txt");
    expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "todo.txt");
    // Selection clears after a successful delete — the bulk bar disappears.
    expect(screen.queryByRole("button", { name: "Delete selected" })).toBeNull();
  });

  it("keeps the failures visible when some deletions fail", async () => {
    // Three selected, the middle one fails. A silent partial success — the
    // list simply reloads and looks fine — is the worst outcome: the owner
    // has no way to tell two things vanished and one survived.
    (actions.deleteFileAction as any)
      .mockResolvedValueOnce({ ok: true })                       // readme.txt
      .mockResolvedValueOnce({ error: "Could not delete" })      // todo.txt
      .mockResolvedValueOnce({ ok: true });                      // changelog.txt
    renderBrowser();
    await act(async () => {});
    selectRow("readme.txt");
    selectRow("todo.txt");
    selectRow("changelog.txt");
    await openBulkDelete();
    await confirmBulkDelete();

    expect(actions.deleteFileAction).toHaveBeenCalledTimes(3);
    const failureMsg = screen.getByText(/Failed:/i);
    expect(failureMsg.textContent).toMatch(/Deleted 2 of 3/i);
    // Names the failed path specifically, not just a count.
    expect(failureMsg.textContent).toMatch(/todo\.txt/);
    // ...and does not also (wrongly) name a path that actually succeeded.
    expect(failureMsg.textContent).not.toMatch(/readme\.txt/);
    expect(failureMsg.textContent).not.toMatch(/changelog\.txt/);
  });

  it("keeps a failed reload on screen instead of overwriting it with the delete result", async () => {
    // The deletes themselves can succeed while the RELOAD that follows fails
    // (a network blip right after) — load() already put its own error into
    // `msg`; unconditionally setting "Deleted 1 item" over that would tell
    // the owner the list is current when it might still show the deleted
    // row.
    (actions.listFilesAction as any)
      .mockResolvedValueOnce({
        entries: [
          { name: "notes", isDir: true, size: 0, modTime: 0 },
          { name: "backups", isDir: true, size: 0, modTime: 0 },
          { name: "world", isDir: true, size: 0, modTime: 0 },
          { name: "readme.txt", isDir: false, size: 120, modTime: 0 },
          { name: "todo.txt", isDir: false, size: 30, modTime: 0 },
          { name: "changelog.txt", isDir: false, size: 15, modTime: 0 },
        ],
      }) // initial mount
      .mockResolvedValueOnce({ error: "reload failed" }); // post-delete reload
    renderBrowser();
    await act(async () => {});
    selectRow("readme.txt");
    await openBulkDelete();
    await confirmBulkDelete();

    expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "readme.txt");
    expect(screen.getByText("reload failed")).toBeTruthy();
    expect(screen.queryByText(/Deleted 1 item/)).toBeNull();
  });

  it("still reports the delete when the owner declines the refresh to keep unsaved edits", async () => {
    // The other side of the reload guard above. load() returns falsy for TWO
    // reasons — a failed fetch (which sets its own error, above) and a
    // CANCELLED unsaved-changes prompt (which sets nothing). Open a file, type
    // in it, delete a row, confirm, then click Cancel to protect the edits:
    // the deletes have already run, the list never refreshes, and the guard
    // suppressed the only sentence that said so. Deleted rows still on screen
    // and total silence is the "silent partial success reads as complete
    // success" failure this slice names as its worst outcome, reached from
    // the other direction.
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("readme.txt")); });
    const textarea = screen.getByLabelText(/Edit readme\.txt/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "half-written" } }); });

    selectRow("todo.txt");
    await openBulkDelete();
    await confirmBulkDelete();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "todo.txt");
    const msg = screen.getByText(/Deleted 1 item/);
    // …and says the list under it is stale, since the delete it just reported
    // is not reflected there.
    expect(msg.textContent).toMatch(/not refreshed/i);
  });

  // Review fix #4 (2026-08-13): the FIRST version of bulkDelete resolved the
  // selection against `visibleEntries` (filtered by the search box) instead
  // of the full `entries` — every test above happens to select rows while no
  // filter is active, so all eight passed anyway. Reverting the fix (back to
  // `visibleEntries.filter`) leaves this test the ONLY one that fails.
  it("resolves the selection against the full listing, not just what the current filter shows", async () => {
    renderBrowser();
    await act(async () => {});
    selectRow("readme.txt");
    selectRow("todo.txt");
    // Filter down to hide todo.txt WHILE it stays selected — selection
    // survives a filter change by design.
    fireEvent.change(screen.getByPlaceholderText(/filter this folder/i), { target: { value: "readme" } });
    expect(screen.queryByRole("checkbox", { name: "Select todo.txt" })).toBeNull();

    await openBulkDelete();
    // Fix #5: the dialog names what it's about to destroy, including the
    // entry the current filter is hiding — an owner reading only the screen
    // in front of them would otherwise never see "todo.txt" mentioned at all.
    const body = dialogBodyText();
    expect(body).toMatch(/readme\.txt/);
    expect(body).toMatch(/todo\.txt/);
    await confirmBulkDelete();

    expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "readme.txt");
    expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "todo.txt");
  });

  // Review fix #5's truncation: a dialog is not the place to enumerate
  // dozens of names, but the "+N more" tail has to still be honest about how
  // many there are.
  it("truncates the named selection past a handful, but discloses how many more there are", async () => {
    renderBrowser();
    await act(async () => {});
    // All 6 fixture entries — over selectionNames' default max of 5.
    for (const name of ["notes", "backups", "world", "readme.txt", "todo.txt", "changelog.txt"]) {
      selectRow(name);
    }
    await openBulkDelete();
    const body = dialogBodyText();
    expect(body).toMatch(/\+1 more/);
  });

  // --- Selection mechanics (not in the brief's six, but load-bearing for the
  // gate above: a select-all that ALSO grabs hidden rows, or a Shift+click
  // that only works in one direction, would silently change WHAT is measured
  // and deleted by the tests above without failing them). ---

  it("select-all selects only the entries the current filter shows, not what it hides", async () => {
    renderBrowser();
    await act(async () => {});
    fireEvent.change(screen.getByPlaceholderText(/filter this folder/i), { target: { value: "txt" } });
    // …and says so in its own label while the filter is on.
    fireEvent.click(screen.getByRole("checkbox", { name: "Select all shown" }));
    expect(screen.getByText("3 selected")).toBeTruthy();

    // Clear the filter to inspect rows that were never on screen for select-all.
    fireEvent.change(screen.getByPlaceholderText(/filter this folder/i), { target: { value: "" } });
    expect((screen.getByRole("checkbox", { name: "Select notes" }) as HTMLInputElement).checked).toBe(false);
    expect((screen.getByRole("checkbox", { name: "Select backups" }) as HTMLInputElement).checked).toBe(false);
    expect((screen.getByRole("checkbox", { name: "Select readme.txt" }) as HTMLInputElement).checked).toBe(true);
  });

  it("says how many of the selected rows the filter is hiding", async () => {
    // "2 selected" over one visible checkbox is not wrong — the selection
    // genuinely survives a filter change, and bulkDelete genuinely deletes
    // all of it (that is fix #4's whole point) — but the owner reading the
    // screen cannot see where the second one went. The bar says it.
    renderBrowser();
    await act(async () => {});
    selectRow("readme.txt");
    selectRow("todo.txt");
    fireEvent.change(screen.getByPlaceholderText(/filter this folder/i), { target: { value: "readme" } });

    expect(screen.getByText("2 selected")).toBeTruthy();
    expect(screen.getByText(/1 hidden by the filter/)).toBeTruthy();

    // Nothing hidden -> no note at all, rather than a "0 hidden" that trains
    // the eye to skip the line.
    fireEvent.change(screen.getByPlaceholderText(/filter this folder/i), { target: { value: "" } });
    expect(screen.queryByText(/hidden by the filter/)).toBeNull();
  });

  it("Shift+click selects the range between the last touched row and this one, in either direction", async () => {
    // The list renders sorted by name (the default), folders first: alphabetically
    // that's backups, notes, world — "notes" is the row BETWEEN the other two, not
    // before both of them, so the endpoints of each range below are backups/world.
    renderBrowser();
    await act(async () => {});
    // Downward: backups -> world, spanning notes in between.
    selectRow("backups");
    selectRow("world", { shiftKey: true });
    expect((screen.getByRole("checkbox", { name: "Select backups" }) as HTMLInputElement).checked).toBe(true);
    expect((screen.getByRole("checkbox", { name: "Select notes" }) as HTMLInputElement).checked).toBe(true);
    expect((screen.getByRole("checkbox", { name: "Select world" }) as HTMLInputElement).checked).toBe(true);
    expect((screen.getByRole("checkbox", { name: "Select readme.txt" }) as HTMLInputElement).checked).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "Clear" }));

    // Upward: world -> backups, same span in reverse.
    selectRow("world");
    selectRow("backups", { shiftKey: true });
    expect((screen.getByRole("checkbox", { name: "Select backups" }) as HTMLInputElement).checked).toBe(true);
    expect((screen.getByRole("checkbox", { name: "Select notes" }) as HTMLInputElement).checked).toBe(true);
    expect((screen.getByRole("checkbox", { name: "Select world" }) as HTMLInputElement).checked).toBe(true);
  });

  // Review fix #6: load()'s `if (p !== path)` guard is the ONLY thing
  // stopping a name selected in one folder from resolving against a
  // DIFFERENT folder's listing after navigating — a cross-folder mis-delete
  // with no undo. A code trace isn't enough proof for that failure mode.
  describe("selection lifecycle across navigation", () => {
    it("clears the selection when navigating to a different folder", async () => {
      renderBrowser();
      await act(async () => {});
      selectRow("readme.txt");
      expect(screen.getByText("1 selected")).toBeTruthy();

      // "notes/" is a real folder row — clicking its name navigates into it,
      // a genuine folder change (path "" -> "notes"). The fixture's
      // listFilesAction returns the SAME entries regardless of path, so
      // "readme.txt" still exists as a row afterward — the point is that its
      // checkbox is no longer CHECKED, not that the row vanished.
      await act(async () => { fireEvent.click(screen.getByText("notes/")); });

      expect(screen.queryByText(/selected/)).toBeNull();
      expect((screen.getByRole("checkbox", { name: "Select readme.txt" }) as HTMLInputElement).checked).toBe(false);
    });

    it("keeps the selection across a same-folder refresh, e.g. creating a new folder", async () => {
      renderBrowser();
      await act(async () => {});
      selectRow("readme.txt");
      expect(screen.getByText("1 selected")).toBeTruthy();

      // New Folder reloads the CURRENT path ("") — not a folder change.
      await createFolder("fresh-dir");

      expect(screen.getByText("1 selected")).toBeTruthy();
      expect((screen.getByRole("checkbox", { name: "Select readme.txt" }) as HTMLInputElement).checked).toBe(true);
    });

    // …but "keeps the selection" must not mean "keeps names that are GONE".
    // A same-folder refresh is exactly how a selected entry disappears:
    // rename/copy/delete/upload all reload the current path. The bar counts
    // the raw Set, so a stale name kept counting a row nobody can see —
    // "2 selected" over one checkbox, and a bulk delete resolving to one
    // entry. The dialog stayed honest; the number the owner read before
    // clicking traced to nothing.
    it("drops a selected name the refreshed listing no longer contains", async () => {
      (actions.listFilesAction as any)
        .mockResolvedValueOnce({ entries: FIXTURE })                                     // mount
        .mockResolvedValueOnce({ entries: FIXTURE.filter(e => e.name !== "readme.txt") }); // post-refresh
      renderBrowser();
      await act(async () => {});
      selectRow("readme.txt");
      selectRow("todo.txt");
      expect(screen.getByText("2 selected")).toBeTruthy();

      await createFolder("fresh-dir");

      expect(screen.queryByRole("checkbox", { name: "Select readme.txt" })).toBeNull();
      expect(screen.getByText("1 selected")).toBeTruthy();
      expect((screen.getByRole("checkbox", { name: "Select todo.txt" }) as HTMLInputElement).checked).toBe(true);
    });

    // The same staleness taken to its end: when EVERY selected name is gone,
    // the bar used to sit there reading "2 selected" over a list containing
    // neither, with a "Delete selected" button whose handler returned before
    // opening a dialog, printing nothing and changing nothing — no way to
    // tell a failure from an ignored click.
    it("takes the bulk bar down when a refresh removes every selected name", async () => {
      (actions.listFilesAction as any)
        .mockResolvedValueOnce({ entries: FIXTURE })
        .mockResolvedValueOnce({ entries: FIXTURE.filter(e => e.isDir) });
      renderBrowser();
      await act(async () => {});
      selectRow("readme.txt");
      selectRow("todo.txt");
      expect(screen.getByText("2 selected")).toBeTruthy();

      await createFolder("fresh-dir");

      expect(screen.queryByText(/\d+ selected/)).toBeNull();
      expect(screen.queryByRole("button", { name: "Delete selected" })).toBeNull();
    });
  });
});
