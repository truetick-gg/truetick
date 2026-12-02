import { describe, it, expect, vi, beforeEach } from "vitest";
import { createRef } from "react";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  readFileAction: vi.fn(async () => ({ content: "motd=hi" })),
  writeFileAction: vi.fn(async () => ({ ok: true })),
}));

import { FileEditor, type FileEditorHandle } from "@/components/files/FileEditor";
import { ConfirmProvider } from "@/components/ui";
import * as actions from "@/app/actions";

function renderEditor() {
  const ref = createRef<FileEditorHandle>();
  const onOpenChange = vi.fn();
  const onError = vi.fn();
  const utils = render(
    <ConfirmProvider>
      <FileEditor ref={ref} id="srv1" expanded={false} onOpenChange={onOpenChange} onError={onError} />
    </ConfirmProvider>,
  );
  return { ref, onOpenChange, onError, ...utils };
}

beforeEach(() => vi.clearAllMocks());

describe("FileEditor", () => {
  it("marks dirty as soon as the content is edited", async () => {
    const { ref } = renderEditor();
    await act(async () => { await ref.current!.openFile("server.properties"); });
    expect(ref.current!.isDirty()).toBe(false);

    const textarea = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "motd=edited" } }); });
    expect(ref.current!.isDirty()).toBe(true);
  });

  it("clears the dirty flag once a save succeeds", async () => {
    const { ref } = renderEditor();
    await act(async () => { await ref.current!.openFile("server.properties"); });
    const textarea = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "motd=edited" } }); });
    expect(ref.current!.isDirty()).toBe(true);

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /save/i })); });
    expect(ref.current!.isDirty()).toBe(false);
    expect(screen.getByText("Saved")).toBeTruthy();
    expect(actions.writeFileAction).toHaveBeenCalledWith("srv1", "server.properties", "motd=edited");
  });

  it("opens a too-large file read-only: no textarea, no Save button, never dirty", async () => {
    (actions.readFileAction as unknown as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      content: "",
      truncated: true,
    });
    const { ref } = renderEditor();
    await act(async () => { await ref.current!.openFile("huge.log"); });

    expect(screen.getByText(/huge\.log/)).toBeTruthy();
    expect(screen.getByText(/too large to edit/i)).toBeTruthy();
    expect(screen.queryByLabelText(/Edit huge\.log/i)).toBeNull();
    expect(screen.queryByRole("button", { name: /save/i })).toBeNull();
    expect(ref.current!.isDirty()).toBe(false);
  });

  // Whole-branch review (Critical, C1) — defense in depth: FileBrowser's own
  // id-triggered effect is the PRIMARY fix (closing this editor on any
  // outcome but "cancelled" once a server switch is detected), but this
  // component is the only place that actually knows which server its open
  // content came from. Recording that at open time and refusing to save
  // once it no longer matches the current `id` prop catches any path that
  // reaches this editor with a stale id — a caller bug, a future refactor of
  // FileBrowser's own guard — without depending on that caller having gotten
  // its own half right.
  it("refuses to save once the id it was opened for no longer matches the current id (defense in depth)", async () => {
    const { ref, rerender } = renderEditor();
    await act(async () => { await ref.current!.openFile("server.properties"); });
    const textarea = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "edited on A" } }); });

    // A live `id` prop change on the SAME instance — the exact shape
    // ServerSections produces on a server switch, with none of
    // FileBrowser's own coordinating close() logic in between.
    rerender(
      <ConfirmProvider>
        <FileEditor ref={ref} id="serverB" expanded={false} onOpenChange={vi.fn()} onError={vi.fn()} />
      </ConfirmProvider>,
    );

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /save/i })); });

    expect(actions.writeFileAction).not.toHaveBeenCalled();
    expect(screen.getByText(/reopen/i)).toBeTruthy();
  });

  // Whole-branch review round 6 (H3/H5, Important): a DIFFERENT door into the
  // same class of bug as the test above — that one covers save() refusing a
  // file already open when the id changed; this one covers openFile() itself
  // still IN FLIGHT when the id changes. FileBrowser's switch effect closes
  // this editor the instant a switch is detected, but a click on server A
  // just before the switch can already have kicked off openFile() — with
  // readFileAction still pending when the id moves on. Before this fix, that
  // late read reopened the editor anyway, feeding FileBrowser's `openName` a
  // path that only ever existed on server A while `id` already named B —
  // and `openName` feeds useFileMutations' rename()/copy() identity checks,
  // so a rename attempted on B could match that stale path and destroy A's
  // unsaved edits as a side effect of a gesture that had nothing to do with
  // them.
  it("does not reopen with a late read fetched for the OLD id, once the id has already moved on", async () => {
    let resolveRead!: (v: { content?: string; error?: string; truncated?: boolean }) => void;
    const pendingRead = new Promise<{ content?: string; error?: string; truncated?: boolean }>(res => { resolveRead = res; });
    (actions.readFileAction as unknown as ReturnType<typeof vi.fn>).mockReturnValueOnce(pendingRead);

    const { ref, rerender } = renderEditor();
    let openPromise!: Promise<void>;
    act(() => { openPromise = ref.current!.openFile("secret.txt"); });

    // The id moves on WHILE the read is still in flight — the exact shape
    // ServerSections produces on a switch.
    rerender(
      <ConfirmProvider>
        <FileEditor ref={ref} id="serverB" expanded={false} onOpenChange={vi.fn()} onError={vi.fn()} />
      </ConfirmProvider>,
    );

    await act(async () => {
      resolveRead({ content: "secret content from A" });
      await openPromise;
    });

    // The stale read must not reopen the editor at all — content fetched
    // for server A must never land under server B's id.
    expect(screen.queryByLabelText(/Edit secret\.txt/i)).toBeNull();
    expect(ref.current!.isDirty()).toBe(false);
  });

  it("registers a beforeunload warning only while edits are pending", async () => {
    const addSpy = vi.spyOn(window, "addEventListener");
    const removeSpy = vi.spyOn(window, "removeEventListener");
    const { ref } = renderEditor();
    await act(async () => { await ref.current!.openFile("server.properties"); });
    expect(addSpy).not.toHaveBeenCalledWith("beforeunload", expect.any(Function));

    const textarea = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "motd=edited" } }); });
    expect(addSpy).toHaveBeenCalledWith("beforeunload", expect.any(Function));

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /save/i })); });
    expect(removeSpy).toHaveBeenCalledWith("beforeunload", expect.any(Function));
  });
});
