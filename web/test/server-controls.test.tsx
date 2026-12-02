import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { ServerControls } from "@/components/ServerControls";

vi.mock("@/app/actions", () => ({
  startServerAction: vi.fn(),
  stopServerAction: vi.fn(),
  restartServerAction: vi.fn(),
}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

describe("ServerControls stopping state", () => {
  it("shows a disabled Stopping button and no Start", () => {
    render(<ServerControls id="s1" state="stopping" canStart={true} />);
    const btn = screen.getByRole("button", { name: /stopping/i });
    expect(btn).toBeDisabled();
    expect(screen.queryByRole("button", { name: /start/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /^stop$/i })).toBeNull();
  });

  it("still renders Stop/Restart while running", () => {
    render(<ServerControls id="s1" state="running" canStart={true} />);
    expect(screen.getByRole("button", { name: /stop/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /restart/i })).toBeInTheDocument();
  });
});
