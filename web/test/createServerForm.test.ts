import { describe, it, expect, test } from "vitest";
import { validHostname, meteredEstimate, flatEstimate, freeEstimate, planEstimate, RAM_OPTIONS_MB, RAM_MIN, RAM_MAX, RAM_STEP, ramOptions } from "@/lib/createServer";
import { RATE_PER_GB_HR, FLAT_PER_GB_MO } from "@/lib/pricing";

test("ramOptions caps at the account ceiling", () => {
  const pub = ramOptions(16384);
  expect(pub[0]).toBe(2048);
  expect(pub[pub.length - 1]).toBe(16384); // default account: public top
  const prem = ramOptions(32768);
  expect(prem[prem.length - 1]).toBe(32768); // premium: up to 32
  expect(prem).toContain(24576);
  // hard cap: a whole node (API maxServerRamMB), never above it even if the ceiling is higher
  expect(ramOptions(99999)[ramOptions(99999).length - 1]).toBe(57344);
  // the account ceiling still clamps: an admin-raised 32 GB account stops at 32 GB
  expect(ramOptions(32768)[ramOptions(32768).length - 1]).toBe(32768);
  // uniform 2048 step
  for (let i = 1; i < prem.length; i++) expect(prem[i] - prem[i - 1]).toBe(2048);
});

describe("validHostname", () => {
  it("accepts lowercase a-z, 0-9, dashes with length >= 3", () => {
    expect(validHostname("survival")).toBe(true);
    expect(validHostname("a1-b")).toBe(true);
    expect(validHostname("my-server-1")).toBe(true);
    expect(validHostname("abc")).toBe(true);
    expect(validHostname("123")).toBe(true);
  });

  it("rejects short names (< 3 chars)", () => {
    expect(validHostname("")).toBe(false);
    expect(validHostname("a")).toBe(false);
    expect(validHostname("ab")).toBe(false);
  });

  it("rejects uppercase letters", () => {
    expect(validHostname("BadName")).toBe(false);
    expect(validHostname("SURVIVAL")).toBe(false);
  });

  it("rejects underscores and spaces", () => {
    expect(validHostname("bad_name")).toBe(false);
    expect(validHostname("my server")).toBe(false);
  });

  it("rejects names with dots or slashes", () => {
    expect(validHostname("my.server")).toBe(false);
    expect(validHostname("my/server")).toBe(false);
  });
});

describe("meteredEstimate", () => {
  it("matches RATE_PER_GB_HR × 5h/day × 30 days for known RAM", () => {
    const ramGb = 4;
    const expected = ramGb * RATE_PER_GB_HR * 5 * 30;
    const result = meteredEstimate(ramGb);
    // result is "~$N.NN/mo at 5 h/day"
    expect(result).toContain(expected.toFixed(2));
    expect(result).toContain("5 h/day");
  });

  it("scales linearly with RAM", () => {
    const r2 = meteredEstimate(2);
    const r4 = meteredEstimate(4);
    // 4 GB should cost exactly 2× the 2 GB estimate
    const val2 = parseFloat(r2.replace(/[^0-9.]/g, ""));
    const val4 = parseFloat(r4.replace(/[^0-9.]/g, ""));
    expect(Math.abs(val4 / val2 - 2)).toBeLessThan(0.01);
  });
});

describe("flatEstimate", () => {
  it("matches FLAT_PER_GB_MO × ramGb for known RAM", () => {
    const ramGb = 4;
    const expected = ramGb * FLAT_PER_GB_MO;
    const result = flatEstimate(ramGb);
    // result is "$N/mo flat"
    expect(result).toContain(expected.toFixed(0));
    expect(result).toContain("flat");
  });

  it("uses the real ADR-0012 rate of $3/GB/month for 4 GB → $12", () => {
    expect(flatEstimate(4)).toContain("12");
  });
});

describe("freeEstimate", () => {
  it("is always $0.00 and carries the REAL grant hours (no hardcoded number)", () => {
    expect(freeEstimate(20)).toBe("$0.00 — 20 free hours per month, then it sleeps until the 1st");
    expect(freeEstimate(5)).toBe("$0.00 — 5 free hours per month, then it sleeps until the 1st");
  });
});

// planEstimate is the structured variant consumed by the two-pane SummaryPanel
// (create-server redesign): same real ADR-0012 rates as the string helpers
// above, but decomposed into {big, unit, detail, foot} for the big-number
// cost display. Every number must still trace to pricing.ts — NOT the design
// prototype's placeholder flat rate (rate×24×30 = $8.64/GB-mo).
describe("planEstimate", () => {
  it("metered: big = ~$ (RATE × 5h/day × 30d), honest detail + foot", () => {
    const e = planEstimate("metered", 4);
    const expected = 4 * RATE_PER_GB_HR * 5 * 30; // 7.20
    expect(e.big).toBe(`~$${expected.toFixed(2)}`);
    expect(e.unit).toBe("/mo");
    expect(e.detail).toBe("4 GB at ~5 h/day awake");
    expect(e.foot).toBe("Estimate, not a quote. Sleeps free.");
  });

  // The assumption is hours AWAKE: the meter bills every running minute,
  // players or not, the idle wait before sleep included (final review
  // copy:F7). "of play" undercounted what the estimate prices.
  it("metered: the estimate's assumption is awake time, never play time", () => {
    for (const bps of [0, 5000]) {
      const d = planEstimate("metered", 4, 0, bps).detail;
      expect(d).toMatch(/~5 h\/day awake/);
      expect(d).not.toMatch(/\bplay/i);
    }
  });

  it("flat: big = $ (FLAT_PER_GB_MO × ramGb) at the REAL $3/GB-mo, not the prototype placeholder", () => {
    const e = planEstimate("flat", 4);
    expect(e.big).toBe(`$${(4 * FLAT_PER_GB_MO).toFixed(0)}`); // $12, NOT $34.56
    expect(e.big).toBe("$12");
    expect(e.unit).toBe("/mo");
    expect(e.detail).toBe("4 GB always-on, 24/7");
    expect(e.foot).toBe("Charged daily while running.");
  });

  it("free: always $0.00 with the REAL grant hours (no hardcoded number)", () => {
    const e = planEstimate("free", 2, 20);
    expect(e.big).toBe("$0.00");
    expect(e.unit).toBe("/mo");
    expect(e.detail).toBe("20 free hours, then sleeps until the 1st");
    expect(e.foot).toBe("No card charged while on Free.");
  });

  it("free: grant hours flow through unchanged (7, not 20)", () => {
    expect(planEstimate("free", 2, 7).detail).toBe("7 free hours, then sleeps until the 1st");
  });

  it("metered/flat scale linearly with RAM", () => {
    const m2 = parseFloat(planEstimate("metered", 2).big.replace(/[^0-9.]/g, ""));
    const m8 = parseFloat(planEstimate("metered", 8).big.replace(/[^0-9.]/g, ""));
    expect(Math.abs(m8 / m2 - 4)).toBeLessThan(0.01);
    const f2 = parseFloat(planEstimate("flat", 2).big.replace(/[^0-9.]/g, ""));
    const f8 = parseFloat(planEstimate("flat", 8).big.replace(/[^0-9.]/g, ""));
    expect(Math.abs(f8 / f2 - 4)).toBeLessThan(0.01);
  });

  it("flat with a partner discount: big is the discounted price, detail names the list price", () => {
    const e = planEstimate("flat", 16, 0, 5000);
    expect(e.big).toBe("$24.00");
    expect(e.detail).toBe("16 GB always-on, 24/7 · 50% partner discount, list $48/mo");
    expect(e.foot).toBe("Charged daily while running.");
  });
  it("metered with a partner discount", () => {
    const e = planEstimate("metered", 4, 0, 5000);
    expect(e.big).toBe("~$3.60");
    expect(e.detail).toBe("4 GB at ~5 h/day awake · 50% partner discount, list ~$7.20/mo");
  });
  it("discount 0 leaves the existing strings untouched", () => {
    expect(planEstimate("flat", 4, 0, 0)).toEqual(planEstimate("flat", 4));
  });
});

describe("RAM tier options", () => {
  it("offers tiers from 2 GB up to 16 GB", () => {
    expect(RAM_MIN).toBe(2048);
    expect(RAM_MAX).toBe(16384);
    expect(RAM_OPTIONS_MB[0]).toBe(2048);
    expect(RAM_OPTIONS_MB[RAM_OPTIONS_MB.length - 1]).toBe(16384);
  });

  it("uses a uniform 2048 MB step so the range slider lands on every tier", () => {
    expect(RAM_STEP).toBe(2048);
    for (let i = 1; i < RAM_OPTIONS_MB.length; i++) {
      expect(RAM_OPTIONS_MB[i] - RAM_OPTIONS_MB[i - 1]).toBe(RAM_STEP);
    }
    // The slider max must be reachable from min in whole steps, or the
    // <input type=range> can't stop on 16384.
    expect((RAM_MAX - RAM_MIN) % RAM_STEP).toBe(0);
  });
});

describe("16 GB pricing (linear, ADR-0012)", () => {
  it("flatEstimate(16) is $48/mo", () => {
    expect(flatEstimate(16)).toContain("48");
  });

  it("meteredEstimate(16) is exactly 4× the 4 GB estimate", () => {
    const v16 = parseFloat(meteredEstimate(16).replace(/[^0-9.]/g, ""));
    const v4 = parseFloat(meteredEstimate(4).replace(/[^0-9.]/g, ""));
    expect(Math.abs(v16 / v4 - 4)).toBeLessThan(0.01);
  });
});
