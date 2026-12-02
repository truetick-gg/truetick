import { describe, it, expect } from "vitest";
import { tpsColor, hasTPSReading, tpsSeriesValues, notKeepingUp } from "@/lib/tps";

describe("tpsColor", () => {
  it("is good at healthy tick rate (>= 19)", () => {
    expect(tpsColor(20)).toBe("var(--good)");
    expect(tpsColor(19)).toBe("var(--good)");
  });
  it("warns in the 15..19 band", () => {
    expect(tpsColor(18.9)).toBe("var(--warn)");
    expect(tpsColor(15)).toBe("var(--warn)");
  });
  it("is bad below 15", () => {
    expect(tpsColor(14.9)).toBe("var(--bad)");
    expect(tpsColor(5)).toBe("var(--bad)");
  });
});

describe("hasTPSReading", () => {
  it("is true for a core-reported reading", () => {
    expect(hasTPSReading("TPS_SOURCE_CORE")).toBe(true);
  });
  it("is true for a measured reading", () => {
    expect(hasTPSReading("TPS_SOURCE_MEASURED")).toBe(true);
  });
  it("is false for the explicit UNSPECIFIED wire value", () => {
    // The wire's actual, always-present value for "no reading yet"
    // (grpc-gateway's default marshaler uses EmitUnpopulated: true — see
    // lib/tps.ts's TPSSourceWire doc) — must NOT be mistaken for a reading.
    expect(hasTPSReading("TPS_SOURCE_UNSPECIFIED")).toBe(false);
  });
  it("is false when absent (undefined) — defensive, not the real wire shape", () => {
    expect(hasTPSReading(undefined)).toBe(false);
  });
  it("is false for an unrecognized future value — fails safe, not open", () => {
    expect(hasTPSReading("TPS_SOURCE_SOMETHING_NEW_FROM_A_FUTURE_BUILD")).toBe(false);
  });
});

describe("tpsSeriesValues", () => {
  // A series point with tps_source UNSPECIFIED has tps === 0 as a zero value,
  // not a measurement. Plotting it drops the sparkline to the floor and draws
  // a crash that never happened — on /s/<slug> and on the badge customers
  // embed in their own READMEs.
  it("drops unmeasured points instead of plotting their zero", () => {
    expect(tpsSeriesValues([
      { tps: 19.9, tpsSource: "TPS_SOURCE_CORE" },
      { tps: 0, tpsSource: "TPS_SOURCE_UNSPECIFIED" },
      { tps: 19.7, tpsSource: "TPS_SOURCE_MEASURED" },
    ])).toEqual([19.9, 19.7]);
  });
  it("keeps a genuine measured zero — that one is a real reading", () => {
    // The whole point of tps_source: a core that really reports 0.0 is a
    // server that really stopped ticking, and hiding it would be the opposite
    // dishonesty.
    expect(tpsSeriesValues([{ tps: 0, tpsSource: "TPS_SOURCE_CORE" }])).toEqual([0]);
  });
  it("drops points with an absent or unrecognized source — fails safe", () => {
    expect(tpsSeriesValues([
      { tps: 5 },
      { tps: 6, tpsSource: "TPS_SOURCE_FROM_A_NEWER_BUILD" },
      { tps: 20, tpsSource: "TPS_SOURCE_CORE" },
    ])).toEqual([20]);
  });
  it("returns an empty array when nothing was measured", () => {
    expect(tpsSeriesValues([{ tps: 0, tpsSource: "TPS_SOURCE_UNSPECIFIED" }])).toEqual([]);
  });
});

describe("notKeepingUp (Task 9 badge rule)", () => {
  const real = { tpsSource: "TPS_SOURCE_MEASURED" as const, tickStatus: "running", headlineWindowSeconds: 60, headlineTps: 19.9 };

  // tickStatus is checked FIRST, unconditionally — not behind any tpsSource/
  // headline gate. A server's first poll after start/wake can have the core
  // already printing "lagging" (tick query succeeds immediately) while the
  // counter-based headline still needs a second poll to exist at all (and
  // tpsSource is still TPS_SOURCE_UNSPECIFIED, or absent, at that point).
  it("is true on the core's own 'lagging' word alone, even with no source or headline window yet", () => {
    expect(notKeepingUp({ tickStatus: "lagging", headlineWindowSeconds: 0, headlineTps: 0 })).toBe(true);
    expect(notKeepingUp({ tpsSource: "TPS_SOURCE_UNSPECIFIED", tickStatus: "lagging", headlineWindowSeconds: 0, headlineTps: 0 })).toBe(true);
  });
  it("is false when there is no headline yet and the core isn't saying lagging", () => {
    expect(notKeepingUp({ ...real, headlineWindowSeconds: 0, headlineTps: 0 })).toBe(false);
    expect(notKeepingUp({ headlineWindowSeconds: 0, headlineTps: 0 })).toBe(false); // tickStatus/tpsSource absent too
  });
  // Review round 3: the threshold branch requires an ACTIVE reading
  // (hasTPSReading), not just a nonzero headlineWindowSeconds. A world that
  // emptied keeps tpsSource at TPS_SOURCE_UNSPECIFIED for as long as the
  // pause lasts (rateTracker.Observe never "recovers" mid-pause) — the badge
  // must not keep alarming about a real-but-historical low reading once
  // nobody is there to be affected by it. This is a DELIBERATE narrowing:
  // the tile's own number still shows the reading regardless (Dashboard.tsx
  // gates it on headlineWindowSeconds alone, not on this function).
  it("is false for a below-threshold headline when there is no active TPS reading right now", () => {
    expect(notKeepingUp({ ...real, tpsSource: undefined, headlineTps: 12.4 })).toBe(false);
    expect(notKeepingUp({ ...real, tpsSource: "TPS_SOURCE_UNSPECIFIED", headlineTps: 12.4 })).toBe(false);
  });
  it("is true when the headline itself is below 18 with a real window and an active reading", () => {
    expect(notKeepingUp({ ...real, headlineTps: 17.9 })).toBe(true);
    expect(notKeepingUp({ ...real, headlineTps: 18 })).toBe(false); // 18 is the floor, not below it
    expect(notKeepingUp({ ...real, tpsSource: "TPS_SOURCE_CORE", headlineTps: 17.9 })).toBe(true); // CORE counts as active too
  });
  it("is false when the headline is healthy and the core does not say lagging", () => {
    expect(notKeepingUp(real)).toBe(false);
  });
});
