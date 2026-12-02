import { describe, it, expect } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { Tabs } from "@/components/Tabs";

describe("Tabs", () => {
  it("shows the first tab by default and switches on click", () => {
    render(
      <Tabs tabs={[
        { id: "a", label: "Alpha", content: <p>alpha-body</p> },
        { id: "b", label: "Beta", content: <p>beta-body</p> },
      ]} />
    );
    expect(screen.getByText("alpha-body")).toBeVisible();
    expect(screen.queryByText("beta-body")).not.toBeVisible();
    fireEvent.click(screen.getByRole("tab", { name: "Beta" }));
    expect(screen.getByText("beta-body")).toBeVisible();
    expect(screen.getByRole("tab", { name: "Beta" })).toHaveAttribute("aria-selected", "true");
  });
});
