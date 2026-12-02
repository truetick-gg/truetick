import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { SuspendedBanner } from "@/components/SuspendedBanner";

// admin-ops, slice 3, Task 6: the owner-facing suspended banner. Copy is
// exact and deliberate — the internal freeze reason must never leak here.
describe("SuspendedBanner", () => {
  it("renders the exact honest copy, with no internal freeze reason", () => {
    render(<SuspendedBanner />);
    expect(screen.getByText("Account suspended: server starts are disabled. Contact support.")).toBeInTheDocument();
  });

  it("uses the danger tone token, not the warn token VerifyBanner uses", () => {
    const { container } = render(<SuspendedBanner />);
    const bar = container.firstElementChild as HTMLElement;
    expect(bar.style.borderBottom).toContain("var(--bad)");
    expect(bar.style.background).toContain("var(--bad)");
  });
});
