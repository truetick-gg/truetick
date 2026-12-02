import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { PricingSection } from "@/components/landing/PricingSection";

describe("pricing plan claims", () => {
  it("does not promise low ping in North America only — EU is live too", () => {
    const { container } = render(<PricingSection />);
    expect(container.textContent).not.toMatch(/low ping in North America/i);
  });

  it("names both regions where it names a region at all", () => {
    const { container } = render(<PricingSection />);
    if (/North America/.test(container.textContent ?? "")) {
      expect(container.textContent).toMatch(/Europe|EU/);
    }
  });

  it("the flat plan names both live regions or neither, never just one", () => {
    render(<PricingSection />);
    const card = screen.getByText("Flat 24/7").closest(".price") as HTMLElement | null;
    expect(card, "Flat 24/7 plan card not found — did the plan name change?").not.toBeNull();
    const text = card!.textContent ?? "";
    // Scoped to this card on purpose: the Free card names whatever regions the
    // live API reports (FreeRegions), which can be just one, so a section-wide
    // check could never notice the Flat plan
    // dropping its European half. Word-agnostic on purpose too: the defect this
    // replaces was a claim that named one region, and it can be rewritten a
    // dozen ways that a literal-phrase matcher would miss.
    const namesNA = /north america|canada|beauharnois|\bNA\b/i.test(text);
    const namesEU = /europe|france|gravelines|\bEU\b/i.test(text);
    if (namesNA || namesEU) {
      expect(namesNA && namesEU, `Flat plan names one region only: "${text}"`).toBe(true);
    }
  });
});
