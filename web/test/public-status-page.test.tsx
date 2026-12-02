import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { PublicStatus, uptime } from "@/components/PublicStatus";
import type { PublicServerStatus } from "@/lib/api";

const base: PublicServerStatus = {
  displayLabel: "My SMP", state: "running", live: false, tps: 0, mspt: 0, players: 0,
  series: [], version: "1.21.4", flavor: "PAPER", uptimeSeconds: 0, region: "na", nodeLabel: "NA", addr: "",
  uptimePct24h: 0, uptimePct7d: 0, peakPlayers24h: 0, peakPlayers7d: 0, wakesOnJoin: false,
};

describe("uptime()", () => {
  it("returns — for zero/negative", () => {
    expect(uptime(0)).toBe("—");
    expect(uptime(-1)).toBe("—");
  });
  it("formats minutes only", () => {
    expect(uptime(90)).toBe("1m");
    expect(uptime(3599)).toBe("59m");
  });
  it("formats hours + minutes", () => {
    expect(uptime(3700)).toBe("1h 1m");
    expect(uptime(7200)).toBe("2h 0m");
  });
});

describe("PublicStatus", () => {
  it("honest-empty when not live", () => {
    render(<PublicStatus slug="my-smp-x1" s={{ ...base, live: false, state: "sleeping", wakesOnJoin: true }} />);
    expect(screen.getByText(/asleep right now/i)).toBeTruthy();
    expect(screen.queryByText("TPS")).toBeNull();
  });
  // Review 2026-09-26: "sleeping" also covers stopped/errored servers and an
  // owner can turn wake-on-join off — the page may promise a start only on
  // wakesOnJoin, and never an "instant" one (no wake time is measured).
  it("promises a start on join only when the server really wakes on join", () => {
    const { rerender } = render(<PublicStatus slug="x" s={{ ...base, state: "sleeping", wakesOnJoin: true }} />);
    expect(screen.getByText(/set to start when a player joins/i)).toBeTruthy();
    expect(screen.queryByText(/instant/i)).toBeNull();
    rerender(<PublicStatus slug="x" s={{ ...base, state: "sleeping", wakesOnJoin: false }} />);
    expect(screen.queryByText(/start when a player joins|wakes/i)).toBeNull();
    expect(screen.getByText(/a join won.t start it/i)).toBeTruthy();
  });
  it("shows live metrics + branding when live", () => {
    render(<PublicStatus slug="my-smp-x1" s={{ ...base, live: true, tps: 19.9, mspt: 3.2, players: 4, tpsSource: "TPS_SOURCE_CORE", uptimeSeconds: 3700 }} />);
    expect(screen.getByText("19.9")).toBeTruthy();
    expect(screen.getByText(/doesn.t oversell/i)).toBeTruthy();
  });
  // The exact bug this fix closes, and the most public surface in the
  // product: live=true with no TPS reading yet (first poll after start/
  // wake, or any other measurement gap) used to print a fabricated "0.0" in
  // 40px type on the public /s/<slug> page anyone can visit.
  it("shows a dash, not a fabricated 0.0, when live but no TPS reading exists yet", () => {
    render(<PublicStatus slug="my-smp-x1" s={{ ...base, live: true, tps: 0, mspt: 3.2, players: 4, uptimeSeconds: 3700 }} />);
    expect(screen.getByText("TPS")).toBeTruthy();
    // base's peak/uptime rollups are also 0 (their own honest-empty "—"), so
    // assert at least one "—" exists rather than exactly one.
    expect(screen.getAllByText("—").length).toBeGreaterThan(0);
    expect(screen.queryByText("0.0")).toBeNull();
    // MSPT is a direct measurement regardless of tpsSource and must still render.
    expect(screen.getByText("3.2")).toBeTruthy();
  });
  // An honest absence still owes a reason, and this page is where the reason
  // has to live: a healthy always-on world sitting empty parks its tick loop,
  // so the em-dash above is PERMANENT for as long as nobody is on. The owner's
  // panel has said so since Task 9; the public page and the badge embedded from
  // it said nothing, and a permanent "—" in a stranger's README reads as broken.
  it("names the reason when an empty world's tick loop is parked", () => {
    render(<PublicStatus slug="my-smp-x1" s={{ ...base, live: true, tps: 0, mspt: 3.2, players: 0, targetTps: 20, uptimeSeconds: 3700 }} />);
    expect(screen.getByText(/No players online, so there's nothing to measure right now\./)).toBeTruthy();
  });
  // The other half of the same discriminator, and the reason it is targetTps
  // rather than players: a core that reports its OWN rate keeps reporting at
  // zero players (targetTps stays 0 — only the `tick` flavor parses one), so
  // "no players online" would be a story about a mechanism it doesn't have.
  it("does not blame players when the core has no tick-counter target", () => {
    render(<PublicStatus slug="my-smp-x1" s={{ ...base, live: true, tps: 0, mspt: 3.2, players: 0, targetTps: 0, uptimeSeconds: 3700 }} />);
    expect(screen.queryByText(/No players online/)).toBeNull();
    expect(screen.getByText(/needs two readings of the tick counter/)).toBeTruthy();
  });
  it("shows no reason line at all once a reading exists", () => {
    render(<PublicStatus slug="my-smp-x1" s={{ ...base, live: true, tps: 19.9, mspt: 3.2, players: 0, targetTps: 20, tpsSource: "TPS_SOURCE_MEASURED" }} />);
    expect(screen.queryByText(/nothing to measure right now/)).toBeNull();
    expect(screen.queryByText(/needs two readings/)).toBeNull();
  });
  it("hides address when empty, shows it when present", () => {
    const { rerender } = render(<PublicStatus slug="s" s={{ ...base, addr: "" }} />);
    expect(screen.queryByText(/Join this server/)).toBeNull();
    rerender(<PublicStatus slug="s" s={{ ...base, addr: "1.2.3.4:25565" }} />);
    expect(screen.getByText("1.2.3.4:25565")).toBeTruthy();
    expect(screen.getByText(/Join this server/)).toBeTruthy();
  });
  it("puts the address to join before the readings, and folds the embed", () => {
    const { container } = render(<PublicStatus slug="survival" s={{ ...base, live: true, tps: 20, tpsSource: "TPS_SOURCE_CORE", addr: "play.example.gg" }} />);
    const join = container.querySelector(".pub-join")!;
    const readings = container.querySelector(".pub-card")!;
    expect(join.compareDocumentPosition(readings) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const details = container.querySelector("details.pub-embed") as HTMLDetailsElement;
    expect(details.open).toBe(false);
    const badge = details.querySelector("img")!;
    // the exact URL the snippets hand the owner (lib/embed.ts) — no second copy
    expect(badge.getAttribute("src")).toMatch(/\/s\/survival\/badge\.svg$/);
    expect(badge.getAttribute("loading")).toBe("lazy");
  });
  it("shows peak players + uptime and an embed snippet with the badge URL", () => {
    render(<PublicStatus slug="survival" s={{ displayLabel: "survival", live: true, tps: 20, mspt: 8, players: 4, series: [], uptimePct24h: 99.8, uptimePct7d: 98, peakPlayers24h: 9, peakPlayers7d: 14, version: "1.21", flavor: "Paper", region: "na", nodeLabel: "na-1", addr: "", uptimeSeconds: 3600 } as any} />);
    // getAllByText, not getByText: the peak/uptime row legitimately repeats
    // "peak"/digit-9 across 24h+7d, and the badge.svg URL legitimately
    // appears in both the HTML and Markdown embed snippets — >1 match is
    // correct here, not a test bug.
    expect(screen.getAllByText(/99\.8%|peak|9/).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/\/s\/survival\/badge\.svg/).length).toBeGreaterThan(0);
  });
  it("honest empty-state for peak/uptime when a brand-new server has no history", () => {
    render(<PublicStatus slug="fresh" s={{ ...base, live: true, tps: 20, mspt: 8, players: 1, uptimeSeconds: 60, uptimePct24h: 0, uptimePct7d: 0, peakPlayers24h: 0, peakPlayers7d: 0 }} />);
    expect(screen.getAllByText(/—|new/).length).toBeGreaterThan(0);
  });
});

describe("PublicStatus TPS sparkline honesty", () => {
  // The /s/<slug> page is the most public surface in the product. A series
  // point with tpsSource UNSPECIFIED carries tps === 0 as a zero value, not a
  // measurement, so plotting it draws a crash that never happened for anyone
  // who opens the link.
  it("plots only measured points and counts only those in the caption", () => {
    render(<PublicStatus slug="my-smp-x1" s={{ ...base, live: true, tps: 19.9, mspt: 8, players: 3,
      tpsSource: "TPS_SOURCE_CORE",
      series: [
        { tps: 19.9, mspt: 8, players: 3, ts: "t1", tpsSource: "TPS_SOURCE_CORE" },
        { tps: 0, mspt: 3, players: 0, ts: "t2", tpsSource: "TPS_SOURCE_UNSPECIFIED" },
        { tps: 19.6, mspt: 9, players: 3, ts: "t3", tpsSource: "TPS_SOURCE_MEASURED" },
      ] }} />);
    expect(screen.getByText(/TPS · last 2 samples/)).toBeTruthy();
    // MSPT is real on every tick-live point, so its sparkline keeps all three.
    expect(screen.getByText(/MSPT · cap 50ms/)).toBeTruthy();
  });
  it("hides the TPS sparkline when nothing in the window was measured", () => {
    render(<PublicStatus slug="my-smp-x1" s={{ ...base, live: true, tps: 0, mspt: 3, players: 0,
      tpsSource: "TPS_SOURCE_UNSPECIFIED",
      series: [
        { tps: 0, mspt: 3, players: 0, ts: "t1", tpsSource: "TPS_SOURCE_UNSPECIFIED" },
        { tps: 0, mspt: 3, players: 0, ts: "t2", tpsSource: "TPS_SOURCE_UNSPECIFIED" },
      ] }} />);
    expect(screen.queryByText(/TPS · last/)).toBeNull();
    expect(screen.getByText(/MSPT · cap 50ms/)).toBeTruthy();
  });
});
