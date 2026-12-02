import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { PricingSection } from "@/components/landing/PricingSection";

describe("landing sections", () => {
  it("PricingSection renders the three plans", () => {
    render(<PricingSection />);
    expect(screen.getByText("Metered")).toBeInTheDocument();
    expect(screen.getByText("Flat 24/7")).toBeInTheDocument();
    expect(screen.getByText("Event")).toBeInTheDocument();
  });
});
