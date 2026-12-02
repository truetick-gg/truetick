import { render, screen, fireEvent } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { Dashboard } from "@/components/Dashboard";
import type { ServerMetrics } from "@/lib/api";

const base = { tps: 0, mspt: 0, players: 0, live: false, cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0, series: [] };

describe("Dashboard resource tiles", () => {
  it("shows CPU% and heap RAM used/tier when memLimitMb > 0 even if not tick-live", () => {
    const m = { ...base, live: false, cpuPercent: 42, memUsedMb: 1843, memLimitMb: 4096, heapUsedMb: 1843, heapMaxMb: 3072 };
    const { getByText, queryByText, container } = render(
      <Dashboard state="running" metrics={m} serverType="FABRIC" />
    );
    expect(getByText("CPU")).toBeTruthy();
    // CPU value is split across child elements ("42" + "%" in a <span>), use container text
    expect(getByText((_, el) => (el?.textContent ?? "").replace(/\s+/g, "") === "42%")).toBeTruthy();
    expect(getByText("RAM")).toBeTruthy();
    expect(container.textContent).toMatch(/1\.8\s*\/\s*4 GB/);
    // Same trimming as fmtGB's "4 GB" — a whole-number cap must not read as
    // an oddly-precise "3.0" right next to it.
    expect(getByText(/heap cap 3 GB/)).toBeTruthy();
    expect(queryByText("TPS")).toBeNull(); // not tick-live → no TPS tile
  });

  it("does not tell a non-Vanilla core a Vanilla/Fabric version story", () => {
    // PUMPKIN reports TPS and MSPT in one `tps` line at any version, so the
    // version-floor text would be a false statement about this server. It gets the
    // ordinary waiting hint instead.
    const { getByText, queryByText } = render(
      <Dashboard state="running" metrics={{ ...base }} serverType="PUMPKIN" />
    );
    expect(queryByText(/1\.20\.3/)).toBeNull();
    expect(getByText(/no live metrics yet/i)).toBeTruthy();
  });

  it("hides resource tiles when memLimitMb is 0 (stopped)", () => {
    const { queryByText } = render(
      <Dashboard state="hibernated" metrics={{ ...base }} serverType="PAPER" />
    );
    expect(queryByText("CPU")).toBeNull();
    expect(queryByText("RAM")).toBeNull();
  });

  it("hides only the CPU tile when cpuPercent is unknown (-1) but RAM present", () => {
    const m = { ...base, cpuPercent: -1, memUsedMb: 1024, memLimitMb: 2048, heapUsedMb: 800, heapMaxMb: 1536 };
    const { queryByText, getByText } = render(
      <Dashboard state="running" metrics={m} serverType="PAPER" />
    );
    expect(queryByText("CPU")).toBeNull();
    expect(getByText("RAM")).toBeTruthy();
  });

  it("non-tick core empty-state states the limit as permanent, not 'yet'", () => {
    // No metrics -> showAnything false -> emptyHint renders. A pre-1.20.3 VANILLA
    // has no tick command at all, and no restart will produce one — the hint must
    // name the version floor rather than promise the metric is coming (ADR-0057).
    const { getByText } = render(<Dashboard state="running" serverType="VANILLA" serverVersion="1.19.2" />);
    const hint = getByText(/Tick metrics/i);
    expect(hint.textContent).not.toMatch(/\byet\b/i);
    expect(hint.textContent).toMatch(/1\.20\.3/);
  });

  it("VELOCITY proxy: RAM/CPU shown, no TPS/MSPT/Players, proxy note explains why", () => {
    // heapMaxMb: 0 is the ONLY state a proxy can be in — provision.Spec skips the
    // heap agent for profiled types, so no exporter ever listens for one. A
    // fixture with heap data here would be testing a state that cannot exist.
    // Proxy RAM is the container reading, and unlike a game server it is a real
    // measurement: proxyEnv (internal/provision/env.go) never sets
    // USE_AIKAR_FLAGS, so there is no AlwaysPreTouch pinning RSS to a constant.
    const m = { ...base, live: false, cpuPercent: 3, memUsedMb: 300, memLimitMb: 2048, heapUsedMb: 0, heapMaxMb: 0 };
    const { getByText, queryByText, container } = render(
      <Dashboard state="running" metrics={m} serverType="VELOCITY" />
    );
    expect(getByText("RAM")).toBeTruthy();
    expect(container.textContent).toMatch(/0\.3\s*\/\s*2 GB/); // container RSS against the tier
    expect(getByText("CPU")).toBeTruthy();
    expect(queryByText("TPS")).toBeNull();
    expect(queryByText("MSPT")).toBeNull();
    expect(queryByText("Players")).toBeNull(); // proxy player count isn't measured — never fabricate 0
    expect(getByText(/no world tick/i)).toBeTruthy();
    // Never the heap hint: "yet" would be a permanent lie for a class that can
    // never have heap, and the tile above it is not missing at all.
    expect(queryByText(/Live RAM usage isn't available/i)).toBeNull();
    expect(queryByText(/heap cap/i)).toBeNull();
  });

  it("VELOCITY proxy empty-state: proxy note, not the Fabric/Vanilla core text", () => {
    const { getByText } = render(<Dashboard state="hibernated" serverType="VELOCITY" />);
    const hint = getByText(/proxy/i);
    expect(hint.textContent).toMatch(/no world tick/i);
    expect(hint.textContent).not.toMatch(/Fabric and Vanilla/i);
  });

  // --- Heap-metrics tile (replaces container RSS, see spec §4) ---

  it("shows heap used against the tier, with the heap cap spelled out", () => {
    const m = { ...base, memUsedMb: 13500, memLimitMb: 16384, heapUsedMb: 4198, heapMaxMb: 12800 };
    render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    expect(document.body.textContent).toMatch(/4\.1 \/ 16 GB/);
    expect(screen.getByText(/heap cap 12\.5 GB/)).toBeTruthy();
  });

  it("never shows the container RSS number to the client", () => {
    const m = { ...base, memUsedMb: 13500, memLimitMb: 16384, heapUsedMb: 4198, heapMaxMb: 12800 };
    const { container } = render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    expect(container.textContent).not.toMatch(/13\.2/);
  });

  it("hides the RAM tile when there is no heap reading", () => {
    const m = { ...base, memUsedMb: 13500, memLimitMb: 16384 };
    render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    expect(screen.queryByText("RAM")).toBeNull();
    expect(screen.getByText("Live RAM usage isn't available for this server yet.")).toBeTruthy();
  });

  it("shows the RAM-unavailable hint next to live tick tiles when heap isn't reporting yet", () => {
    const m = { ...base, live: true, cpuPercent: 55, memUsedMb: 13500, memLimitMb: 16384, heapMaxMb: 0 };
    render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    expect(screen.queryByText("RAM")).toBeNull();
    expect(screen.getByText("CPU")).toBeTruthy();
    expect(screen.getByText("Live RAM usage isn't available for this server yet.")).toBeTruthy();
  });

  it("shows CPU tile without RAM when only the container reading is live (heap not yet reporting) — guards the showAnything deviation", () => {
    // resLive=true, heapLive=false, tickLive=false, cpuKnown=true: the one combination the
    // brief's literal `showAnything = tickLive || heapLive` formula would hide entirely.
    const m = { ...base, cpuPercent: 42, memLimitMb: 4096 };
    render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    expect(screen.getByText("CPU")).toBeTruthy();
    expect(screen.queryByText("RAM")).toBeNull();
  });

  it("RAM sparkline: hides (no NaN) when the current sample's heap read failed even though series history has valid heap data", () => {
    // The collector deliberately keeps the rest of a sample alive when a heap read fails
    // (TestScrapeKeepsSampleWhenHeapSourceFails) — heapMaxMb 0 "now" with heapMaxMb > 0 in
    // history is a real, tested-for upstream state, not hypothetical.
    const m = {
      ...base, live: true, cpuPercent: 50, memUsedMb: 13500, memLimitMb: 16384, heapUsedMb: 0, heapMaxMb: 0,
      series: [
        { tps: 19.8, mspt: 20, players: 1, ts: "t1", cpuPercent: 40, memUsedMb: 13000, memLimitMb: 16384, heapUsedMb: 4000, heapMaxMb: 12800 },
        { tps: 19.9, mspt: 21, players: 1, ts: "t2", cpuPercent: 45, memUsedMb: 13100, memLimitMb: 16384, heapUsedMb: 4200, heapMaxMb: 12800 },
      ],
    };
    const { container } = render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    expect(screen.queryByText(/RAM · heap cap/)).toBeNull();
    expect(container.innerHTML).not.toMatch(/NaN/);
  });

  it("never renders '/ 0 GB': a live heap reading with no container reading has no denominator", () => {
    // heapLive but memLimitMb == 0 is a real, tested-for upstream shape
    // (serverstats TestScrapeKeepsHeapOnlySampleWhenRCONAndResourceFail): the
    // exporter answered while docker stats hiccuped. The denominator comes from
    // memLimitMb, a DIFFERENT signal, so gating the tile on heapLive alone
    // rendered a hard "4.1 / 0 GB" — a fabricated number, not a measurement.
    const m = { ...base, heapUsedMb: 4198, heapMaxMb: 12800, memLimitMb: 0 };
    const { container } = render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    expect(container.textContent).not.toMatch(/\/\s*0 GB/);
    expect(screen.queryByText("RAM")).toBeNull();
  });

  it("empty state says 'no live metrics' once, not the same fact twice", () => {
    // The heap hint used to render inside the empty state too, directly under
    // emptyHint — where heapLive is false by construction, so it fired for every
    // hibernated/starting/Fabric server and said the same thing a second time.
    const { container } = render(<Dashboard state="hibernated" serverType="PAPER" />);
    expect(screen.queryByText(/Live RAM usage isn't available/i)).toBeNull();
    expect(container.textContent).toMatch(/No live metrics yet/);
  });
});

describe("Dashboard measured TPS", () => {
  it("labels a measured TPS and leaves a core-reported one unqualified", () => {
    // headlineTps/headlineWindowSeconds now drive the tile's number (Task 9) —
    // both fixtures need a real headline or the tile falls into the "no
    // headline yet" empty state and neither assertion below has anything to
    // find.
    const measured = { ...base, live: true, tps: 20, mspt: 0.2, players: 1, tpsSource: "TPS_SOURCE_MEASURED" as const, headlineTps: 20, headlineWindowSeconds: 60 };
    const { getByText, queryByText, getByRole, rerender } = render(
      <Dashboard state="running" metrics={measured} serverType="VANILLA" serverVersion="1.21.1" />
    );
    expect(getByText("TPS")).toBeTruthy();
    // Task 6: this qualifier now sits behind a "?" (it describes a number
    // that's already on screen) — the click reveals it before this checks
    // it is still the same, unedited string.
    fireEvent.click(getByRole("button", { name: "How this TPS is measured" }));
    expect(getByText(/measured from the world tick counter/i)).toBeTruthy();

    const coreReported = { ...base, live: true, tps: 19.8, mspt: 2.5, players: 1, tpsSource: "TPS_SOURCE_CORE" as const, headlineTps: 19.8, headlineWindowSeconds: 60 };
    rerender(<Dashboard state="running" metrics={coreReported} serverType="PAPER" serverVersion="1.21.1" />);
    expect(queryByText(/measured from the world tick counter/i)).toBeNull();
  });

  // The exact bug this fix closes: tickLive alone used to be enough to print
  // the TPS number, so a server on its first poll after start/wake (or any
  // other measurement gap) showed a fabricated "0.0" in the same red the UI
  // uses for a genuinely crashing server.
  it("shows a dash, not a fabricated 0.0, when live but no TPS reading exists yet", () => {
    const noReading = { ...base, live: true, tps: 0, mspt: 3, players: 1 };
    render(<Dashboard state="running" metrics={noReading} serverType="VANILLA" serverVersion="1.21.1" />);
    expect(screen.getByText("TPS")).toBeTruthy();
    expect(screen.getByText("—")).toBeTruthy();
    expect(screen.queryByText("0.0")).toBeNull();
    // MSPT/Players are still real measurements and must still render.
    expect(screen.getByText("3.0")).toBeTruthy();
  });
});

describe("Dashboard TPS sparkline honesty", () => {
  // A series point with tpsSource UNSPECIFIED carries tps === 0 as a zero
  // value, not a measurement (first poll after start/wake, or a
  // pause-when-empty world). Plotting it drags the line to the floor and
  // draws a crash that never happened. Dropping the point is the honest
  // interim: every plotted value was actually measured. (A true GAP in the
  // line at the right x position is Task 10.)
  // Task 6 folded these sparklines into their tiles and dropped the old
  // strip's per-chart captions ("TPS · last N samples", "MSPT · cap 50ms") —
  // stripSpanLabel now states one span for the whole strip instead. The point
  // count is checked structurally instead (the Sparkline's own <polyline>
  // carries exactly one coordinate pair per plotted value), preserving this
  // test's original intent: an unmeasured TPS point must not reach the line.
  it("plots only measured points; the MSPT sparkline keeps every sample", () => {
    const m: ServerMetrics = {
      ...base, live: true, tps: 19.9, mspt: 8, players: 2, tpsSource: "TPS_SOURCE_CORE",
      series: [
        { tps: 19.9, mspt: 8, players: 2, ts: "t1", tpsSource: "TPS_SOURCE_CORE", cpuPercent: 10, memUsedMb: 1, memLimitMb: 2, heapUsedMb: 0, heapMaxMb: 0 },
        { tps: 0, mspt: 3, players: 0, ts: "t2", tpsSource: "TPS_SOURCE_UNSPECIFIED", cpuPercent: 10, memUsedMb: 1, memLimitMb: 2, heapUsedMb: 0, heapMaxMb: 0 },
        { tps: 19.7, mspt: 9, players: 2, ts: "t3", tpsSource: "TPS_SOURCE_CORE", cpuPercent: 10, memUsedMb: 1, memLimitMb: 2, heapUsedMb: 0, heapMaxMb: 0 },
      ],
    };
    const { container } = render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    // 3 samples exist, 2 were measured — the plotted TPS line must not carry 3.
    const tpsLine = container.querySelector('svg[aria-label="TPS history"] polyline');
    expect(tpsLine).toBeTruthy();
    expect(tpsLine!.getAttribute("points")!.trim().split(/\s+/)).toHaveLength(2);
    // MSPT is real on every point (it is what makes the sample tick-live at
    // all), so its own sparkline keeps all three — the TPS gate must not
    // silently truncate an unrelated, honest series.
    const msptLine = container.querySelector('svg[aria-label="MSPT history"] polyline');
    expect(msptLine).toBeTruthy();
    expect(msptLine!.getAttribute("points")!.trim().split(/\s+/)).toHaveLength(3);
  });
  // N7 (final review): the MSPT sparkline kept max={50} from the deleted
  // strip, whose own "MSPT · cap 50ms" caption explained the ceiling — that
  // caption is gone (the tile's one-secondary-line budget), so a server at
  // 200ms now clips silently, with nothing saying so. Values at/above the
  // old fixed cap must map to DIFFERENT y-coordinates, not the same one.
  it("stretches the MSPT sparkline ceiling to the real max instead of clipping every high point flat", () => {
    const m: ServerMetrics = {
      ...base, live: true, tps: 20, mspt: 200, players: 1,
      series: [
        { tps: 20, mspt: 60, players: 1, ts: "t1", cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0 },
        { tps: 20, mspt: 200, players: 1, ts: "t2", cpuPercent: -1, memUsedMb: 0, memLimitMb: 0, heapUsedMb: 0, heapMaxMb: 0 },
      ],
    };
    const { container } = render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    const line = container.querySelector('svg[aria-label="MSPT history"] polyline')!;
    const pts = line.getAttribute("points")!.trim().split(/\s+/).map((p) => Number(p.split(",")[1]));
    // With a fixed max=50, both 60 and 200 clip to the same y (the ceiling).
    // With the real max, 60 and 200 land at different heights.
    expect(pts[0]).not.toBeCloseTo(pts[1], 1);
  });

  it("hides the TPS sparkline entirely when nothing in the window was measured", () => {
    const pt = (ts: string) => ({ tps: 0, mspt: 3, players: 0, ts, tpsSource: "TPS_SOURCE_UNSPECIFIED" as const, cpuPercent: 10, memUsedMb: 1, memLimitMb: 2, heapUsedMb: 0, heapMaxMb: 0 });
    const m: ServerMetrics = { ...base, live: true, tps: 0, mspt: 3, players: 0, tpsSource: "TPS_SOURCE_UNSPECIFIED", series: [pt("t1"), pt("t2")] };
    const { container } = render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    expect(container.querySelector('svg[aria-label="TPS history"]')).toBeNull();
    // The MSPT history is still real and still shown — a flat-zero TPS chart
    // would be the lie; an absent one is not.
    expect(container.querySelector('svg[aria-label="MSPT history"]')).toBeTruthy();
  });
});

// --- Task 9: headline tile, MSPT tail, "not keeping up" badge ---
describe("Dashboard headline TPS / tail / badge (Task 9)", () => {
  it("shows the headline rate against its target and how much ticking it was measured over", () => {
    const m: ServerMetrics = {
      ...base, live: true, players: 3, mspt: 12, msptP95: 13.2, tickStatus: "running",
      tpsSource: "TPS_SOURCE_MEASURED", headlineTps: 19.5, headlineWindowSeconds: 45, targetTps: 20,
    };
    render(<Dashboard state="running" metrics={m} serverType="VANILLA" serverVersion="1.21.1" />);
    expect(screen.getByText("19.5")).toBeInTheDocument();
    expect(screen.getByText(/of 20/)).toBeInTheDocument();
    // 45, not 60 — the amount of ticking is whatever was ACTUALLY measured,
    // never assumed. And "across 45s of ticking", not "last 45s": the server
    // sends a SUM of the steps the world provably ticked through inside its
    // window (serverstats.activeTicking), which need be neither contiguous
    // nor adjacent to now — a pause in the middle of the window, or one
    // still running right now, both produce this same number. Captioning it
    // "last 45s" claimed a continuity the number does not carry. "across",
    // not "over": in front of a quantity, English "over 45s" reads as "MORE
    // THAN 45s" — an overstatement, the exact genre of error this one
    // caption has now been fixed for three times.
    expect(screen.getByText(/across 45s of ticking/)).toBeInTheDocument();
    expect(screen.queryByText(/last 45s/)).not.toBeInTheDocument();
    expect(screen.queryByText(/over 45s/)).not.toBeInTheDocument();
    expect(screen.getByText(/p95 13.2/)).toBeInTheDocument();
    // "Not keeping up" is the badge's own literal label, present whether or
    // not the number/window detail line renders alongside it — a regex of
    // just /keep up/i does NOT match it ("keeping" != "keep "), which would
    // make this assertion pass vacuously even with the badge rendered.
    expect(screen.queryByText(/not keeping up/i)).not.toBeInTheDocument();
  });

  it("says no ticks happened at all, not 'across 30s of ticking', for a stalled world with players on it", () => {
    // The one state where "N seconds of ticking" is itself the lie. On
    // rate.go's honestZeroDelta path the counter did not advance ONCE across
    // the window, and a sample in it confirmed players online, so 0.0 is a
    // real measurement of a genuinely frozen tick loop — and counterRate
    // returns the FULL window span there (contiguous, ending at the newest
    // reading), not a sum of active steps, because there are no active steps.
    //
    // headlineTps === 0 with a nonzero window is producible ONLY here: on the
    // counter path every counted step advanced by at least one tick, so a
    // nonzero span cannot come back as exactly 0.0, and a CORE headline gets
    // no caption at all. That makes the pair a precise discriminator, not a
    // heuristic — the caption switches on the state, not on a guess.
    const m: ServerMetrics = {
      ...base, live: true, players: 4, mspt: 940, tickStatus: "lagging",
      tpsSource: "TPS_SOURCE_MEASURED", headlineTps: 0, headlineWindowSeconds: 30, targetTps: 20,
    };
    render(<Dashboard state="running" metrics={m} serverType="VANILLA" serverVersion="1.21.1" />);
    expect(screen.getByText(/no ticks in the last 30s/)).toBeInTheDocument();
    expect(screen.queryByText(/of ticking/)).not.toBeInTheDocument();
    // The 0.0 itself is a measurement here and must still be shown — this is
    // NOT the healthy-empty-world sentinel (that one has window 0 and renders
    // a dash), and the alarm is correct: people are on a server that stopped.
    expect(screen.getByText("0.0")).toBeInTheDocument();
    expect(screen.getByText(/Not keeping up: 0.0 of 20 TPS measured/)).toBeInTheDocument();
  });

  it("does not caption a core-reported headline with a poll window that isn't its own", () => {
    // rate.go's HeadlineTPS doc: a CORE headline is the mean of what the core
    // itself said, over ITS OWN internal averaging window (e.g. Paper's
    // rolling minute) — not the span of our polling. Captioning it with our
    // window would describe our poll cadence as if it were the core's.
    //
    // FORGE, not Paper 1.21.1: a CORE tpsSource + Paper/Purpur at 1.21.1 is
    // unproducible — review caught it. collector.go's flavorFor always
    // routes Paper/Purpur from 1.20.3 through the SAME tick query as Vanilla/
    // Fabric, giving TPS_SOURCE_MEASURED, never CORE. targetTps stays 0 too:
    // CORE never sets it (only the "tick" flavor does), so there is no
    // "of X" caption to assert here — that combination is covered by the
    // MEASURED test above.
    const m: ServerMetrics = {
      ...base, live: true, players: 2, mspt: 5, tickStatus: "",
      tpsSource: "TPS_SOURCE_CORE", headlineTps: 19.8, headlineWindowSeconds: 60, targetTps: 0,
    };
    render(<Dashboard state="running" metrics={m} serverType="FORGE" />);
    expect(screen.getByText("19.8")).toBeInTheDocument();
    expect(screen.queryByText(/of \d/)).not.toBeInTheDocument();
    expect(screen.queryByText(/60s of ticking/)).not.toBeInTheDocument();
  });

  it("reads as neutral, not broken, when a healthy empty world hasn't produced a headline", () => {
    // pause-when-empty: the WORLD TIME counter (`time query gametime`) that
    // rateTracker measures stays frozen with nobody online, so the LATEST
    // single poll's tpsSource reverts to TPS_SOURCE_UNSPECIFIED (rate.go's
    // honestZeroDelta) — review verified this against collector.go directly.
    // An earlier version of this fixture used tpsSource MEASURED, which
    // cannot coexist with headlineWindowSeconds: 0 (both are set together by
    // the same computation) — this is the corrected, producible state.
    // targetTps stays real (20): the tick QUERY command itself keeps
    // answering fine throughout the pause ("running", not "frozen") — it is
    // a different command from the one that goes quiet (see noHeadlineHint's
    // doc for why targetTps, not tpsSource, is the reliable discriminator).
    const m: ServerMetrics = {
      ...base, live: true, players: 0, mspt: 2, tickStatus: "running",
      tpsSource: "TPS_SOURCE_UNSPECIFIED", headlineTps: 0, headlineWindowSeconds: 0, targetTps: 20,
    };
    render(<Dashboard state="running" metrics={m} serverType="VANILLA" serverVersion="1.21.1" />);
    expect(screen.getByText(/no players online/i)).toBeInTheDocument();
    // The gotcha this guards: headlineTps is 0 as a SENTINEL here, not a
    // measurement. Reading it as "0 < 18" would fire a false "not keeping up"
    // on every idle server between sessions.
    // "Not keeping up" is the badge's own literal label, present whether or
    // not the number/window detail line renders alongside it — a regex of
    // just /keep up/i does NOT match it ("keeping" != "keep "), which would
    // make this assertion pass vacuously even with the badge rendered.
    expect(screen.queryByText(/not keeping up/i)).not.toBeInTheDocument();
    expect(screen.queryByText("0.0")).not.toBeInTheDocument();
  });

  it("reads as 'still gathering', not empty, when the same no-headline state has players online", () => {
    const m: ServerMetrics = {
      ...base, live: true, players: 4, mspt: 2, tickStatus: "running",
      tpsSource: "TPS_SOURCE_UNSPECIFIED", headlineTps: 0, headlineWindowSeconds: 0, targetTps: 20,
    };
    render(<Dashboard state="running" metrics={m} serverType="VANILLA" serverVersion="1.21.1" />);
    expect(screen.getByText(/gathering/i)).toBeInTheDocument();
    expect(screen.queryByText(/no players online/i)).not.toBeInTheDocument();
    // "Not keeping up" is the badge's own literal label, present whether or
    // not the number/window detail line renders alongside it — a regex of
    // just /keep up/i does NOT match it ("keeping" != "keep "), which would
    // make this assertion pass vacuously even with the badge rendered.
    expect(screen.queryByText(/not keeping up/i)).not.toBeInTheDocument();
  });

  it("says 'gathering', not 'no players online', for a core-reported server with zero players", () => {
    // Point-3 fix: Forge/NeoForge/Pumpkin/pre-1.20.3 Paper/Purpur never pause on
    // player count — their own /tps keeps answering fine at zero players.
    // headlineWindowSeconds == 0 for them is ALWAYS the startup gap (needs a
    // SECOND core-reported reading — HeadlineTPS's coreN >= 2 requirement),
    // never "world's asleep": saying "No players online" here would tell a
    // story about a mechanism (pause-when-empty) this core doesn't have.
    const m: ServerMetrics = {
      ...base, live: true, players: 0, mspt: 4, tickStatus: "",
      tpsSource: "TPS_SOURCE_CORE", headlineTps: 0, headlineWindowSeconds: 0, targetTps: 0,
    };
    render(<Dashboard state="running" metrics={m} serverType="FORGE" />);
    expect(screen.getByText(/gathering/i)).toBeInTheDocument();
    expect(screen.queryByText(/no players online/i)).not.toBeInTheDocument();
  });

  it("keeps a just-emptied world's still-valid trailing headline on the tile, but holds back the alarm badge", () => {
    // Round 2's "opposite bug" fix (rate.go's activeTicking/counterRate) means
    // HeadlineTPS no longer dilutes a window that crosses a pause boundary — a
    // low reading here is a GENUINE measurement of how the server ticked in
    // the real, shortened active span just before its last player left, not a
    // math artifact. The tile keeps showing it (gated on headlineWindowSeconds
    // alone, unaffected by this round). Round 3 correction: the earlier version
    // of this test also expected the BADGE to fire here — that locked in
    // exactly the false-alarm bug review found (a fully healthy, now-EMPTY
    // server reading red for up to a minute after its last player left).
    // notKeepingUp's threshold branch now requires an ACTIVE reading
    // (hasTPSReading) in addition to the headline window — tpsSource stays
    // TPS_SOURCE_UNSPECIFIED for as long as the pause lasts (it never
    // "recovers" mid-pause), so the alarm stays quiet while nobody is there to
    // be affected by a reading from moments ago. The number is not hidden —
    // only the escalation to a red claim is held back.
    const m: ServerMetrics = {
      ...base, live: true, players: 0, mspt: 60, tickStatus: "running",
      tpsSource: "TPS_SOURCE_UNSPECIFIED", headlineTps: 12.4, headlineWindowSeconds: 45, targetTps: 20,
    };
    render(<Dashboard state="running" metrics={m} serverType="VANILLA" serverVersion="1.21.1" />);
    expect(screen.getByText("12.4")).toBeInTheDocument();
    // This is the state the old "last 45s" caption was most obviously wrong
    // for: those 45 seconds ended when the last player left, and the world
    // has been parked ever since. "across 45s of ticking" states the amount
    // of ticking behind the number and claims nothing about when it happened.
    expect(screen.getByText(/across 45s of ticking/)).toBeInTheDocument();
    expect(screen.queryByText(/last 45s/)).not.toBeInTheDocument();
    expect(screen.queryByText(/not keeping up/i)).not.toBeInTheDocument();
  });

  it("quotes the core's 'lagging' word on the very first poll after wake, with no fabricated number yet", () => {
    // The product decision this branch resolves: the core's own tick query
    // can succeed (and already say "lagging") on the FIRST poll after start/
    // wake, while the counter-based tpsSource is still UNSPECIFIED
    // (rateTracker.Observe needs a SECOND poll for a delta — rate.go). The
    // core's word must not wait for our own math to catch up.
    const m: ServerMetrics = {
      ...base, live: true, players: 3, mspt: 90, tickStatus: "lagging",
      tpsSource: "TPS_SOURCE_UNSPECIFIED", headlineTps: 0, headlineWindowSeconds: 0, targetTps: 20,
    };
    render(<Dashboard state="running" metrics={m} serverType="VANILLA" serverVersion="1.21.1" />);
    // Bare label — headlineWindowSeconds is the sentinel 0, so no number is
    // fabricated alongside the quote.
    expect(screen.getByText("Not keeping up")).toBeInTheDocument();
    expect(screen.getByText(/can't keep up with the target tick rate/i)).toBeInTheDocument();
  });

  it("attributes a CORE-sourced badge number to the core, not to our own measurement", () => {
    // The tile's own number makes this distinction already (TPS_MEASURED_NOTE
    // only for MEASURED); the badge used to say "TPS measured" regardless of
    // source, misattributing the core's own self-reported number to us.
    const m: ServerMetrics = {
      ...base, live: true, players: 5, mspt: 70, tickStatus: "",
      tpsSource: "TPS_SOURCE_CORE", headlineTps: 15.2, headlineWindowSeconds: 60, targetTps: 0,
    };
    render(<Dashboard state="running" metrics={m} serverType="FORGE" />);
    expect(screen.getByText(/Not keeping up: 15\.2 TPS reported/)).toBeInTheDocument();
    expect(screen.queryByText(/TPS measured/)).not.toBeInTheDocument();
  });

  it("flags the badge when the measured headline itself is below 18, with no fabricated core quote", () => {
    const m: ServerMetrics = {
      ...base, live: true, players: 5, mspt: 70, tickStatus: "running",
      tpsSource: "TPS_SOURCE_MEASURED", headlineTps: 15.2, headlineWindowSeconds: 60, targetTps: 20,
    };
    render(<Dashboard state="running" metrics={m} serverType="VANILLA" serverVersion="1.21.1" />);
    expect(screen.getByText(/Not keeping up: 15\.2 of 20 TPS measured/)).toBeInTheDocument();
    expect(screen.queryByText(/can't keep up with the target tick rate/i)).not.toBeInTheDocument();
  });

  it("flags the badge on the core's own word even when the headline reads above 18", () => {
    const m: ServerMetrics = {
      ...base, live: true, players: 5, mspt: 60, tickStatus: "lagging",
      tpsSource: "TPS_SOURCE_MEASURED", headlineTps: 19.5, headlineWindowSeconds: 60, targetTps: 20,
    };
    render(<Dashboard state="running" metrics={m} serverType="VANILLA" serverVersion="1.21.1" />);
    expect(screen.getByText(/Not keeping up: 19\.5 of 20 TPS measured/)).toBeInTheDocument();
    expect(screen.getByText(/can't keep up with the target tick rate/i)).toBeInTheDocument();
  });

  it("shows a dash, never a fabricated number, for a node with no headline data at all — same caption as any other 'no headline yet' state", () => {
    // Review found the earlier version of this test locked in a FALSE
    // distinction: it asserted no caption at all for "no source", separate
    // from the "no headline yet" states above (which DO get a caption). But
    // the underlying signal (headlineWindowSeconds) cannot actually tell
    // "never measured" apart from "just paused" — that was exactly the
    // finding behind the tile's own number-gate fix. There is no separate
    // "true absence" rendering left to test; a caption legitimately appears
    // here too, and that is correct, not a regression.
    const m: ServerMetrics = { ...base, live: true, tps: 19.5, mspt: 42, players: 2 };
    render(<Dashboard state="running" metrics={m} serverType="PAPER" />);
    expect(screen.getByText("—")).toBeInTheDocument();
    expect(screen.queryByText("19.5")).not.toBeInTheDocument();
    expect(screen.queryByText(/not keeping up/i)).not.toBeInTheDocument();
  });

  it("explains why the p95 tail is missing instead of printing a fabricated zero", () => {
    const m: ServerMetrics = {
      ...base, live: true, players: 1, mspt: 12, msptP95: 0, tickStatus: "",
      tpsSource: "TPS_SOURCE_CORE", headlineTps: 19.9, headlineWindowSeconds: 60, targetTps: 0,
    };
    render(<Dashboard state="running" metrics={m} serverType="FORGE" serverVersion="1.20.1" />);
    expect(screen.queryByText(/p95 0/)).not.toBeInTheDocument();
    // Task 6 / ADR-0072: the em dash states the absence on screen; the WHY
    // (this exact sentence) now sits behind its own "?" — click it first.
    fireEvent.click(screen.getByRole("button", { name: "Why there is no p95 tail" }));
    expect(screen.getByText(/doesn't report/i)).toBeInTheDocument();
    // Forge never routes through the tick query at any version (collector.go's
    // flavorFor) — no version-floor story belongs on its tile at all.
    expect(screen.queryByText(/1\.20\.3/)).not.toBeInTheDocument();
  });

  it("tells a below-floor Paper/Purpur owner to upgrade — not a story about Vanilla/Fabric that isn't theirs", () => {
    // Point-1 fix: a CORE-sourced Paper/Purpur is USUALLY below 1.20.3
    // (collector.go's flavorFor routes 1.20.3+ through the same tick query
    // Vanilla/Fabric use, giving TPS_SOURCE_MEASURED instead) — the OLD
    // wording ("only Vanilla/Fabric's tick query... provides one") was false
    // for exactly this owner: their real fix is upgrading their OWN core, not
    // switching to a different one. (It is not the ONLY way to read CORE on
    // Paper/Purpur — see the next test for the other one, round 3's finding.)
    const m: ServerMetrics = {
      ...base, live: true, players: 1, mspt: 12, msptP95: 0, tickStatus: "",
      tpsSource: "TPS_SOURCE_CORE", headlineTps: 19.5, headlineWindowSeconds: 60, targetTps: 0,
    };
    render(<Dashboard state="running" metrics={m} serverType="PAPER" serverVersion="1.19.4" />);
    // Task 6: this version claim is part of msptTailHint's long WHY, which now
    // sits behind the "?" — click it first.
    fireEvent.click(screen.getByRole("button", { name: "Why there is no p95 tail" }));
    expect(screen.getByText(/1\.20\.3/)).toBeInTheDocument();
    expect(screen.queryByText(/only Vanilla\/Fabric/i)).not.toBeInTheDocument();
  });

  it("does not tell an ABOVE-floor Paper owner to upgrade — a /tick freeze fallback reads CORE too", () => {
    // Review round 3's finding: collector.go's tickStats falls back to the
    // legacy "paper" flavor on ANY execTickStats("tick") error, including
    // `/tick query` parsing as "frozen"/"sprinting" (parseTickQuery rejects
    // both regardless of version — an owner who ran `/tick freeze`, say).
    // TPS_SOURCE_CORE is therefore NOT proof of being below 1.20.3; serverType
    // alone must not be enough to print the version claim — the owner's OWN
    // version (already at/above the floor here) rules it out.
    const m: ServerMetrics = {
      ...base, live: true, players: 1, mspt: 12, msptP95: 0, tickStatus: "",
      tpsSource: "TPS_SOURCE_CORE", headlineTps: 19.5, headlineWindowSeconds: 60, targetTps: 0,
    };
    render(<Dashboard state="running" metrics={m} serverType="PAPER" serverVersion="1.21.1" />);
    // Task 6: click through to the now-hidden WHY BEFORE asserting anything —
    // InfoPopover doesn't mount its panel until opened, so the two negative
    // checks below would pass no matter what the hint said if run first
    // (review fix: they used to run pre-click and were vacuous).
    fireEvent.click(screen.getByRole("button", { name: "Why there is no p95 tail" }));
    expect(screen.queryByText(/1\.20\.3/)).not.toBeInTheDocument();
    expect(screen.queryByText(/only Vanilla\/Fabric/i)).not.toBeInTheDocument();
    // Exact string, not a /doesn't report/i substring match: P95_TAIL_ABSENT_CORE
    // ("This core doesn't report a p95 tail.") and P95_TAIL_ABSENT_BELOW_FLOOR
    // ("...below Minecraft 1.20.3 — upgrading...") both contain "doesn't
    // report" — a substring match can't tell this test's regression apart from
    // the wrong branch firing (review fix).
    expect(screen.getByText("This core doesn't report a p95 tail.")).toBeInTheDocument();
  });

  it("says nothing about which cores have a tail when the source itself is unknown — no story without evidence", () => {
    // tpsSource UNSPECIFIED/absent means live tick data hasn't told us
    // anything about this core's tail capability yet — claiming EITHER "only
    // Vanilla/Fabric" or a Paper-specific version floor here would be a
    // guess dressed as a fact, the same defect emptyHint was fixed for.
    const m: ServerMetrics = {
      ...base, live: true, players: 1, mspt: 12, msptP95: 0, tickStatus: "",
      headlineTps: 0, headlineWindowSeconds: 0, targetTps: 0,
    };
    render(<Dashboard state="running" metrics={m} serverType="PAPER" serverVersion="1.19.4" />);
    expect(screen.queryByText(/p95 0/)).not.toBeInTheDocument();
    expect(screen.queryByText(/1\.20\.3/)).not.toBeInTheDocument();
    expect(screen.queryByText(/only Vanilla\/Fabric/i)).not.toBeInTheDocument();
  });

  it("shows the real p95 tail when the core provides one", () => {
    const m: ServerMetrics = {
      ...base, live: true, players: 1, mspt: 12, msptP95: 13.2, tickStatus: "running",
      tpsSource: "TPS_SOURCE_MEASURED", headlineTps: 19.9, headlineWindowSeconds: 60, targetTps: 20,
    };
    render(<Dashboard state="running" metrics={m} serverType="VANILLA" serverVersion="1.21.1" />);
    expect(screen.getByText(/p95 13.2/)).toBeInTheDocument();
    expect(screen.queryByText(/doesn't report/i)).not.toBeInTheDocument();
  });
});

// Task 6 removed tickMinutes/tickHistoryHours/tickHistoryAsOfMs from Dashboard
// entirely — the 24h chart moved out to TickHistoryPanel (Task 5), mounted
// directly by the page (Task 7), not handed down through Dashboard anymore.
// The "Dashboard — 24h tick history chart wiring" describe block that used to
// live here (Task 10 review round 2) tested exactly that removed wiring — its
// coverage now lives in test/tick-history-panel.test.tsx instead, which tests
// the panel that does this job today.

// notKeepingUp's own pure-function tests moved to test/tps.test.ts, co-located
// with the predicate itself (web/lib/tps.ts) — see that file.

describe("Dashboard tiles — history folded into the tiles", () => {
  function metricsWith(over: Record<string, unknown> = {}) {
    const ts = (i: number) => new Date(Date.parse("2026-08-01T00:00:00Z") + i * 5_000).toISOString();
    return {
      live: true, tps: 20, mspt: 1.2, players: 1, targetTps: 20, msptP95: 1.6,
      tpsSource: "TPS_SOURCE_MEASURED", tickStatus: "ok",
      headlineTps: 20, headlineWindowSeconds: 50,
      cpuPercent: 5, memUsedMb: 600, memLimitMb: 16384, heapUsedMb: 600, heapMaxMb: 12800,
      series: [0, 1, 2, 3].map((i) => ({
        tps: 20, mspt: 1.2, players: 1, ts: ts(i), tpsSource: "TPS_SOURCE_MEASURED",
        targetTps: 20, msptP95: 1.6, tickStatus: "ok",
        cpuPercent: 5, memUsedMb: 600, memLimitMb: 16384, heapUsedMb: 600, heapMaxMb: 12800,
      })),
      ...over,
    };
  }

  it("draws each tile's history inside the tile, not as a separate row", () => {
    const { container } = render(
      <Dashboard state="running" metrics={metricsWith() as never} serverType="PAPER" serverVersion="1.21.1" />,
    );
    const tiles = [...container.querySelectorAll(".stat")];
    expect(tiles.length).toBeGreaterThan(0);
    expect(tiles.some((t) => t.querySelector("svg"))).toBe(true);
    // And nothing plots OUTSIDE a tile within the metrics block: the old strip
    // lived inside .dash-body as a sibling of .stat-row, so a leftover would
    // show up as an svg inside .dash-body with no .stat ancestor. Scoped to
    // .dash-body (not the whole container) because the header's own
    // IconGrassBlock renders an unrelated <svg> in .dash-head on every
    // render — checking the whole container would flag that permanently and
    // make this assertion pass or fail independent of the strip.
    const body = container.querySelector(".dash-body")!;
    const strays = [...body.querySelectorAll("svg")].filter((el) => !el.closest(".stat"));
    expect(strays.length).toBe(0);
  });

  it("states the measured span of the tile strip instead of a guessed cadence", () => {
    const { container } = render(
      <Dashboard state="running" metrics={metricsWith() as never} serverType="PAPER" serverVersion="1.21.1" />,
    );
    expect(container.textContent).toContain("live · last");
  });

  it("moves the TPS source qualifier behind a '?' but keeps it verbatim", () => {
    render(<Dashboard state="running" metrics={metricsWith() as never} serverType="PAPER" serverVersion="1.21.1" />);
    expect(screen.queryByText("measured from the world tick counter")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "How this TPS is measured" }));
    expect(screen.getByText("measured from the world tick counter")).toBeTruthy();
  });

  // The whole copy rule of this task in one test, and it has to discriminate:
  // asserting only that the RAM reason is visible would pass against the old
  // component too, since that half never changed. The half that DID change is
  // the p95 prose, which used to sit on screen unconditionally and must now be
  // behind the "?" — so the same fixture pins both directions at once.
  it("keeps an ABSENT-number caveat on screen while a PRESENT-number qualifier hides behind the '?'", () => {
    const { container } = render(
      <Dashboard state="running"
        metrics={metricsWith({ msptP95: 0, heapMaxMb: 0 }) as never}
        serverType="PAPER" serverVersion="1.21.1" />,
    );
    // The RAM tile can't be drawn — its reason must be visible, not hidden.
    expect(container.textContent).toContain("Live RAM usage isn't available for this server yet.");
    // The absence itself is stated on screen...
    expect(container.textContent).toContain("p95 —");
    // ...but its long explanation is not, until asked for.
    expect(container.textContent).not.toContain("This poll doesn't report a p95 tail");
    fireEvent.click(screen.getByRole("button", { name: "Why there is no p95 tail" }));
    expect(screen.getByText("This poll doesn't report a p95 tail. The next one may.")).toBeTruthy();
  });
});

describe("MSPT p95 sub-line keeps one shape across polls", () => {
  // Measured on prod 2026-08-28: two polls 4s apart rendered `p95 0.1ms` and
  // then `no p95 tail`, so the line visibly re-flowed on a healthy server under
  // LivePoller. msptP95 == 0 legitimately alternates with a real reading (see
  // api.ts's zero-means-absent convention) — the fix is the line's SHAPE, not
  // the data, so both states now read `p95 <something>`.
  const live = {
    tps: 20, mspt: 0.4, players: 0, live: true, targetTps: 20, tpsSource: "TPS_SOURCE_MEASURED",
    cpuPercent: 3, memUsedMb: 800, memLimitMb: 4096, heapUsedMb: 800, heapMaxMb: 3072, series: [],
  };

  it("renders the p95 label with a value when the poll carries a tail", () => {
    const { container } = render(
      <Dashboard state="running" metrics={{ ...live, msptP95: 0.1 } as never} serverType="PAPER" serverVersion="1.21.11" />,
    );
    expect(container.textContent).toContain("p95 0.1ms");
  });

  it("renders the same p95 label with an em dash when the poll carries none", () => {
    const { container } = render(
      <Dashboard state="running" metrics={{ ...live, msptP95: 0 } as never} serverType="PAPER" serverVersion="1.21.11" />,
    );
    expect(container.textContent).toContain("p95 —");
    // The long WHY stays behind the "?" — inline, it was what made the line
    // change length between two polls.
    expect(container.textContent).not.toContain("no p95 tail");
  });
});

describe("metrics card carries no second identity", () => {
  it("does not repeat the hostname and status chip the page header already shows", () => {
    const { container } = render(
      <Dashboard
        state="running"
        metrics={{ tps: 20, mspt: 0.4, players: 0, live: true, targetTps: 20, cpuPercent: 3,
                   memUsedMb: 800, memLimitMb: 4096, heapUsedMb: 800, heapMaxMb: 3072, series: [] } as never}
        serverType="PAPER" />,
    );
    expect(container.querySelector(".dash-head")).toBeNull();
  });
});

describe("metrics are laid out as a strip", () => {
  const live = {
    tps: 20, mspt: 0.4, players: 0, live: true, targetTps: 20, cpuPercent: 3,
    memUsedMb: 800, memLimitMb: 4096, heapUsedMb: 800, heapMaxMb: 3072, series: [],
  };

  it("uses the strip container, not the old three-column card grid", () => {
    const { container } = render(
      <Dashboard state="running" metrics={live as never} serverType="PAPER" />,
    );
    expect(container.querySelector(".metric-strip")).toBeTruthy();
    expect(container.querySelector(".stat-row")).toBeNull();
  });
});

describe("Disk cell in the metric strip", () => {
  const live = {
    tps: 20, mspt: 0.4, players: 0, live: true, targetTps: 20, cpuPercent: 3,
    memUsedMb: 800, memLimitMb: 4096, heapUsedMb: 800, heapMaxMb: 3072, series: [],
  };

  it("shows used/total and the percentage, with no bar below the warn threshold", () => {
    const { container } = render(
      <Dashboard state="running" metrics={live as never} serverType="PAPER"
        disk={{ usedGb: 0.4, totalGb: 50, pct: 1 }} />,
    );
    expect(container.textContent).toContain("Disk");
    expect(container.textContent).toContain("0.4 / 50 GB");
    expect(container.textContent).toContain("1%");
    expect(container.querySelector(".metric-strip .tile-bar")).toBeNull();
  });

  it("draws the warn bar only once the quota is nearly full", () => {
    const { container } = render(
      <Dashboard state="running" metrics={live as never} serverType="PAPER"
        disk={{ usedGb: 46, totalGb: 50, pct: 92 }} />,
    );
    expect(container.querySelector(".metric-strip .tile-bar.warn")).toBeTruthy();
  });

  it("says nothing about disk when the quota is unknown", () => {
    const { container } = render(
      <Dashboard state="running" metrics={live as never} serverType="PAPER" />,
    );
    expect(container.textContent).not.toContain("Disk");
  });

  it("shows the quota without inventing a usage figure when usage is unknown", () => {
    const { container } = render(
      <Dashboard state="running" metrics={live as never} serverType="PAPER"
        disk={{ usedGb: null, totalGb: 50, pct: 0 }} />,
    );
    expect(container.textContent).toContain("/ 50 GB");
    expect(container.textContent).not.toContain("0 / 50 GB");
    expect(container.querySelector(".metric-strip .tile-bar")).toBeNull();
  });
});

describe("RAM cell keeps its unit out of the display type size", () => {
  // On prod v2026.08.28-2 the RAM cell rendered "2.3 / 14 GB" as one 24px
  // string and wrapped onto two lines inside a 177px strip cell, while Disk —
  // which splits value from unit — stayed on one. The split is what prevents
  // the wrap, so the split is what this pins.
  const live = {
    tps: 20, mspt: 0.4, players: 0, live: true, targetTps: 20, cpuPercent: 3,
    memUsedMb: 2355, memLimitMb: 14336, heapUsedMb: 2355, heapMaxMb: 11264, series: [],
  };

  it("puts the limit and the unit in a .u span, not in the value", () => {
    const { container } = render(
      <Dashboard state="running" metrics={live as never} serverType="PAPER" />,
    );
    const ram = [...container.querySelectorAll(".stat")].find(
      (c) => c.querySelector(".k")?.textContent?.trim() === "RAM",
    )!;
    const v = ram.querySelector(".v")!;
    expect(v.textContent).toMatch(/2\.3\s*\/\s*14 GB/);
    const unit = v.querySelector(".u");
    expect(unit).toBeTruthy();
    expect(unit!.textContent).toMatch(/\/\s*14 GB/);
    // the big number itself carries no unit
    expect(v.firstChild!.textContent!.trim()).toBe("2.3");
  });
});
