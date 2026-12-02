import { describe, it, expect } from "vitest";
import { computeBill } from "@/lib/pricing";

describe("calculator USD math", () => {
  it("computes metered, flat and savings", () => {
    const r = computeBill(4, 5); // 4 GB, 5 active h/day
    expect(r.metered).toBeCloseTo(4 * 5 * 30 * 0.012, 5); // metered = ram·h·30·rate = $7.20
    expect(r.flat).toBeCloseTo(4 * 3.0, 5);               // flat = ram·FLAT_PER_GB_MO = $12.00
    expect(r.savePct).toBeGreaterThan(0);                 // metered $7.20 < flat $12 → saves
  });
});
