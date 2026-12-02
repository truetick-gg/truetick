import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  resetServerWorldAction: vi.fn(async () => ({ pending: true })),
}));

import { ResetWorldButton } from "@/components/ResetWorldButton";
import { ConfirmProvider } from "@/components/ui";

// R-N4 B7: a world reset saves the server's files first — "Before world
// reset", kept 72 hours — so the dialog no longer says it cannot be undone,
// and a reset that outlives the request (a large world's snapshot) shows as
// started, not as an error.
describe("ResetWorldButton", () => {
  it("tells the truth about the snapshot and shows a long reset as started", async () => {
    render(
      <ConfirmProvider>
        <ResetWorldButton id="s1" hostname="survival.example.com" />
      </ConfirmProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: /reset world/i }));
    await waitFor(() => expect(screen.getByText(/saved first as a “Before world reset” backup, kept for 72 hours/)).toBeInTheDocument());
    expect(screen.queryByText(/cannot be undone/i)).toBeNull();

    fireEvent.change(screen.getByPlaceholderText("survival.example.com"), { target: { value: "survival.example.com" } });
    const confirmBtns = screen.getAllByRole("button", { name: /reset world/i });
    await act(async () => {
      fireEvent.click(confirmBtns[confirmBtns.length - 1]);
    });
    await waitFor(() => expect(screen.getByRole("status").textContent).toMatch(/Reset started/));
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
