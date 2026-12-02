import { describe, it, expect } from "vitest";
import { planTileInfo, PLAN_LABEL } from "@/lib/plan";

describe("planTileInfo", () => {
  // Flat is billed per UTC day it runs (internal/billing/flat.go), not a fixed
  // monthly amount: a day it stays stopped is not charged.
  it("flat -> 'Flat 24/7' / 'billed per UTC day it runs'", () => {
    expect(planTileInfo("flat")).toEqual({ label: "Flat 24/7", sub: "billed per UTC day it runs" });
    expect(planTileInfo("flat").sub).not.toMatch(/monthly/i);
  });

  it("metered -> 'Metered' / 'pay per GB-hour'", () => {
    expect(planTileInfo("metered")).toEqual({ label: "Metered", sub: "pay per GB-hour" });
  });

  it("free -> 'Free' / generic 'monthly free hours' (no invented number)", () => {
    expect(planTileInfo("free")).toEqual({ label: "Free", sub: "monthly free hours" });
  });

  it("unrecognized/omitted plan defaults to metered (mirrors `plan ?? \"metered\"` callers)", () => {
    expect(planTileInfo(undefined)).toEqual({ label: "Metered", sub: "pay per GB-hour" });
    expect(planTileInfo("something-else")).toEqual({ label: "Metered", sub: "pay per GB-hour" });
  });
});

describe("PLAN_LABEL", () => {
  it("has all three plan labels, free included", () => {
    expect(PLAN_LABEL).toEqual({ metered: "Metered", flat: "Flat 24/7", free: "Free" });
  });
});
