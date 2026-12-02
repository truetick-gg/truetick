import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { HeroCard } from "@/components/landing/HeroCard";
import type { PublicServerStatus } from "@/lib/api";

function status(over: Partial<PublicServerStatus> = {}): PublicServerStatus {
  return {
    displayLabel: "demo", state: "running", live: true,
    tps: 20, mspt: 3.1, players: 6,
    tpsSource: "TPS_SOURCE_MEASURED", targetTps: 20, msptP95: 4.2, tickStatus: "",
    series: [
      { tps: 20, mspt: 3, players: 6, ts: "2026-08-29T10:00:00Z", tpsSource: "TPS_SOURCE_MEASURED" },
      { tps: 19.8, mspt: 3.4, players: 6, ts: "2026-08-29T10:01:00Z", tpsSource: "TPS_SOURCE_MEASURED" },
    ],
    version: "1.21.4", flavor: "PAPER", uptimeSeconds: 3600, wakesOnJoin: false,
    region: "na", nodeLabel: "na-3", addr: "demo.truetick.gg",
    uptimePct24h: 0, uptimePct7d: 0, peakPlayers24h: 0, peakPlayers7d: 0,
    ...over,
  };
}

describe("HeroCard", () => {
  it("shows the measured tick when there is a real reading", () => {
    render(<HeroCard slug="demo" status={status()} />);
    expect(screen.getByText("20.0")).toBeInTheDocument();
    expect(screen.getByText(/3\.1/)).toBeInTheDocument();
    expect(screen.getByText("6")).toBeInTheDocument();
    expect(screen.getAllByRole("link").some(a => a.getAttribute("href") === "/s/demo")).toBe(true);
  });

  it("never prints a TPS number when the source carries no reading", () => {
    render(<HeroCard slug="demo" status={status({ tpsSource: "TPS_SOURCE_UNSPECIFIED", players: 0 })} />);
    expect(screen.queryByText("20.0")).not.toBeInTheDocument();
    expect(screen.getByText(/No players online/i)).toBeInTheDocument();
  });

  // C2 (final whole-branch review): the card can't see the server's plan, so
  // it must not price the hibernated state or invent a wake time — it mirrors
  // PublicStatus.tsx's own neutral wording instead.
  it("calls the server asleep only when a join starts it, without pricing or timing the wake", () => {
    render(<HeroCard slug="demo" status={status({ state: "sleeping", live: false, wakesOnJoin: true })} />);
    expect(screen.getByText(/asleep right now/i)).toBeInTheDocument();
    expect(screen.getByText(/set to start when a player joins/i)).toBeInTheDocument();
    expect(screen.queryByText(/instant|\$0\/hr|~12s/)).not.toBeInTheDocument();
    expect(screen.queryByText("20.0")).not.toBeInTheDocument();
  });

  // Review 2026-09-26: the public API sends "sleeping" for stopped and
  // errored servers too, and an owner can turn wake-on-join off. Without
  // wakesOnJoin the card must not promise a wake.
  it("does not call a server asleep when a join won't start it", () => {
    render(<HeroCard slug="demo" status={status({ state: "sleeping", live: false, wakesOnJoin: false })} />);
    expect(screen.queryByText(/asleep/i)).not.toBeInTheDocument();
    expect(screen.getByText(/not running right now/i)).toBeInTheDocument();
  });

  // The bug this guards: `running = state === "running"` used to be the ONLY
  // check, so `!running` caught every other state — crashed, stopped,
  // provisioning — and sold each one as "asleep, saving you money". None of
  // those are scale-to-zero at work, so none of them may say "asleep".
  it("does not call a crashed server asleep", () => {
    render(<HeroCard slug="demo" status={status({ state: "crashed", live: false })} />);
    expect(screen.queryByText(/asleep/i)).not.toBeInTheDocument();
    expect(screen.queryByText(/scale-to-zero/i)).not.toBeInTheDocument();
    expect(screen.queryByText(/\$0\/hr/)).not.toBeInTheDocument();
    expect(screen.getByText(/not running right now/i)).toBeInTheDocument();
    expect(screen.queryByText("20.0")).not.toBeInTheDocument();
  });

  // A malformed payload (missing wakesOnJoin) must land in the neutral branch.
  it("treats a payload without wakesOnJoin as neutral, not asleep", () => {
    render(<HeroCard slug="demo" status={status({ state: "sleeping", live: false, wakesOnJoin: undefined as never })} />);
    expect(screen.queryByText(/asleep/i)).not.toBeInTheDocument();
    expect(screen.getByText(/not running right now/i)).toBeInTheDocument();
  });

  it("fails soft when the control plane is unreachable", () => {
    render(<HeroCard slug="demo" status={null} />);
    expect(screen.getByText(/temporarily unavailable/i)).toBeInTheDocument();
    expect(screen.queryByText("20.0")).not.toBeInTheDocument();
  });

  // Deferred item (final whole-branch review): the one reachable HeroCard
  // state with zero coverage before this fix — running, but not yet live
  // (every showcase restart passes through here on the way to LIVE). It must
  // route to noReadingReason, not to the asleep or crashed copy, and must
  // badge as ONLINE, not LIVE or ASLEEP.
  it("shows the running-but-not-yet-live state with an ONLINE badge and no reading", () => {
    render(<HeroCard slug="demo" status={status({ live: false })} />);
    expect(screen.getByText("ONLINE")).toBeInTheDocument();
    expect(screen.queryByText("LIVE")).not.toBeInTheDocument();
    expect(screen.queryByText(/asleep/i)).not.toBeInTheDocument();
    expect(screen.getByText(/No rate from the latest poll/i)).toBeInTheDocument();
    expect(screen.queryByText("20.0")).not.toBeInTheDocument();
  });

  it("plots only points that carry a reading", () => {
    const s = status({
      series: [
        { tps: 20, mspt: 3, players: 6, ts: "t1", tpsSource: "TPS_SOURCE_MEASURED" },
        { tps: 0, mspt: 0, players: 0, ts: "t2", tpsSource: "TPS_SOURCE_UNSPECIFIED" },
      ],
    });
    const { container } = render(<HeroCard slug="demo" status={s} />);
    // the unmeasured 0 must not reach the chart as a dip to the floor
    expect(container.querySelector("[data-points]")?.getAttribute("data-points")).toBe("1");
  });
});
