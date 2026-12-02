import { describe, it, expect } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { Calculator } from "@/components/landing/Calculator";

// UI/UX wave 1 (G): the widget labelled OUR OWN flat plan (lib/pricing
// FLAT_PER_GB_MO — the same $/GB the pricing table sells) "Typical flat 24/7",
// painted it in the error colour, and said "Start with metered" even at hours
// where flat is cheaper. /minecraft-server-cost already says "flat is cheaper —
// take it" in that case; the widget now agrees with it.
describe("Calculator widget", () => {
  it("names the flat bar as our plan, not a competitor's", () => {
    render(<Calculator />);
    expect(screen.getByText("TrueTick Flat 24/7")).toBeInTheDocument();
    expect(screen.queryByText(/Typical flat/)).toBeNull();
  });

  it("recommends metered while metered is cheaper", () => {
    render(<Calculator />); // defaults: 4 GB, 5 h/day → metered $7.20 < flat $12
    expect(screen.getByRole("link", { name: "Start with metered" })).toBeInTheDocument();
  });

  it("recommends flat once flat is cheaper", () => {
    render(<Calculator />);
    fireEvent.change(screen.getByLabelText("Active hours per day"), { target: { value: "20" } });
    expect(screen.getByRole("link", { name: "Start with flat" })).toBeInTheDocument();
    expect(screen.getByText(/flat is cheaper/i)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Start with metered" })).toBeNull();
  });
});

// Live QA 2026-09-24: with flat cheaper, the big number still read
// "Metered · your monthly bill $28.80". The headline follows the cheaper plan.
describe("Calculator widget — headline", () => {
  it("headlines the flat bill once flat is cheaper", () => {
    render(<Calculator />);
    fireEvent.change(screen.getByLabelText("Active hours per day"), { target: { value: "20" } });
    expect(screen.getByText(/Flat · your monthly bill/)).toBeInTheDocument();
    expect(screen.queryByText(/Metered · your monthly bill/)).toBeNull();
  });
  it("headlines the metered bill while metered is cheaper", () => {
    render(<Calculator />);
    expect(screen.getByText(/Metered · your monthly bill/)).toBeInTheDocument();
  });
});

describe("Calculator widget — CTA carries the plan", () => {
  it("Start with flat opens the create form on Flat after signup", () => {
    render(<Calculator />);
    fireEvent.change(screen.getByLabelText("Active hours per day"), { target: { value: "20" } });
    expect(screen.getByRole("link", { name: "Start with flat" })).toHaveAttribute(
      "href", `/signup?next=${encodeURIComponent("/dashboard/servers/new?plan=flat")}`);
  });
  it("Start with metered stays a plain signup (metered is the form's default)", () => {
    render(<Calculator />);
    expect(screen.getByRole("link", { name: "Start with metered" })).toHaveAttribute("href", "/signup");
  });
});
