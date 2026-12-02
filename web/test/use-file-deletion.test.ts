import { describe, it, expect, vi, beforeEach } from "vitest";
import { createElement, type ReactNode } from "react";
import { renderHook, act, screen, fireEvent } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  deleteFileAction: vi.fn(async () => ({ ok: true })),
  statPathAction: vi.fn(async () => ({ stat: { files: 0, dirs: 0, bytes: 0, truncated: false } })),
}));

import { useFileDeletion } from "@/lib/useFileDeletion";
import { ConfirmProvider } from "@/components/ui";
import * as actions from "@/app/actions";

// A .ts file (per the brief), not .tsx — createElement instead of JSX for the
// same reason lib/useFileDeletion.ts itself uses it for the confirm() icon.
function Wrapper({ children }: { children: ReactNode }) {
  return createElement(ConfirmProvider, null, children);
}

// These tests call del()/bulkDelete() directly against the hook, skipping
// the row-menu clicks, checkboxes, and FileList/BulkBar rendering the full
// FileBrowser component tests need — that scaffolding is exactly what makes
// two properties awkward to isolate there: (1) that a FAILED measurement
// tightens del()'s gate rather than quietly permitting the delete, checked
// here by confirming deleteFileAction never fires while the dialog is
// unsatisfied, not just by reading a `disabled` attribute; and (2) that a
// truncated measurement on ANY one of several selected folders — not all of
// them, not the dangerous-name or >1000-files triggers exercised elsewhere —
// is enough by itself to make the combined bulk sum read as a lower bound.
// A real ConfirmProvider renders here (not a mocked confirm()): the actual
// contract under test is "the hook passes the failure through to a dialog
// that enforces it," and Confirm.tsx's own enforcement (disabled until the
// typed text matches) is part of what has to hold for that to be true.
function baseArgs(overrides: Partial<{
  path: string;
  entries: { name: string; isDir: boolean; size: number }[];
  selected: Set<string>;
  running: boolean;
  levelName: string | undefined;
}> = {}) {
  return {
    id: "srv1",
    path: overrides.path ?? "",
    entries: overrides.entries ?? [
      { name: "notes", isDir: true, size: 0 },
      { name: "backups", isDir: true, size: 0 },
      { name: "extras", isDir: true, size: 0 },
    ],
    selected: overrides.selected ?? new Set<string>(),
    clearSelection: vi.fn(),
    running: overrides.running ?? false,
    levelName: overrides.levelName,
    reloadThenReport: vi.fn(async () => "ok" as const),
    setMsg: vi.fn(),
  };
}

beforeEach(() => vi.clearAllMocks());

describe("useFileDeletion", () => {
  describe("del()", () => {
    it("a rejected measurement demands the folder's own name, and deleteFileAction never fires until it is typed", async () => {
      (actions.statPathAction as any).mockRejectedValueOnce(new Error("Failed to fetch"));
      const { result } = renderHook(() => useFileDeletion(baseArgs()), { wrapper: Wrapper });

      await act(async () => { result.current.del("notes", true); });

      const confirmBtn = screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement;
      expect(confirmBtn.disabled).toBe(true);
      // A click on a disabled button dispatches nothing (same DOM mechanism
      // the bulk-delete component test relies on for its "Working…" button)
      // — this is the actual behavioral proof that the failure REFUSES the
      // delete, not just a UI attribute that happens to read `true`.
      fireEvent.click(confirmBtn);
      expect(actions.deleteFileAction).not.toHaveBeenCalled();

      fireEvent.change(screen.getByPlaceholderText("notes"), { target: { value: "notes" } });
      expect((screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(false);
      await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Delete" })); });
      expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "notes");
    });

    it("an explicit measurement error ({error}, not a thrown rejection) tightens the same way, not just the transport-failure path", async () => {
      (actions.statPathAction as any).mockResolvedValueOnce({ error: "upstream 503" });
      const { result } = renderHook(() => useFileDeletion(baseArgs()), { wrapper: Wrapper });

      await act(async () => { result.current.del("backups", true); });

      expect((screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(true);
      expect(actions.deleteFileAction).not.toHaveBeenCalled();
    });
  });

  describe("bulkDelete()", () => {
    it("a truncated measurement on ANY one selected folder — the other two fully measured, small, and undangerous — still makes the combined sum a lower bound", async () => {
      // notes and backups measure completely; only extras' walk stopped
      // early. Order matters: mockResolvedValueOnce is consumed in CALL
      // order, which follows entries' order (notes, backups, extras) since
      // bulkDelete resolves dirEntries from the full listing.
      (actions.statPathAction as any)
        .mockResolvedValueOnce({ stat: { files: 2, dirs: 0, bytes: 200, truncated: false } }) // notes
        .mockResolvedValueOnce({ stat: { files: 1, dirs: 0, bytes: 100, truncated: false } }) // backups
        .mockResolvedValueOnce({ stat: { files: 1, dirs: 0, bytes: 50, truncated: true } });  // extras

      const args = baseArgs({ selected: new Set(["notes", "backups", "extras"]) });
      const { result } = renderHook(() => useFileDeletion(args), { wrapper: Wrapper });

      await act(async () => { result.current.bulkDelete(); });

      // Small combined total (4 files, 350 B) and no dangerous name in the
      // selection — without the truncation this would be a plain
      // click-through dialog (see the mirror "does NOT demand…" case in the
      // component test file). Truncating just ONE of the three is enough to
      // flip it.
      expect(screen.getByText(/could not finish measuring/i)).toBeTruthy();
      const confirmBtn = screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement;
      expect(confirmBtn.disabled).toBe(true);
      expect(actions.deleteFileAction).not.toHaveBeenCalled();

      // Three selected, not one folder -> the generic word, not a name.
      fireEvent.change(screen.getByPlaceholderText("delete"), { target: { value: "delete" } });
      await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Delete" })); });

      // …and the delete loop still covers the WHOLE selection, not just the
      // truncated folder that triggered the tightened gate.
      expect(actions.deleteFileAction).toHaveBeenCalledTimes(3);
      expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "notes");
      expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "backups");
      expect(actions.deleteFileAction).toHaveBeenCalledWith("srv1", "extras");
    });
  });

  // S2b-2b Task 5 review round 2: del() and bulkDelete() each refuse to
  // start while the OTHER's busy flag is already set
  // (`if (deleteBusy || bulkBusy) return;` in both functions) — the actual
  // guarantee behind FileBrowser's UI-level `disabled` gating, not merely a
  // presentation detail a component test could stand in for. Nothing above
  // exercised those two early returns: every test in this file calls del()
  // OR bulkDelete(), never both concurrently.
  describe("del() and bulkDelete() refuse to run concurrently", () => {
    it("del() does nothing while a bulkDelete() measurement is still in flight", async () => {
      (actions.statPathAction as any).mockImplementationOnce(
        () => new Promise(() => {}), // never resolves — bulkBusy stays true for the rest of this test
      );
      const args = baseArgs({ selected: new Set(["notes"]) });
      const { result } = renderHook(() => useFileDeletion(args), { wrapper: Wrapper });

      act(() => { result.current.bulkDelete(); });
      expect(result.current.bulkBusy).toBe(true);

      // A second, independent call while the first is mid-measurement.
      await act(async () => { await result.current.del("backups", true); });

      // del() must have done NOTHING: no measurement of its own, no dialog,
      // no delete, and its own flag never flipped.
      expect(actions.statPathAction).toHaveBeenCalledTimes(1); // only bulkDelete's own call, for "notes"
      expect(screen.queryByRole("heading", { name: /Delete backups\?/ })).toBeNull();
      expect(actions.deleteFileAction).not.toHaveBeenCalled();
      expect(result.current.deleteBusy).toBe(false);
    });

    it("bulkDelete() does nothing while a single del() measurement is still in flight", async () => {
      (actions.statPathAction as any).mockImplementationOnce(
        () => new Promise(() => {}), // never resolves — deleteBusy stays true for the rest of this test
      );
      const args = baseArgs({ selected: new Set(["backups"]) });
      const { result } = renderHook(() => useFileDeletion(args), { wrapper: Wrapper });

      act(() => { result.current.del("notes", true); });
      expect(result.current.deleteBusy).toBe(true);

      await act(async () => { await result.current.bulkDelete(); });

      // bulkDelete() must have done NOTHING: no measurement of "backups", no
      // dialog, no clearSelection call, and its own flag never flipped.
      expect(actions.statPathAction).toHaveBeenCalledTimes(1); // only del()'s own call, for "notes"
      expect(actions.deleteFileAction).not.toHaveBeenCalled();
      expect(args.clearSelection).not.toHaveBeenCalled();
      expect(result.current.bulkBusy).toBe(false);
    });
  });
});
