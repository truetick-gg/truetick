import { describe, it, expect, vi, beforeEach } from "vitest";
import { createElement, type ReactNode } from "react";
import { renderHook, act, screen, fireEvent } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  // newFile() (S2b-2c Task 3) now calls createFileAction, the exclusive-
  // create wrapper — NOT writeFileAction, which overwrites in place.
  // writeFileAction stays mocked here only because it is still imported by
  // FileEditor's Save path in other suites; this hook no longer calls it.
  writeFileAction: vi.fn(async () => ({ ok: true })),
  createFileAction: vi.fn(async () => ({ ok: true })),
  mkdirAction: vi.fn(async () => ({ ok: true })),
  renameFileAction: vi.fn(async () => ({ ok: true })),
  copyFileAction: vi.fn(async () => ({ ok: true })),
}));

import { useFileMutations } from "@/lib/useFileMutations";
import { ConfirmProvider, PromptProvider } from "@/components/ui";
import * as actions from "@/app/actions";

// Both providers, same reason use-file-deletion.test.ts/use-file-upload.test.ts
// use a real ConfirmProvider rather than a mocked confirm(): the contract under
// test is "mutationBusy tracks the real dialog lifecycle", which only a real
// Prompt/Confirm can exercise.
function Wrapper({ children }: { children: ReactNode }) {
  return createElement(ConfirmProvider, null, createElement(PromptProvider, null, children));
}

function baseArgs(overrides: Partial<{
  openName: string | null;
  takenNames: Set<string>;
  dirNames: Set<string>;
  editorRef: { current: { isDirty: () => boolean; openFile: (fp: string) => Promise<void>; forceOpen: (fp: string, content: string, truncated: boolean) => void; close: () => void } | null };
  reloadThenReport: () => Promise<"ok" | "cancelled" | "failed">;
  silentReload: () => Promise<void>;
}> = {}) {
  return {
    id: "srv1",
    path: "",
    openName: overrides.openName ?? null,
    editorRef: overrides.editorRef ?? { current: null },
    reloadThenReport: overrides.reloadThenReport ?? vi.fn(async () => "ok" as const),
    silentReload: overrides.silentReload ?? vi.fn(async () => {}),
    setMsg: vi.fn(),
    takenNames: overrides.takenNames ?? new Set<string>(),
    dirNames: overrides.dirNames ?? new Set<string>(),
  };
}

beforeEach(() => vi.clearAllMocks());

// S2b-2b Task 5 review round 2: the first pass of this task closed the
// del()/bulkDelete()/uploadFiles gap but left rename()/copy()/newFile()/
// newFolder() contributing nothing to FileBrowser's `busy` — their own
// action+reload tail (after every prompt/confirm has resolved, with no
// modal left on screen) was exactly the kind of window this task exists to
// close. These tests pin down `mutationBusy`'s two load-bearing properties
// directly against the hook: it must stay false while ANY dialog these
// functions show is still open (setting it earlier would disable the very
// controls the dialog sits on top of), and it must come back to false on
// every exit, including the failure branches — a flag that never releases
// is as broken as one that never engages.
// S2b-2c Task 3: newFile() used to call writeFileAction("", the SAME call
// Save uses to overwrite an existing file — which is exactly wrong for a
// brand-new file, since WriteFile overwrites in place with no collision
// error at all. It now calls createFileAction, CreateFile's exclusive-
// create wrapper, so a race/stale-listing/bypassed-guard collision the live
// nameTakenError refusal (S2b-2b Task 1) cannot see is still caught
// server-side instead of silently truncating whatever was already there.
// writeFileAction stays exactly what it was — Save's own call
// (FileEditor.tsx) — and this test pins down that newFile() never reaches
// for it.
describe("useFileMutations newFile calls createFileAction, not writeFileAction", () => {
  it("newFile: delegates to createFileAction with the joined path and empty content", async () => {
    const args = baseArgs();
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.newFile(); });
    await screen.findByRole("heading", { name: "New file" });
    fireEvent.change(screen.getByLabelText("File name"), { target: { value: "hazelffa.sk" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });

    expect(actions.createFileAction).toHaveBeenCalledWith("srv1", "hazelffa.sk", "");
    expect(actions.writeFileAction).not.toHaveBeenCalled();
  });
});

describe("useFileMutations mutationBusy", () => {
  it("newFile: false while the prompt is open, true only once committed, false again after a successful create", async () => {
    let resolveWrite!: (v: { ok: boolean; error?: string }) => void;
    (actions.createFileAction as any).mockImplementationOnce(
      () => new Promise(res => { resolveWrite = res; }),
    );
    const args = baseArgs();
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.newFile(); });
    await screen.findByRole("heading", { name: "New file" });
    expect(result.current.mutationBusy).toBe(false);

    fireEvent.change(screen.getByLabelText("File name"), { target: { value: "readme.txt" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });

    // The prompt has closed; createFileAction is in flight with no modal on
    // screen — the exact gap the review found.
    expect(screen.queryByRole("heading", { name: "New file" })).toBeNull();
    expect(result.current.mutationBusy).toBe(true);

    await act(async () => { resolveWrite({ ok: true }); });
    expect(result.current.mutationBusy).toBe(false);
  });

  it("newFile: mutationBusy returns to false after a FAILED create, not just a successful one", async () => {
    (actions.createFileAction as any).mockResolvedValueOnce({ ok: false, error: "disk full" });
    const args = baseArgs();
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.newFile(); });
    await screen.findByRole("heading", { name: "New file" });
    fireEvent.change(screen.getByLabelText("File name"), { target: { value: "readme.txt" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });

    expect(args.setMsg).toHaveBeenCalledWith("disk full");
    // Whole-branch review I4: the server has just proven takenNames stale
    // (that's what a 409 from createFileAction means) — silentReload must
    // run before reporting, so a retry under the same name doesn't hit the
    // identical wall off the same stale snapshot.
    expect(args.silentReload).toHaveBeenCalled();
    expect(result.current.mutationBusy).toBe(false);
  });

  // The failure branch the review named explicitly: the CREATE itself
  // succeeds, but the reload that follows it is CANCELLED — the owner had
  // unsaved edits open elsewhere and declined "Discard unsaved changes?".
  // newFile()'s own `if (result !== "ok") return;` skips forceOpen in this
  // branch; mutationBusy must still come back to false either way, since
  // it's cleared by withBusy's `finally`, not by which branch ran.
  it("newFile: mutationBusy returns to false even when the post-create reload is cancelled", async () => {
    const args = baseArgs({ reloadThenReport: vi.fn(async () => "cancelled" as const) });
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.newFile(); });
    await screen.findByRole("heading", { name: "New file" });
    fireEvent.change(screen.getByLabelText("File name"), { target: { value: "readme.txt" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });

    expect(args.reloadThenReport).toHaveBeenCalled();
    expect(result.current.mutationBusy).toBe(false);
  });

  it("rename: false through the discard-confirm, the rename prompt, and the overwrite-confirm — true only once all three have resolved, false again after success", async () => {
    let resolveRename!: (v: { ok: boolean; error?: string }) => void;
    (actions.renameFileAction as any).mockImplementationOnce(
      () => new Promise(res => { resolveRename = res; }),
    );
    const editorRef = { current: { isDirty: () => true, openFile: vi.fn(), forceOpen: vi.fn(), close: vi.fn() } };
    const args = baseArgs({
      openName: "readme.txt",
      takenNames: new Set(["readme.txt", "old.txt"]),
      editorRef,
    });
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.rename("readme.txt", false); });

    // Gate 1: the discard-confirm (about the SOURCE, since it's open and dirty).
    await screen.findByText(/Renaming this file will lose them/);
    expect(result.current.mutationBusy).toBe(false);
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Discard" })); });

    // Gate 2: the rename prompt itself.
    await screen.findByRole("heading", { name: "Rename readme.txt" });
    expect(result.current.mutationBusy).toBe(false);
    fireEvent.change(screen.getByLabelText("Rename to"), { target: { value: "old.txt" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Rename" })); });

    // Gate 3: the destination overwrite-confirm ("old.txt" is taken).
    await screen.findByRole("heading", { name: "Overwrite old.txt?" });
    expect(result.current.mutationBusy).toBe(false);
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Overwrite" })); });

    // Every dialog has resolved — renameFileAction is the only thing left,
    // with nothing on screen. This is the window the review found open.
    expect(result.current.mutationBusy).toBe(true);

    await act(async () => { resolveRename({ ok: true }); });
    expect(result.current.mutationBusy).toBe(false);
  });

  // The other failure branch the review named explicitly: the action call
  // itself fails (not cancelled, not declined — it ran and errored).
  it("rename: mutationBusy returns to false after a FAILED rename, not only a successful one", async () => {
    (actions.renameFileAction as any).mockResolvedValueOnce({ ok: false, error: "disk error" });
    // No collision and no dirty open file here — isolates the action's own
    // failure from the two dialog gates already covered above.
    const args = baseArgs({ takenNames: new Set(["readme.txt"]) });
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.rename("readme.txt", false); });
    await screen.findByRole("heading", { name: "Rename readme.txt" });
    fireEvent.change(screen.getByLabelText("Rename to"), { target: { value: "renamed.txt" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Rename" })); });

    expect(actions.renameFileAction).toHaveBeenCalledWith("srv1", "readme.txt", "renamed.txt");
    expect(args.setMsg).toHaveBeenCalledWith("disk error");
    // I4, rename's half — see the newFile test above for the reasoning.
    // Deliberately silentReload, NOT reloadThenReport: reusing
    // reloadThenReport here would risk a second, contradictory "Discard
    // unsaved changes?" for edits the failed rename never touched — see
    // FileBrowser.tsx's silentReload doc comment.
    expect(args.silentReload).toHaveBeenCalled();
    expect(args.reloadThenReport).not.toHaveBeenCalled();
    expect(result.current.mutationBusy).toBe(false);
  });

  // I4's other two mutation functions — mkdir/copy share the exact same
  // stale-snapshot-on-409 shape as create/rename above.
  it("newFolder: silentReload runs before reporting a FAILED mkdir", async () => {
    (actions.mkdirAction as any).mockResolvedValueOnce({ ok: false, error: "a file or folder is already occupying this path" });
    const args = baseArgs();
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.newFolder(); });
    await screen.findByRole("heading", { name: "New folder" });
    fireEvent.change(screen.getByLabelText("Folder name"), { target: { value: "plugins" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });

    expect(args.silentReload).toHaveBeenCalled();
    expect(args.setMsg).toHaveBeenCalledWith("a file or folder is already occupying this path");
    expect(result.current.mutationBusy).toBe(false);
  });

  it("copy: silentReload runs before reporting a FAILED copy", async () => {
    (actions.copyFileAction as any).mockResolvedValueOnce({ ok: false, error: "disk full" });
    const args = baseArgs({ takenNames: new Set(["a.txt"]) });
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.copy("a.txt", false); });
    await screen.findByRole("heading", { name: "Copy a.txt" });
    fireEvent.change(screen.getByLabelText("Copy to"), { target: { value: "b.txt" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Copy" })); });

    expect(args.silentReload).toHaveBeenCalled();
    expect(args.setMsg).toHaveBeenCalledWith("disk full");
    expect(result.current.mutationBusy).toBe(false);
  });
});

// Whole-branch review, Important 2: rename() closed the editor only when the
// SOURCE was open (`if (openName === fp) …`); copy() never closed it at all.
// Neither guarded the DESTINATION, which is exactly what Task 2's
// confirmOverwrite made destructible — the owner confirms "Overwrite X?",
// the mutation replaces X on disk, and if X was open in the editor with
// unsaved edits, the editor keeps showing the PRE-mutation content. One Save
// from there silently undoes the very replace the owner just confirmed. The
// scenario in the brief is a restore-a-backup copy (server.properties.bak
// onto server.properties while server.properties is open and dirty) — a
// second dialog (load()'s own "Discard unsaved changes?") then contradicts
// the first ("Overwrite X?" already promised the replacement), and clicking
// Cancel there to protect the edits leaves the stale editor open. Closing
// the editor here, before reloadThenReport runs, sidesteps that contradictory
// second dialog entirely: a closed editor is never dirty, so load() has
// nothing left to ask about.
describe("useFileMutations closes the editor when the DESTINATION is the open file", () => {
  it("rename: closes the editor when the rename replaces the currently open file", async () => {
    (actions.renameFileAction as any).mockResolvedValueOnce({ ok: true });
    const editorRef = { current: { isDirty: () => false, openFile: vi.fn(), forceOpen: vi.fn(), close: vi.fn() } };
    const args = baseArgs({
      // "target.txt" is the DESTINATION, not the source being renamed — the
      // source-open case (`openName === fp`) is already covered above; this
      // isolates the destination-open case the review found missing.
      openName: "target.txt",
      takenNames: new Set(["source.txt", "target.txt"]),
      editorRef,
    });
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.rename("source.txt", false); });
    await screen.findByRole("heading", { name: "Rename source.txt" });
    fireEvent.change(screen.getByLabelText("Rename to"), { target: { value: "target.txt" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Rename" })); });

    await screen.findByRole("heading", { name: "Overwrite target.txt?" });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Overwrite" })); });

    expect(actions.renameFileAction).toHaveBeenCalledWith("srv1", "source.txt", "target.txt");
    expect(editorRef.current.close).toHaveBeenCalled();
  });

  it("copy: closes the editor when the copy replaces the currently open (and dirty) destination file — the restore-a-backup scenario", async () => {
    (actions.copyFileAction as any).mockResolvedValueOnce({ ok: true });
    const editorRef = { current: { isDirty: () => true, openFile: vi.fn(), forceOpen: vi.fn(), close: vi.fn() } };
    const args = baseArgs({
      openName: "server.properties",
      takenNames: new Set(["server.properties.bak", "server.properties"]),
      editorRef,
    });
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.copy("server.properties.bak", false); });
    await screen.findByRole("heading", { name: "Copy server.properties.bak" });
    fireEvent.change(screen.getByLabelText("Copy to"), { target: { value: "server.properties" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Copy" })); });

    await screen.findByRole("heading", { name: "Overwrite server.properties?" });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Overwrite" })); });

    expect(actions.copyFileAction).toHaveBeenCalledWith("srv1", "server.properties.bak", "server.properties");
    expect(editorRef.current.close).toHaveBeenCalled();
  });

  // The brief's "Consider naming it in confirmOverwrite" suggestion: the
  // owner is about to lose unsaved edits as a SIDE EFFECT of a replace they
  // asked for — the overwrite confirm is the one dialog that can say so
  // before it happens, rather than the owner finding out only after the
  // fact (or not at all, which was the bug this whole item fixes).
  it("copy: the Overwrite confirm names the open-with-unsaved-edits consequence when the destination is dirty", async () => {
    const editorRef = { current: { isDirty: () => true, openFile: vi.fn(), forceOpen: vi.fn(), close: vi.fn() } };
    const args = baseArgs({
      openName: "server.properties",
      takenNames: new Set(["server.properties.bak", "server.properties"]),
      editorRef,
    });
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.copy("server.properties.bak", false); });
    await screen.findByRole("heading", { name: "Copy server.properties.bak" });
    fireEvent.change(screen.getByLabelText("Copy to"), { target: { value: "server.properties" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Copy" })); });

    await screen.findByRole("heading", { name: "Overwrite server.properties?" });
    expect(screen.getByText(/unsaved edits/i)).toBeTruthy();
  });

  it("copy: the Overwrite confirm does NOT claim unsaved edits when the destination is open but clean", async () => {
    const editorRef = { current: { isDirty: () => false, openFile: vi.fn(), forceOpen: vi.fn(), close: vi.fn() } };
    const args = baseArgs({
      openName: "server.properties",
      takenNames: new Set(["server.properties.bak", "server.properties"]),
      editorRef,
    });
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.copy("server.properties.bak", false); });
    await screen.findByRole("heading", { name: "Copy server.properties.bak" });
    fireEvent.change(screen.getByLabelText("Copy to"), { target: { value: "server.properties" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Copy" })); });

    await screen.findByRole("heading", { name: "Overwrite server.properties?" });
    expect(screen.queryByText(/unsaved edits/i)).toBeNull();
  });

  it("copy: does NOT close the editor when copying onto a name that is not the open file", async () => {
    (actions.copyFileAction as any).mockResolvedValueOnce({ ok: true });
    const editorRef = { current: { isDirty: () => true, openFile: vi.fn(), forceOpen: vi.fn(), close: vi.fn() } };
    const args = baseArgs({
      openName: "unrelated-open-file.txt",
      takenNames: new Set(["a.txt", "b.txt"]),
      editorRef,
    });
    const { result } = renderHook(() => useFileMutations(args), { wrapper: Wrapper });

    act(() => { result.current.copy("a.txt", false); });
    await screen.findByRole("heading", { name: "Copy a.txt" });
    fireEvent.change(screen.getByLabelText("Copy to"), { target: { value: "b.txt" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Copy" })); });

    await screen.findByRole("heading", { name: "Overwrite b.txt?" });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Overwrite" })); });

    expect(actions.copyFileAction).toHaveBeenCalledWith("srv1", "a.txt", "b.txt");
    expect(editorRef.current.close).not.toHaveBeenCalled();
  });
});
