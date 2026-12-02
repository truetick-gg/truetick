import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { StatusChip } from "@/components/StatusChip";
import { Dashboard } from "@/components/Dashboard";
import { HibernatedHero } from "@/components/HibernatedHero";
import { LedgerTable } from "@/components/LedgerTable";
import { GridTwinkle, CELLS } from "@/components/GridTwinkle";
import type { ServerMetrics } from "@/lib/api";

describe("StatusChip", () => {
  it("labels each lifecycle state honestly", () => {
    const { rerender } = render(<StatusChip state="running" />);
    expect(screen.getByText(/running/i)).toBeInTheDocument();
    rerender(<StatusChip state="hibernated" />);
    expect(screen.getByText(/sleeping/i)).toBeInTheDocument();
    rerender(<StatusChip state="starting" />);
    expect(screen.getByText(/starting/i)).toBeInTheDocument();
    rerender(<StatusChip state="stopping" />);
    expect(screen.getByText(/stopping/i)).toBeInTheDocument();
  });

  it("never masks install states as Sleeping", () => {
    const { rerender } = render(<StatusChip state="installing" />);
    expect(screen.getByText(/installing/i)).toBeInTheDocument();
    rerender(<StatusChip state="install_failed" />);
    expect(screen.getByText(/install failed/i)).toBeInTheDocument();
    // unknown state -> raw text, not a fake "Sleeping"
    rerender(<StatusChip state="weird_state" />);
    expect(screen.getByText(/weird_state/)).toBeInTheDocument();
  });

  it("shows unbaked hibernated as not booted yet with a calm dot", () => {
    const { container } = render(<StatusChip state="hibernated" baked={false} />);
    expect(screen.getByText(/not booted yet/i)).toBeInTheDocument();
    // Background generation is conditional (bake.go), so the chip claims no process.
    expect(screen.queryByText(/preparing/i)).toBeNull();
    // Routine background pregen (ADR-0018) is not a problem state: mute, not warn.
    expect(container.querySelector(".dot-mute")).not.toBeNull();
    expect(container.querySelector(".dot-warn")).toBeNull();
  });

  it("surfaces a failing first boot instead of hiding it behind Preparing", () => {
    const { container } = render(<StatusChip state="hibernated" baked={false} startError="boom" />);
    // startError must win over !baked — a crash-looping first boot may back off
    // up to 30 min; plain "Preparing world…" would mask it (spec §1 bonus).
    expect(screen.getByText(/first boot failed/i)).toBeInTheDocument();
    expect(container.querySelector(".dot-warn")).not.toBeNull();
  });
});

describe("HibernatedHero", () => {
  it("explains the first boot and that the server is already usable", () => {
    render(<HibernatedHero baked={false} funded addr="play.example.gg" />);
    expect(screen.getByText(/not booted yet/i)).toBeInTheDocument();
    expect(screen.queryByText(/preparing/i)).toBeNull();
    // Core message: the world is made on the first boot; nothing to wait for.
    expect(screen.getByText(/you don't have to wait/i)).toBeInTheDocument();
    expect(screen.getByText(/play\.example\.gg/)).toBeInTheDocument();
    // No autonomous-completion promise: pregen runs only on the control node,
    // so an agent-region (EU) server would never keep it.
    expect(screen.queryByText(/finishes on its own/i)).toBeNull();
    expect(screen.queryByText(/resumes automatically/i)).toBeNull();
  });

  it("says an unfunded server cannot start — no prep promises", () => {
    render(<HibernatedHero baked={false} funded={false} addr="a.gg" />);
    expect(screen.getByText(/wallet is empty/i)).toBeInTheDocument();
    expect(screen.queryByText(/finishes on its own/i)).toBeNull();
    expect(screen.queryByText(/resumes automatically/i)).toBeNull();
  });

  it("surfaces a failing first boot and points at the details block below", () => {
    render(<HibernatedHero baked={false} funded startError="boom" addr="a.gg" />);
    expect(screen.getByText(/hit a snag/i)).toBeInTheDocument();
    expect(screen.getByText(/below/i)).toBeInTheDocument();
    // No retry promise: bake retries exist only on the control node's worker.
    expect(screen.queryByText(/retrying/i)).toBeNull();
  });

  it("keeps the honest sleeping copy for baked servers only", () => {
    render(<HibernatedHero baked funded addr="a.gg" />);
    // No duration even for a baked (warm) server: the measured wakes in
    // docs/ops/fleet.md are plain servers, and a modpack takes minutes
    // (final review copy:F9) — the hero names the way back in, not a time.
    expect(screen.getByText(/costs nothing/i)).toBeInTheDocument();
    expect(screen.queryByText(/boots in seconds/i)).toBeNull();
    expect(screen.getByText(/Start it \(or a player joining wakes it\)/)).toBeInTheDocument();
  });

  it("never fabricates numbers in any variant", () => {
    for (const p of [
      { baked: false, funded: true },
      { baked: false, funded: false },
      { baked: false, funded: true, startError: "x" },
      { baked: true, funded: true },
    ]) {
      const { container, unmount } = render(<HibernatedHero {...p} addr="a.gg" />);
      expect(container.textContent ?? "").not.toMatch(/\d+\.\d/);
      unmount();
    }
  });
});

describe("Dashboard", () => {
  it("renders the headline TPS when live", () => {
    // The tile's number is headlineTps (Task 9), not the raw single-poll tps
    // field — a fixture that only sets `tps` now falls into the "no headline
    // yet" empty state, so this fixture needs both to keep meaning what its
    // name says.
    const m: ServerMetrics = {
      tps: 19.8, mspt: 2.5, players: 3, live: true, tpsSource: "TPS_SOURCE_CORE",
      headlineTps: 19.8, headlineWindowSeconds: 60,
      cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0,
      series: [{ tps: 19.8, mspt: 2.5, players: 3, ts: "t", cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0 }],
    };
    render(<Dashboard state="running" metrics={m} />);
    expect(screen.getByText(/19\.8/)).toBeInTheDocument();
  });

  it("shows honest empty state when not live — no fabricated numbers", () => {
    const m: ServerMetrics = { tps: 0, mspt: 0, players: 0, live: false, cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0, series: [] };
    const { container } = render(<Dashboard state="running" metrics={m} />);
    expect(screen.getByText(/metrics agent|no live/i)).toBeInTheDocument();
    // Honesty invariant: assert the rendered body contains no decimal number.
    expect(container.textContent ?? "").not.toMatch(/\d+\.\d/);
  });

  it("explains the version floor on a pre-1.20.3 Fabric core — not a broken agent", () => {
    const m: ServerMetrics = { tps: 0, mspt: 0, players: 0, live: false, cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0, series: [] };
    const { container } = render(
      <Dashboard state="running" serverType="FABRIC" serverVersion="1.20.1" metrics={m} />,
    );
    expect(screen.getByText(/1\.20\.3/)).toBeInTheDocument();
    expect(screen.getByText(/paper/i)).toBeInTheDocument();
    // Honesty invariant: an unavailable metric renders no measurement-shaped number.
    expect(container.textContent ?? "").not.toMatch(/\d+\.\d\s*(TPS|ms)/i);
  });

  it("gives a tick-capable Fabric core the ordinary waiting hint", () => {
    const m: ServerMetrics = { tps: 0, mspt: 0, players: 0, live: false, cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0, series: [] };
    render(<Dashboard state="running" serverType="FABRIC" serverVersion="1.21.1" metrics={m} />);
    expect(screen.getByText(/no live metrics yet/i)).toBeInTheDocument();
  });

  it("treats Forge as a tick-metric core (forge tps fallback) — default waiting hint", () => {
    const m: ServerMetrics = { tps: 0, mspt: 0, players: 0, live: false, cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0, series: [] };
    render(<Dashboard state="running" serverType="FORGE" metrics={m} />);
    expect(screen.getByText(/no live metrics yet/i)).toBeInTheDocument();
  });

  it("says the server is still starting instead of blaming the metrics agent", () => {
    const m: ServerMetrics = { tps: 0, mspt: 0, players: 0, live: false, cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0, series: [] };
    render(<Dashboard state="starting" serverType="PAPER" metrics={m} />);
    expect(screen.getByText(/is starting/i)).toBeInTheDocument();
  });
});

describe("LedgerTable", () => {
  it("renders ledger amounts in USD with sign", () => {
    render(<LedgerTable entries={[
      { id: 2, accountId: "default", ts: "2026-06-05T12:00:00Z", amountMicros: -300_000, kind: "accrual" },
      { id: 1, accountId: "default", ts: "2026-06-05T11:00:00Z", amountMicros: 10_000_000, kind: "topup", note: "paddle:evt_1" },
    ]} />);
    expect(screen.getByText("-$0.30")).toBeInTheDocument();
    // Credits show a "+" prefix for a11y (not color-only distinction)
    expect(screen.getByText("+$10.00")).toBeInTheDocument();
    // Human descriptions, not raw internal kind/note strings
    expect(screen.getByText("Usage charge (metered)")).toBeInTheDocument();
    expect(screen.getByText("Paddle top-up")).toBeInTheDocument();
  });

  it("wraps the table in a scrollable area with a sticky thead (long ledgers)", () => {
    const { container } = render(<LedgerTable entries={[
      { id: 1, accountId: "default", ts: "2026-06-05T11:00:00Z", amountMicros: 10_000_000, kind: "topup", note: "paddle:evt_1" },
    ]} />);
    // ScrollArea wrapper — same scroll affordance as other long blocks
    expect(container.querySelector(".scroll-area")).toBeInTheDocument();
    // thead cells carry the sticky hook class used by the CSS in components.css
    const stickyHead = container.querySelector(".ledger-table thead");
    expect(stickyHead).toBeInTheDocument();
  });

  it("captions a discounted charge with its list price and nothing else", () => {
    render(<LedgerTable entries={[
      { id: 3, accountId: "default", ts: "2026-09-02T12:00:00Z", amountMicros: -800_000, kind: "flat", note: "flat-day:p1:2026-09-02", listAmountMicros: -1_600_000 },
      { id: 2, accountId: "default", ts: "2026-09-01T12:00:00Z", amountMicros: -300_000, kind: "accrual", listAmountMicros: -300_000 },
      { id: 1, accountId: "default", ts: "2026-08-31T12:00:00Z", amountMicros: -300_000, kind: "accrual" },
    ]} />);
    expect(screen.getByText("list -$1.60")).toBeInTheDocument();
    expect(screen.getAllByText(/^list /)).toHaveLength(1);
  });
});

describe("GridTwinkle", () => {
  it("renders an aria-hidden decorative layer with one span per cell", () => {
    const { container } = render(<GridTwinkle />);
    const layer = container.querySelector(".twinkle");
    expect(layer).not.toBeNull();
    // Decoration must be invisible to assistive tech.
    expect(layer!.getAttribute("aria-hidden")).toBe("true");
    expect(layer!.querySelectorAll("i").length).toBe(CELLS.length);
  });

  it("quiet variant renders fewer cells and the dimming class for the panel", () => {
    const { container } = render(<GridTwinkle quiet />);
    const layer = container.querySelector(".twinkle")!;
    expect(layer.classList.contains("twinkle-quiet")).toBe(true);
    const n = layer.querySelectorAll("i").length;
    expect(n).toBeLessThan(CELLS.length);
    expect(n).toBeGreaterThan(CELLS.length / 2);
  });

  it("bands limits the cells to the first N viewport-heights (marketing home: first screen)", () => {
    const { container } = render(<GridTwinkle bands={1} />);
    const cells = container.querySelectorAll(".twinkle i");
    const expected = CELLS.filter((c) => c.ty < 100).length;
    expect(expected).toBeGreaterThan(0);
    expect(cells.length).toBe(expected);
    for (const el of Array.from(cells)) {
      expect(parseFloat((el as HTMLElement).style.getPropertyValue("--ty"))).toBeLessThan(100);
    }
  });

  it("generates a constellation with the invariants the design relies on", () => {
    const durations = new Set([7, 11, 13, 17, 19, 23]); // pairwise coprime
    let left = 0;
    let right = 0;
    let mobileVisible = 0;
    for (const c of CELLS) {
      expect(durations.has(c.dur)).toBe(true);
      // Negative delay = each cell starts mid-cycle (staggered phases).
      expect(c.delay).toBeLessThan(0);
      expect(c.gx).not.toBe(0);
      expect(c.ty).toBeGreaterThanOrEqual(0);
      if (c.gx < 0) left++;
      else right++;
      if (Math.abs(c.gx) <= 6) mobileVisible++;
    }
    // Cells must not clump on one side of the viewport…
    expect(Math.abs(left - right)).toBeLessThanOrEqual(2);
    // …and enough must sit near center to show on ~375px mobile.
    expect(mobileVisible).toBeGreaterThanOrEqual(CELLS.length / 8);
  });

  it("cells carry the CSS variables the stylesheet consumes", () => {
    const { container } = render(<GridTwinkle />);
    const cells = container.querySelectorAll<HTMLElement>(".twinkle i");
    expect(cells.length).toBeGreaterThan(0);
    for (const cell of cells) {
      // Formats are load-bearing: the stylesheet computes with these units.
      expect(cell.style.getPropertyValue("--gx")).toMatch(/^-?\d+$/);
      expect(cell.style.getPropertyValue("--ty")).toMatch(/vh$/);
      expect(cell.style.getPropertyValue("--dur")).toMatch(/s$/);
      expect(cell.style.getPropertyValue("--delay")).toMatch(/s$/);
    }
  });
});
