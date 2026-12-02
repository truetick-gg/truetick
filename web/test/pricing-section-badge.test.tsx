import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { PricingSection } from "@/components/landing/PricingSection";

// UI/UX wave 1 (G): "Community pick" implied popularity data nothing in code
// or config backs (honesty invariant — no invented ratings or counts).
describe("PricingSection", () => {
  it("claims no popularity it can't trace", () => {
    render(<PricingSection />);
    expect(screen.queryByText(/community pick|most popular/i)).toBeNull();
  });
});
