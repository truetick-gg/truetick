import { describe, it, expect } from "vitest";
import { render, screen, fireEvent, waitFor, act, cleanup } from "@testing-library/react";
import { PromptProvider, usePrompt } from "@/components/ui/Prompt";

// usePrompt replaces window.prompt for the file browser's New Folder / New
// File / Rename / Copy inputs (Task 2). window.prompt accepts anything and
// hands the caller a raw string to validate AFTER the dialog has already
// closed — which is exactly how a pasted Skript body became a directory tree
// on firsmp (2026-07-27, see web/lib/files.ts entryNameError). This
// primitive validates the field WHILE it is still open, live as the value
// changes, and gates confirmation on it — the thing window.prompt cannot do.

function Harness({ opts, onResult }: { opts: any; onResult: (v: string | null) => void }) {
  const prompt = usePrompt();
  return <button onClick={async () => onResult(await prompt(opts))}>open</button>;
}
function setup(opts: any) {
  const results: (string | null)[] = [];
  render(
    <PromptProvider>
      <Harness opts={opts} onResult={(v) => results.push(v)} />
    </PromptProvider>,
  );
  fireEvent.click(screen.getByText("open"));
  return results;
}

describe("usePrompt", () => {
  it("blocks confirmation while the value is invalid, and says why", async () => {
    const results = setup({
      title: "New folder",
      confirmLabel: "Create",
      initial: "scripts/hazelffa.sk",
      validate: (v: string) =>
        v.includes("/") ? "Name can't contain / — create the folder first, then open it." : null,
    });
    const btn = await screen.findByText("Create");
    expect(btn).toBeDisabled();
    expect(screen.getByText(/Name can't contain \//)).toBeTruthy();

    // A disabled button does not dispatch a click in the DOM at all — unlike
    // window.prompt, which would already have handed the bad string back to
    // the caller by this point.
    fireEvent.click(btn);
    expect(results).toEqual([]);
  });

  it("resolves with the typed value once it validates", async () => {
    const results = setup({
      title: "New folder",
      label: "Name",
      confirmLabel: "Create",
      validate: (v: string) => (v.trim() ? null : "Name can't be empty."),
    });
    const input = await screen.findByLabelText("Name");
    fireEvent.change(input, { target: { value: "scripts" } });
    const btn = screen.getByText("Create");
    expect(btn).not.toBeDisabled();
    fireEvent.click(btn);
    await waitFor(() => expect(results).toEqual(["scripts"]));
  });

  it("resolves null on cancel and on Escape", async () => {
    const cancelResults = setup({ title: "New folder", validate: () => null });
    fireEvent.click(await screen.findByText("Cancel"));
    await waitFor(() => expect(cancelResults).toEqual([null]));

    // Two independent dialogs, not two open at once — clear the first
    // before opening the second so both "open" buttons and both "Cancel"
    // buttons don't collide in the same DOM.
    cleanup();

    const escResults = setup({ title: "New folder", validate: () => null });
    await screen.findByText("Cancel");
    act(() => {
      fireEvent.keyDown(window, { key: "Escape" });
    });
    await waitFor(() => expect(escResults).toEqual([null]));
  });

  it("resolves with the typed value when Enter is pressed on a valid value", async () => {
    // The mirror of "does not resolve twice if Enter is pressed on an
    // invalid value" below: that test would pass identically if the entire
    // Enter-handling branch were deleted, since a deleted branch also never
    // resolves. This is the half that actually exercises Enter-to-confirm.
    const results = setup({
      title: "New folder",
      label: "Name",
      validate: (v: string) => (v.trim() ? null : "Name can't be empty."),
    });
    const input = await screen.findByLabelText("Name");
    fireEvent.change(input, { target: { value: "scripts" } });
    act(() => {
      fireEvent.keyDown(window, { key: "Enter" });
    });
    await waitFor(() => expect(results).toEqual(["scripts"]));
    // The dialog actually closed, not just resolved.
    expect(screen.queryByText("Cancel")).toBeNull();
  });

  it("Enter on a focused Cancel button does not resolve with the field's value", async () => {
    // Prod-shaped risk, not just a keyboard nitpick: this primitive exists so
    // a create/rename never happens without the owner confirming it. The
    // Enter shortcut used to exclude only the confirm button from its
    // activeElement check, so focusing Cancel and pressing Enter resolved
    // `finish(true)` with whatever text was in the field — an unconfirmed
    // write — while the browser's own click on Cancel was about to
    // separately resolve false. Two conflicting outcomes for one keypress.
    const results = setup({
      title: "New folder",
      label: "Name",
      validate: (v: string) => (v.trim() ? null : "Name can't be empty."),
    });
    const input = await screen.findByLabelText("Name");
    fireEvent.change(input, { target: { value: "scripts" } });
    const cancelBtn = screen.getByText("Cancel");
    act(() => {
      cancelBtn.focus();
    });
    act(() => {
      fireEvent.keyDown(window, { key: "Enter" });
    });
    // The shortcut must not resolve anything on its own while a dialog
    // button owns focus — that decision belongs to the focused button's own
    // click, not to this global shortcut.
    expect(results).toEqual([]);
    // jsdom does not simulate the browser's native "Enter activates the
    // focused button" click, so fire it explicitly here to stand in for what
    // a real browser does next: the eventual outcome must be cancel, never
    // the field's value.
    fireEvent.click(cancelBtn);
    await waitFor(() => expect(results).toEqual([null]));
  });

  it("does not resolve twice if Enter is pressed on an invalid value", async () => {
    const results = setup({
      title: "New folder",
      label: "Name",
      initial: "bad/name",
      validate: (v: string) => (v.includes("/") ? "Name can't contain /." : null),
    });
    await screen.findByLabelText("Name");
    act(() => {
      fireEvent.keyDown(window, { key: "Enter" });
    });
    act(() => {
      fireEvent.keyDown(window, { key: "Enter" });
    });
    // Neither press resolved the promise — Enter on an invalid value must be
    // a no-op, not a cancel and not a confirm.
    expect(results).toEqual([]);
    // ...and the dialog is still open, still showing why.
    expect(screen.getByText("Name can't contain /.")).toBeTruthy();
  });

  it("autofocuses the field and selects the initial text", async () => {
    setup({ title: "Rename", initial: "old-name.txt", validate: () => null });
    const input = (await screen.findByRole("textbox")) as HTMLInputElement;
    await waitFor(() => expect(document.activeElement).toBe(input));
    expect(input.selectionStart).toBe(0);
    expect(input.selectionEnd).toBe(input.value.length);
  });
});

describe("usePrompt — dialog semantics", () => {
  it("is a modal dialog named by its title", async () => {
    const { PromptProvider, usePrompt } = await import("@/components/ui/Prompt");
    function H() { const prompt = usePrompt(); return <button onClick={() => { void prompt({ title: "Rename file", validate: () => null }); }}>go</button>; }
    render(<PromptProvider><H /></PromptProvider>);
    fireEvent.click(screen.getByText("go"));
    expect(await screen.findByRole("dialog", { name: "Rename file" })).toHaveAttribute("aria-modal", "true");
  });
});
