import { describe, it, expect } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { Tabs } from "@/components/ui/Tabs";
describe("Tabs", () => {
  it("keeps panels mounted and toggles active", () => {
    render(<Tabs tabs={[{ id: "a", label: "A", content: <p>pa</p> }, { id: "b", label: "B", content: <p>pb</p> }]} />);
    expect(screen.getByText("pa").closest("[role=tabpanel]")).not.toHaveAttribute("hidden");
    fireEvent.click(screen.getByRole("tab", { name: "B" }));
    expect(screen.getByText("pb").closest("[role=tabpanel]")).not.toHaveAttribute("hidden");
    expect(screen.getByText("pa")).toBeTruthy();
  });
});
