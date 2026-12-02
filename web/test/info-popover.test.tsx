import { render, screen, fireEvent } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { InfoPopover } from "@/components/ui/InfoPopover";

describe("InfoPopover", () => {
  it("keeps the explanation out of the way until asked", () => {
    render(<InfoPopover label="About TPS" text="measured from the world tick counter" />);
    expect(screen.queryByText("measured from the world tick counter")).toBeNull();
  });

  it("shows the full text on click and reports its state to assistive tech", () => {
    render(<InfoPopover label="About TPS" text="measured from the world tick counter" />);
    const btn = screen.getByRole("button", { name: "About TPS" });
    expect(btn.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(btn);
    expect(screen.getByText("measured from the world tick counter")).toBeTruthy();
    expect(btn.getAttribute("aria-expanded")).toBe("true");
  });

  it("closes on Escape", () => {
    render(<InfoPopover label="About TPS" text="measured from the world tick counter" />);
    const btn = screen.getByRole("button", { name: "About TPS" });
    fireEvent.click(btn);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByText("measured from the world tick counter")).toBeNull();
  });
});
