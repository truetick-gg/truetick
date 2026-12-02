import { describe, it, expect } from "vitest";
import { microsToUsd } from "@/lib/money";
describe("money", () => {
  it("formats micro-dollars as USD", () => {
    expect(microsToUsd(10_000_000)).toBe("$10.00");
    expect(microsToUsd(0)).toBe("$0.00");
    expect(microsToUsd(-300_000)).toBe("-$0.30");
  });
  it("shows sub-cent amounts with 4 decimals instead of -$0.00", () => {
    expect(microsToUsd(-800)).toBe("-$0.0008");
    expect(microsToUsd(500)).toBe("$0.0005");
    expect(microsToUsd(9_999)).toBe("$0.0100"); // rounds at the boundary, never "0.00"
    expect(microsToUsd(0)).toBe("$0.00");
    expect(microsToUsd(10_000)).toBe("$0.01");
  });
});
