import { describe, it, expect } from "vitest";
import { applyDiscount, discountPercentLabel } from "@/lib/pricing";

describe("partner discount display math (ADR-0076)", () => {
  it("applyDiscount scales a USD amount by basis points", () => {
    expect(applyDiscount(48, 5000)).toBe(24);
    expect(applyDiscount(48, 0)).toBe(48);
    expect(applyDiscount(12, 2500)).toBe(9);
  });
  it("discountPercentLabel renders whole and fractional percents without trailing zeros", () => {
    expect(discountPercentLabel(5000)).toBe("50");
    expect(discountPercentLabel(2550)).toBe("25.5");
    expect(discountPercentLabel(0)).toBe("0");
  });
});
