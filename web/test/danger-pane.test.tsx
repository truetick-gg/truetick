import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  updateServerVersionAction: vi.fn(async () => ({})),
  deleteServerAction: vi.fn(async () => ({})),
  resetServerWorldAction: vi.fn(async () => ({})),
}));

import { DangerPane } from "@/components/server/DangerPane";
import { ConfirmProvider } from "@/components/ui";

function Wrapped(props: {
  id: string; hostname: string; type: string; version: string;
  blocked?: boolean; modpackManaged?: boolean;
}) {
  return (
    <ConfirmProvider>
      <DangerPane
        blocked={false}
        modpackManaged={false}
        {...props}
      />
    </ConfirmProvider>
  );
}

// task-15 review round 1, live QA 2026-08-15: this pane told every server's
// owner "Permanently deletes … and its world" and offered "Regenerate the
// world…" / Reset World — including a VELOCITY proxy, which has no world at
// all. isProxyType (web/lib/minecraft.ts) is the single source for the gate;
// DangerPane was extracted to its own file specifically so this could be
// pinned without mounting the whole ServerSettings tab tree.
describe("DangerPane — a proxy has no world to delete or regenerate", () => {
  it("a game server keeps the world claims (regression guard)", () => {
    render(<Wrapped id="s1" hostname="survival.example.com" type="PAPER" version="1.21.1" />);
    expect(screen.getByText(/and its world/i)).toBeInTheDocument();
    expect(screen.getByText(/Regenerate the world/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /reset world/i })).toBeInTheDocument();
  });

  it("a proxy's delete copy never mentions a world", () => {
    render(<Wrapped id="p1" hostname="px.example.com" type="VELOCITY" version="" />);
    expect(screen.queryByText(/and its world/i)).toBeNull();
    // "Permanently deletes <hostname>." must still read as a complete
    // sentence with the world clause removed, not a dangling fragment.
    expect(screen.getByText(/^Permanently deletes/i).textContent).toMatch(/^Permanently deletes px\. Download a backup/);
  });

  it("a proxy gets no world-regeneration section or Reset World button at all", () => {
    render(<Wrapped id="p1" hostname="px.example.com" type="VELOCITY" version="" />);
    expect(screen.queryByText(/Regenerate the world/i)).toBeNull();
    expect(screen.queryByRole("button", { name: /reset world/i })).toBeNull();
  });

  it("a proxy still gets Delete server (deletion itself is not a world-only concept)", () => {
    render(<Wrapped id="p1" hostname="px.example.com" type="VELOCITY" version="" />);
    expect(screen.getByRole("button", { name: /delete server/i })).toBeInTheDocument();
  });
});
