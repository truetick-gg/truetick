import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { Chip } from "@/components/ui/Chip";
import { Card } from "@/components/ui/Card";
import { IconButton } from "@/components/ui/IconButton";
describe("atoms", () => {
  it("Chip renders .chip and a dot when given", () => {
    const { container } = render(<Chip dot="good">Running</Chip>);
    expect(screen.getByText("Running")).toHaveClass("chip");
    expect(container.querySelector(".dot.dot-good")).toBeTruthy();
  });
  it("Card variant 2 uses .block-2 and glow adds card-glow", () => {
    const { container } = render(<Card variant="2" glow>x</Card>);
    expect(container.firstChild).toHaveClass("block-2");
    expect(container.firstChild).toHaveClass("card-glow");
  });
  it("IconButton exposes aria-label", () => {
    render(<IconButton label="Copy" icon={<svg />} />);
    expect(screen.getByRole("button", { name: "Copy" })).toHaveClass("icon-btn");
  });
});
