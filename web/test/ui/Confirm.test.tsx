import { describe, it, expect } from "vitest";
import { render, screen, fireEvent, waitFor, act } from "@testing-library/react";
import { ConfirmProvider, useConfirm } from "@/components/ui/Confirm";

function Harness({ opts, onResult }: { opts: any; onResult: (b: boolean) => void }) {
  const confirm = useConfirm();
  return <button onClick={async () => onResult(await confirm(opts))}>open</button>;
}
function setup(opts: any) {
  const results: boolean[] = [];
  render(<ConfirmProvider><Harness opts={opts} onResult={(b) => results.push(b)} /></ConfirmProvider>);
  fireEvent.click(screen.getByText("open"));
  return results;
}
describe("useConfirm", () => {
  it("resolves true on confirm", async () => {
    const results = setup({ title: "Sure?" });
    fireEvent.click(await screen.findByText("Confirm"));
    await waitFor(() => expect(results).toEqual([true]));
  });
  it("resolves false on cancel", async () => {
    const results = setup({ title: "Sure?" });
    fireEvent.click(await screen.findByText("Cancel"));
    await waitFor(() => expect(results).toEqual([false]));
  });
  it("requireText gates the confirm button", async () => {
    setup({ title: "Delete server", requireText: "survival", confirmLabel: "Delete" });
    const btn = await screen.findByText("Delete");
    expect(btn).toBeDisabled();
    fireEvent.change(screen.getByPlaceholderText("survival"), { target: { value: "survival" } });
    expect(btn).not.toBeDisabled();
  });
  it("Escape cancels", async () => {
    const results = setup({ title: "Sure?" });
    await screen.findByText("Confirm");
    act(() => { fireEvent.keyDown(window, { key: "Escape" }); });
    await waitFor(() => expect(results).toEqual([false]));
  });
  it("Enter on a focused Cancel button does not resolve true", async () => {
    // The Enter shortcut used to exclude only the confirm button from its
    // activeElement check, so focusing Cancel and pressing Enter fired
    // finish(true) — while the browser's own click on Cancel was about to
    // separately fire finish(false). Two conflicting resolutions for one
    // keypress (see the identical fix + test in Prompt.tsx).
    const results = setup({ title: "Sure?" });
    const cancelBtn = await screen.findByText("Cancel");
    act(() => { cancelBtn.focus(); });
    act(() => { fireEvent.keyDown(window, { key: "Enter" }); });
    // The shortcut must not resolve anything on its own while Cancel owns
    // focus — that decision belongs to the focused button's own click.
    expect(results).toEqual([]);
    // jsdom does not simulate the browser's native "Enter activates the
    // focused button" click, so fire it explicitly to stand in for what a
    // real browser does next: the eventual outcome must be cancel.
    fireEvent.click(cancelBtn);
    await waitFor(() => expect(results).toEqual([false]));
  });
  // A caveat (money not given back, a price that couldn't load) is not a
  // consequence to tick off: in the default tone every consequence gets a
  // green check, and a disclosure under a green check reads as good news.
  it("renders caveats after the consequences with a warn mark, not a check", async () => {
    setup({ title: "Switch plan?", consequences: ["It switches now."], caveats: ["Today's charge isn't refunded."] });
    const consequence = await screen.findByText("It switches now.");
    const caveat = screen.getByText("Today's charge isn't refunded.");
    expect(consequence.compareDocumentPosition(caveat) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(caveat.closest("ul")).toHaveClass("caveats");
    expect(consequence.closest("ul")).not.toHaveClass("caveats");
    expect(caveat.querySelector(".cbul")).toHaveStyle({ color: "var(--warn)" });
    expect(consequence.querySelector(".cbul")).toHaveStyle({ color: "var(--grass)" });
  });
  it("renders caveats alone when there are no consequences", async () => {
    setup({ title: "Sure?", caveats: ["Heads up."] });
    expect((await screen.findByText("Heads up.")).closest("ul")).toHaveClass("caveats");
  });
});

// UI/UX audit 2026-09-23 (wave 2): every destructive action in the panel goes
// through this dialog, which had no dialog semantics, let Tab walk into the
// page behind it, put the first focus on the destructive button, and never
// gave focus back.
describe("useConfirm — dialog accessibility", () => {
  it("is a modal dialog named by its title", async () => {
    setup({ title: "Stop server?" });
    const dialog = await screen.findByRole("dialog", { name: "Stop server?" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
  });

  it("puts the first focus on Cancel for a danger dialog", async () => {
    setup({ title: "Stop server?", tone: "danger", confirmLabel: "Stop" });
    await waitFor(() => expect(screen.getByText("Cancel")).toHaveFocus());
  });

  it("puts the first focus on Confirm for a default dialog", async () => {
    setup({ title: "Sure?" });
    await waitFor(() => expect(screen.getByText("Confirm")).toHaveFocus());
  });

  it("keeps Tab inside the dialog", async () => {
    setup({ title: "Sure?" });
    const confirmBtn = await screen.findByText("Confirm");
    const cancelBtn = screen.getByText("Cancel");
    const dialog = screen.getByRole("dialog");
    // Cancel comes first in the dialog's DOM order, Confirm last.
    expect(cancelBtn.compareDocumentPosition(confirmBtn) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const first = cancelBtn, last = confirmBtn;
    act(() => { last.focus(); });
    fireEvent.keyDown(dialog, { key: "Tab" });
    expect(first).toHaveFocus();
    fireEvent.keyDown(dialog, { key: "Tab", shiftKey: true });
    expect(last).toHaveFocus();
  });

  it("gives focus back to what opened it", async () => {
    const results: boolean[] = [];
    render(<ConfirmProvider><Harness opts={{ title: "Sure?" }} onResult={(b) => results.push(b)} /></ConfirmProvider>);
    const opener = screen.getByText("open");
    act(() => { opener.focus(); }); // a real click focuses the button; jsdom's doesn't
    fireEvent.click(opener);
    fireEvent.click(await screen.findByText("Cancel"));
    await waitFor(() => expect(results).toEqual([false]));
    expect(opener).toHaveFocus();
  });
});

describe("useConfirm — Enter and danger dialogs (review M5)", () => {
  it("Enter with focus off the buttons does not confirm a danger dialog", async () => {
    const results = setup({ title: "Stop server?", tone: "danger", confirmLabel: "Stop" });
    await screen.findByText("Stop");
    act(() => { (document.activeElement as HTMLElement | null)?.blur(); });
    act(() => { fireEvent.keyDown(window, { key: "Enter" }); });
    await new Promise((r) => setTimeout(r, 50));
    expect(results).toEqual([]);
  });

  it("Enter still confirms a default dialog", async () => {
    const results = setup({ title: "Sure?" });
    await screen.findByText("Confirm");
    act(() => { (document.activeElement as HTMLElement | null)?.blur(); });
    act(() => { fireEvent.keyDown(window, { key: "Enter" }); });
    await waitFor(() => expect(results).toEqual([true]));
  });
});
