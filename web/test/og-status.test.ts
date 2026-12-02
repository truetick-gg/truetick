import { describe, it, expect } from "vitest";
import { ogStatusModel } from "@/lib/og-status";
import type { PublicServerStatus } from "@/lib/api";

const base: PublicServerStatus = {
  displayLabel: "My SMP", state: "running", live: true, tps: 19.8, mspt: 3.2, players: 4,
  tpsSource: "TPS_SOURCE_CORE",
  series: [], version: "1.21.4", flavor: "PAPER", uptimeSeconds: 3720, region: "na", nodeLabel: "NA", addr: "",
  uptimePct24h: 99.8, uptimePct7d: 98.1, peakPlayers24h: 9, peakPlayers7d: 14, wakesOnJoin: false,
};

describe("ogStatusModel", () => {
  it("renders live metrics with concrete (non-var) TPS color", () => {
    const m = ogStatusModel("my-smp-x1", base);
    expect(m.live).toBe(true);
    expect(m.tpsText).toBe("19.8");
    expect(m.tpsColor).toBe("#54e088");           // good, concrete hex (not var(--good))
    expect(m.tpsColor.startsWith("#")).toBe(true);
    expect(m.msptText).toBe("3.2 ms");
    expect(m.playersText).toBe("4");
    expect(m.uptimeText).toBe("1h 2m");
    expect(m.label).toBe("My SMP");
  });

  it("color bands: warn 15..19, bad <15", () => {
    expect(ogStatusModel("s", { ...base, tps: 17 }).tpsColor).toBe("#f4b14a");
    expect(ogStatusModel("s", { ...base, tps: 9 }).tpsColor).toBe("#f2585d");
  });

  it("honest-empty when not live — no fabricated numbers", () => {
    const m = ogStatusModel("my-smp-x1", { ...base, live: false, state: "sleeping", wakesOnJoin: true, tps: 0, mspt: 0, players: 0, uptimeSeconds: 0 });
    expect(m.live).toBe(false);
    expect(m.tpsText).toBe("—");
    expect(m.msptText).toBe("—");
    expect(m.playersText).toBe("—");
    expect(m.uptimeText).toBe("—");
    expect(m.stateText).toBe("Sleeping · wakes on join");
  });

  // Review 2026-09-26: the link preview said "Sleeping · scale-to-zero" for
  // every non-live server.
  it("says Offline when a join won't start it, Online while a running server has no reading yet", () => {
    const off = { ...base, live: false, tps: 0, mspt: 0, players: 0, uptimeSeconds: 0 };
    expect(ogStatusModel("x", { ...off, state: "sleeping", wakesOnJoin: false }).stateText).toBe("Offline");
    expect(ogStatusModel("x", { ...off, state: "running", wakesOnJoin: false }).stateText).toBe("Online");
  });

  // The exact bug this fix closes: live=true with no TPS reading yet used to
  // print a fabricated "0.0" TPS on the shareable OG link-preview card.
  it("live but no TPS reading yet — honest dash, MSPT/players still real", () => {
    const m = ogStatusModel("my-smp-x1", { ...base, tps: 0, tpsSource: undefined });
    expect(m.live).toBe(true);
    expect(m.tpsText).toBe("—");
    expect(m.tpsColor).not.toBe("#f2585d"); // must not be the "bad" red band
    expect(m.msptText).toBe("3.2 ms");
    expect(m.playersText).toBe("4");
  });

  it("falls back to slug when displayLabel is empty", () => {
    expect(ogStatusModel("my-smp-x1", { ...base, displayLabel: "" }).label).toBe("my-smp-x1");
  });

  it("builds a sub line from flavor/version/region", () => {
    expect(ogStatusModel("s", base).sub).toBe("PAPER 1.21.4 · NA");
  });
});
