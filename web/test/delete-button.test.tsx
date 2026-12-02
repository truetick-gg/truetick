import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  deleteServerAction: vi.fn(async () => ({})),
}));

import { DeleteButton } from "@/components/DeleteButton";
import { ConfirmProvider } from "@/components/ui";

function Wrapped(props: { id: string; hostname: string; serverType?: string }) {
  return (
    <ConfirmProvider>
      <DeleteButton {...props} />
    </ConfirmProvider>
  );
}

// task-15 review round 1, live QA 2026-08-15: the delete confirm dialog told
// EVERY server's owner "and its world"/"The world and all backups are
// removed" — including a VELOCITY proxy's, which has no world at all. Same
// class of lie as the DangerPane paragraph and ResetWorldButton, on the same
// screen, and reachable a second way (the server detail page's own Delete
// button, outside the Danger tab).
describe("DeleteButton — a proxy delete does not claim a world", () => {
  it("a game server's confirm dialog still names its world (regression guard)", async () => {
    render(<Wrapped id="s1" hostname="survival.example.com" />);
    fireEvent.click(screen.getByRole("button", { name: /delete server/i }));
    await waitFor(() => expect(screen.getByText(/permanently delete/i)).toBeInTheDocument());
    expect(screen.getByText(/and its world/i)).toBeInTheDocument();
    expect(screen.getByText(/The world and all backups are removed/i)).toBeInTheDocument();
  });

  it("a proxy's confirm dialog never mentions a world", async () => {
    render(<Wrapped id="p1" hostname="px.example.com" serverType="VELOCITY" />);
    fireEvent.click(screen.getByRole("button", { name: /delete server/i }));
    await waitFor(() => expect(screen.getByText(/permanently delete/i)).toBeInTheDocument());
    expect(screen.queryByText(/and its world/i)).toBeNull();
    expect(screen.queryByText(/the world and all backups/i)).toBeNull();
    // Backups themselves are not gated off — the panel offers them to a
    // proxy the same as any server — only the word "world" is dropped.
    expect(screen.getByText(/^All backups are removed$/i)).toBeInTheDocument();
  });
});
