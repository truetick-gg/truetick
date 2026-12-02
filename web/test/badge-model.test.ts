import { describe, it, expect } from "vitest";
import { badgeModel, badgeAriaLabel } from "@/lib/badge";

const base = { displayLabel: "survival", version: "1.21", flavor: "Paper", region: "na", nodeLabel: "na-1",
  addr: "", uptimeSeconds: 3600, uptimePct24h: 99.8, uptimePct7d: 98.1, peakPlayers24h: 9, peakPlayers7d: 14, series: [] } as any;

describe("badgeModel", () => {
  it("live healthy → green TPS, LIVE state", () => {
    const m = badgeModel("survival", { ...base, live: true, tps: 20, mspt: 8, players: 4, tpsSource: "TPS_SOURCE_CORE" }, "default");
    expect(m.tpsText).toBe("20.0");
    expect(m.tpsColor).toMatch(/^#/);
    expect(m.live).toBe(true);
  });
  it("sleeping → honest sleeping, no fake TPS", () => {
    const m = badgeModel("survival", { ...base, live: false, tps: 0, mspt: 0, players: 0 }, "default");
    expect(m.live).toBe(false);
    expect(m.tpsText).toBe("—");
  });
  // The exact bug this fix closes: live=true with no TPS reading yet (first
  // poll after start/wake) used to print a fabricated "0.0" — the reddest
  // possible number — on the badge anyone can embed anywhere.
  it("live but no TPS reading yet → honest dash, not a fabricated 0.0", () => {
    const m = badgeModel("survival", { ...base, live: true, tps: 0, mspt: 3, players: 1 }, "default");
    expect(m.live).toBe(true);
    expect(m.tpsText).toBe("—");
    expect(m.tpsColor).not.toMatch(/^#f2585d$/); // must not be the "bad" red band
  });
});

// The badge PIXELS deliberately keep the bare em-dash: at 196x40 every short
// form that fits ("paused", "empty") names one of the several states behind it
// and would be a guess on the others. The reason rides in the aria-label, the
// one channel with no width budget, and on the /s/<slug> page the badge links
// to (PublicStatus.tsx).
describe("badgeAriaLabel", () => {
  it("spells out a measured reading unchanged", () => {
    const m = badgeModel("survival", { ...base, live: true, tps: 20, mspt: 8, players: 4, tpsSource: "TPS_SOURCE_MEASURED" }, "default");
    expect(badgeAriaLabel(m)).toBe("survival — 20.0 TPS · live");
  });
  // What it used to say here: "survival — — TPS · live". Two em-dashes, one of
  // them standing in for a number, and nothing telling a screen-reader user
  // that a reading is ABSENT rather than zero.
  it("says a reading is absent, and why, instead of reading out two dashes", () => {
    const m = badgeModel("survival", { ...base, live: true, tps: 0, mspt: 3, players: 0, targetTps: 20, tpsSource: "TPS_SOURCE_UNSPECIFIED" }, "default");
    expect(badgeAriaLabel(m)).toBe("survival — no TPS reading · live. No players online, so there's nothing to measure right now.");
  });
  // A sleeping badge's absence already has its reason printed in the pixels
  // (stateText), so it must not be explained twice.
  it("leaves the sleeping badge with one reason, not two", () => {
    const m = badgeModel("survival", { ...base, live: false, tps: 0, mspt: 0, players: 0, state: "sleeping", wakesOnJoin: true }, "default");
    expect(m.noReadingHint).toBe("");
    expect(badgeAriaLabel(m)).toBe("survival — no TPS reading · sleeping");
  });
});

describe("badgeModel sparkline series", () => {
  // badge.svg?style=card draws this array as a polyline, and customers embed
  // that SVG in their own READMEs. An unmeasured point (tps 0 as a zero value)
  // plotted there is a public picture of an outage that never happened.
  it("excludes unmeasured points from the sparkline series", () => {
    const m = badgeModel("survival", {
      ...base, live: true, tps: 19.9, mspt: 8, players: 4, tpsSource: "TPS_SOURCE_CORE",
      series: [
        { tps: 19.9, mspt: 8, players: 4, ts: "t1", tpsSource: "TPS_SOURCE_CORE" },
        { tps: 0, mspt: 3, players: 0, ts: "t2", tpsSource: "TPS_SOURCE_UNSPECIFIED" },
        { tps: 19.6, mspt: 9, players: 4, ts: "t3", tpsSource: "TPS_SOURCE_MEASURED" },
      ],
    }, "card");
    expect(m.series).toEqual([19.9, 19.6]);
  });
  it("yields an empty series when nothing was measured (route omits the polyline)", () => {
    const m = badgeModel("survival", {
      ...base, live: true, tps: 0, mspt: 3, players: 0, tpsSource: "TPS_SOURCE_UNSPECIFIED",
      series: [{ tps: 0, mspt: 3, players: 0, ts: "t1", tpsSource: "TPS_SOURCE_UNSPECIFIED" }],
    }, "card");
    expect(m.series).toEqual([]);
  });
});

// Review 2026-09-26: the badge printed "sleeping · wakes on join ·
// scale-to-zero" for every non-live server — a stopped, failed or wake-off
// server too, and a running one whose first reading hadn't landed. The one
// surface owners embed in READMEs may promise a wake only on wakesOnJoin.
describe("badgeModel — what a non-live badge may say", () => {
  const off = { ...base, live: false, tps: 0, mspt: 0, players: 0 };
  it("sleeping + wakes on join only when a join starts it", () => {
    const m = badgeModel("s", { ...off, state: "sleeping", wakesOnJoin: true }, "card");
    expect(m.stateText).toBe("sleeping");
    expect(m.wakeLine).toBe("wakes on join");
  });
  it("offline, with no wake promise, when a join won't start it", () => {
    const m = badgeModel("s", { ...off, state: "sleeping", wakesOnJoin: false }, "card");
    expect(m.stateText).toBe("offline");
    expect(m.wakeLine).toBe("");
  });
  it("online, not sleeping, while a running server has no reading yet", () => {
    const m = badgeModel("s", { ...off, state: "running", wakesOnJoin: false }, "card");
    expect(m.stateText).toBe("online");
    expect(m.wakeLine).toBe("");
  });
});
