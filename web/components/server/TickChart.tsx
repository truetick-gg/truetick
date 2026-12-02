"use client";
import { useEffect, useRef, useState } from "react";
import { GAP_READOUT, hhmm, readoutText, type TickBucket, type TickHistoryPayload } from "@/lib/tick-buckets";

// Three panels sharing one x-axis and one crosshair: TPS against its target,
// p95 tick time on its own scale, players as context. Never a dual axis —
// a rate and a duration on one plot invites reading one line against the
// other's scale.
//
// Players are here because they are the question the owner actually has:
// "it lagged at 03:14 — what else was true at 03:14?". TickMinute has carried
// players since the table was created; nothing rendered it until now.

// The chart used to render at a hardcoded 720px regardless of its parent's
// actual width (a wider dashboard column just left dead space on the
// right). FALLBACK_WIDTH is now only the viewBox width used for the very
// first render — server and client both start here, so hydration compares
// identical markup — and it is also what every environment without
// ResizeObserver (jsdom, i.e. every test in this file, and any other
// consumer lacking the API) is stuck on forever, which is exactly what the
// pre-fix constant already was for everyone. A live ResizeObserver on the
// wrapping <div> (see ref below) replaces it with the real measured width
// once mounted in a browser.
const FALLBACK_WIDTH = 720;
// A transient near-zero measurement (an ancestor mid-layout, briefly
// display:none, etc.) must not reach the scales below — dividing by a
// near-zero span would collapse every x-coordinate onto the same point.
// Generous enough to never bind on any real container.
const MIN_WIDTH = 240;
const PAD_X = 6;
const PANEL_H = 60;
const PANEL_GAP = 28;
// Room for a panel's own axis label ABOVE its plot. The previous chart
// reserved 4px for a 10px label, so the top label's ascender rendered outside
// the viewBox and prod showed it sliced in half.
const LABEL_H = 14;
const AXIS_LABEL_H = 16;
const GAP_MARKER_HALF_H = 8;
const ONE_MINUTE_MS = 60_000;

type PanelKey = "tps" | "mspt-p95" | "players";

function contiguous(a: TickBucket, b: TickBucket): boolean {
  return b.startMs - a.startMs <= (a.endMs - a.startMs) + 1_000;
}

// Runs of buckets that are adjacent in time AND carry the value being drawn.
// A break is a real absence: no bucket at all, or no p95 in this one.
function runs(buckets: readonly TickBucket[], has: (b: TickBucket) => boolean): TickBucket[][] {
  const out: TickBucket[][] = [];
  let cur: TickBucket[] = [];
  for (const b of buckets) {
    if (!has(b)) { if (cur.length) out.push(cur); cur = []; continue; }
    if (cur.length && !contiguous(cur[cur.length - 1], b)) { out.push(cur); cur = []; }
    cur.push(b);
  }
  if (cur.length) out.push(cur);
  return out;
}

// The chart's real rendered height for a given hasP95 — exported so a
// loading skeleton (TickHistoryPanel) can reserve the actual space instead
// of a guessed constant that matches neither the with-p95 nor the
// without-p95 shape and makes the layout jump when the real chart lands.
export function chartHeight(hasP95: boolean): number {
  const panelCount = hasP95 ? 3 : 2;
  return LABEL_H + panelCount * PANEL_H + (panelCount - 1) * PANEL_GAP + AXIS_LABEL_H;
}

// Runs of buckets that are adjacent in time AND carry the value being drawn
// (from `runs` above) include every length-1 run — a bucket with no
// neighbour on either side. pathOf's "M x,y" for such a run has no "L" and
// SVG renders nothing for it, so a real, isolated reading (a 1-2 minute
// awake stretch between two sleeps, common under wake-on-join) would
// silently vanish. dotsOf pulls those lone buckets out so the caller can
// give each one a small dot instead, in the same coordinate space and
// series as its line.
function dotsOf(segs: readonly TickBucket[][], k: PanelKey, value: (b: TickBucket) => number, mid: (b: TickBucket) => number, yOf: (k: PanelKey, v: number) => number) {
  return segs.filter((seg) => seg.length === 1).map((seg) => seg[0])
    .map((b) => ({ b, cx: mid(b), cy: yOf(k, value(b)) }));
}

// Gap markers for a panel OTHER than TPS: a break in THIS panel's own runs,
// which is not always the same set of gaps the TPS summary (summarizeWindow)
// carries — a bucket can hold a perfectly good TPS reading while its core
// reported no p95 tail at all, a gap that belongs to the p95 panel alone. Returns pixel
// x-coordinates (via the caller's own `mid`), covering leading/trailing
// absence against the full bucket list as well as internal breaks.
function panelGapXs(all: readonly TickBucket[], segs: readonly TickBucket[][], mid: (b: TickBucket) => number): number[] {
  if (all.length === 0) return [];
  if (segs.length === 0) return [(mid(all[0]) + mid(all[all.length - 1])) / 2];
  const out: number[] = [];
  if (segs[0][0] !== all[0]) out.push((mid(all[0]) + mid(segs[0][0])) / 2);
  for (let i = 0; i < segs.length - 1; i++) {
    out.push((mid(segs[i][segs[i].length - 1]) + mid(segs[i + 1][0])) / 2);
  }
  const lastSeg = segs[segs.length - 1];
  if (lastSeg[lastSeg.length - 1] !== all[all.length - 1]) {
    out.push((mid(lastSeg[lastSeg.length - 1]) + mid(all[all.length - 1])) / 2);
  }
  return out;
}

// DiagnosticMarker is the sliver of a lag-diagnostics snapshot (Task 9-12)
// this chart needs to place a marker: an id to announce on click, and the
// moment it was taken. The caller (TickHistoryPanel) owns fetching the real
// list — this component stays a pure function of what it's handed, same as
// every other prop here.
export type DiagnosticMarker = { id: string; createdAtMs: number };

// diagnosticMarkers pairs each diagnostic with the ONE bucket the chart
// actually drew that covers its timestamp. Same principle the tick-history
// route handler's hasP95 already follows ("derived from the buckets the
// chart actually draws, not from raw rows"): a diagnostic outside the
// domain, or landing in a stretch with no bucket at all (no tick data there
// — the server was asleep, say), gets no marker instead of one anchored to
// a guess. Exported for direct unit coverage, same as chartHeight above.
export function diagnosticMarkers(
  diagnostics: readonly DiagnosticMarker[],
  buckets: readonly TickBucket[],
): { id: string; bucket: TickBucket }[] {
  const out: { id: string; bucket: TickBucket }[] = [];
  for (const d of diagnostics) {
    const bucket = buckets.find((b) => d.createdAtMs >= b.startMs && d.createdAtMs < b.endMs);
    if (bucket) out.push({ id: d.id, bucket });
  }
  return out;
}

// tt:diagnostic-select is a window-level event, not a prop callback: the
// diagnostics card (DiagnosticsPanel) and this chart live in separate
// collapsible cards on the server-detail page with no shared parent state
// (page.tsx is a server component and cannot hold the "which one is
// expanded" client state itself). A marker click announces the id; the
// panel that owns the detail view listens and reacts — same decoupling a
// DOM custom event is for, and it keeps this chart from needing to know
// DiagnosticsPanel exists at all.
export const DIAGNOSTIC_SELECT_EVENT = "tt:diagnostic-select";

export function TickChart({ payload, targetTps, diagnostics }: {
  payload: TickHistoryPayload; targetTps: number; diagnostics?: readonly DiagnosticMarker[];
}) {
  const [hover, setHover] = useState<{ x: number; bucket?: TickBucket } | null>(null);
  const wrapRef = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(FALLBACK_WIDTH);
  const { buckets, bucketMinutes, domainStartMs, domainEndMs, summary, hasP95 } = payload;

  // Feeds the wrapping <div>'s real measured width straight into the viewBox
  // coordinate space, so the geometry below draws at native resolution
  // instead of being CSS-stretched from a fixed 720. `typeof ResizeObserver
  // === "undefined"` guards jsdom (no such global at all — every test in
  // this file runs here) and any other host lacking the API; both simply
  // stay on FALLBACK_WIDTH forever, same as before this fix existed.
  useEffect(() => {
    if (typeof ResizeObserver === "undefined") return;
    const el = wrapRef.current;
    if (!el) return;
    const ro = new ResizeObserver((entries) => {
      const measured = entries[0]?.contentRect.width;
      if (measured && Number.isFinite(measured)) setWidth(Math.max(MIN_WIDTH, measured));
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const span = Math.max(domainEndMs - domainStartMs, ONE_MINUTE_MS);
  const x = (t: number) => PAD_X + Math.min(1, Math.max(0, (t - domainStartMs) / span)) * (width - 2 * PAD_X);
  const mid = (b: TickBucket) => x((b.startMs + b.endMs) / 2);

  // targetTps <= 0 falls back to 20 as an axis ceiling, not as a claim —
  // the same silent default the tiles' own sparkline already uses.
  const tpsCap = targetTps > 0 ? targetTps : 20;
  const p95Cap = Math.max(50, ...buckets.map((b) => b.p95Max ?? 0)) * 1.05;
  const playersCap = Math.max(1, ...buckets.map((b) => b.playersMax));

  const panels: PanelKey[] = hasP95 ? ["tps", "mspt-p95", "players"] : ["tps", "players"];
  const panelY = (k: PanelKey) => LABEL_H + panels.indexOf(k) * (PANEL_H + PANEL_GAP);
  const totalH = chartHeight(hasP95);

  const yOf = (k: PanelKey, v: number) => {
    const cap = k === "tps" ? tpsCap : k === "mspt-p95" ? p95Cap : playersCap;
    return PANEL_H - (Math.min(Math.max(v, 0), cap) / cap) * PANEL_H;
  };
  const pathOf = (segs: TickBucket[][], k: PanelKey, value: (b: TickBucket) => number) =>
    segs.map((seg) => seg.map((b, i) => `${i === 0 ? "M" : "L"} ${mid(b).toFixed(1)},${yOf(k, value(b)).toFixed(1)}`).join(" "));

  const tpsRuns = runs(buckets, () => true);
  const p95Runs = runs(buckets, (b) => (b.p95Max ?? 0) > 0);
  const playerRuns = runs(buckets, () => true);
  const markers = diagnosticMarkers(diagnostics ?? [], buckets);

  const onMove = (e: React.PointerEvent<SVGRectElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    // jsdom (the test environment) has no PointerEvent constructor at all —
    // fireEvent.pointerMove falls back to a plain Event, so e.clientX arrives
    // as undefined, not just a small/zero number — and every element's rect
    // is zero-size there too. Neither happens in a real browser, but the
    // fallback still has to be a DEFINED position (the plot's own left edge)
    // instead of letting NaN reach every downstream coordinate silently.
    const usable = rect.width > 0 && Number.isFinite(e.clientX);
    const rawPx = usable ? ((e.clientX - rect.left) / rect.width) * width : PAD_X;
    const px = Math.min(width - PAD_X, Math.max(PAD_X, rawPx));
    const t = domainStartMs + ((px - PAD_X) / (width - 2 * PAD_X)) * span;
    setHover({ x: px, bucket: buckets.find((b) => t >= b.startMs && t < b.endMs) });
  };

  const datedBoth = new Date(domainStartMs).toISOString().slice(0, 10) !== new Date(domainEndMs).toISOString().slice(0, 10);
  const edge = (ms: number) => (datedBoth ? `${new Date(ms).toISOString().slice(0, 10)} ${hhmm(ms)} UTC` : `${hhmm(ms)} UTC`);

  return (
    <div ref={wrapRef}>
      <svg
        height={totalH} viewBox={`0 0 ${width} ${totalH}`} role="img"
        aria-label={hasP95
          ? "Tick health history: TPS, p95 tick time and players over the window fetched"
          : "Tick health history: TPS and players over the window fetched"}
        // No `width` attribute: that is the bug this fix removes — a bare
        // pixel width there pins the rendered CSS size regardless of the
        // parent's actual width. `width: "100%"` here lets the wrapping
        // <div> (measured by the ResizeObserver above) decide the real
        // size instead; `height` stays an explicit constant so the chart
        // never grows taller just because it grew wider.
        // "pan-y", not "none": a swipe starting on the chart (full-width on
        // phone) must still scroll the page vertically. A horizontal drag
        // still reaches the crosshair overlay below.
        style={{ width: "100%", height: totalH, display: "block", touchAction: "pan-y" }}
      >
        {/* --- TPS --- */}
        {/* The axis label sits OUTSIDE the panel's translated <g>, with its own
            absolute y, not a negative local offset: an SVG <text>'s y attribute
            is not composed with an ancestor's transform for anyone reading the
            attribute directly (a screen reader, a test, a diffing tool), and the
            old chart's negative-offset label was exactly this — clipped in half
            because nothing about "y=-4" on its own says where it really lands. */}
        <text data-testid="tc-axis-label" x={0} y={panelY("tps") - 4} className="mono" fontSize={10} fill="var(--text-mute)">TPS · 0-{tpsCap}</text>
        <g transform={`translate(0, ${panelY("tps")})`}>
          <line x1={0} y1={PANEL_H} x2={width} y2={PANEL_H} stroke="var(--line)" />
          {buckets.filter((b) => b.lagging).map((b) => (
            // Anchored at the bucket's own startMs — a BAND convention,
            // matching its width (which spans the whole bucket) — not at
            // mid(b) minus a marker-sized offset (a POINT convention). The
            // old anchor put the band about a third of a bucket to the
            // right of the minute it was marking on a 1h window.
            <rect key={"lag-" + b.startMs} data-lagging="true" x={x(b.startMs)} y={0}
              width={Math.max(4, x(b.endMs) - x(b.startMs))} height={PANEL_H} fill="var(--bad)" opacity={0.25} />
          ))}
          {/* The band is what keeps an aggregate honest: a mean over 14 minutes
              would hide a single minute that fell to 3 TPS. At one minute per
              bucket min == mean == max, so there is nothing to draw. */}
          {bucketMinutes > 1 && tpsRuns.map((seg, i) => (
            <path key={"band-" + i} data-testid="tc-band" fill="var(--grass)" fillOpacity={0.18} stroke="none"
              d={
                seg.map((b, j) => `${j === 0 ? "M" : "L"} ${mid(b).toFixed(1)},${yOf("tps", b.tpsMax).toFixed(1)}`).join(" ") +
                " " +
                [...seg].reverse().map((b) => `L ${mid(b).toFixed(1)},${yOf("tps", b.tpsMin).toFixed(1)}`).join(" ") +
                " Z"
              } />
          ))}
          {pathOf(tpsRuns, "tps", (b) => b.tpsMean).map((d, i) => (
            <path key={"tps-" + i} data-series="tps" d={d} fill="none" stroke="var(--grass)" strokeWidth={2} strokeLinecap="butt" />
          ))}
          {/* A run of exactly one bucket has no line to draw (pathOf's lone
              "M" is invisible) — give it a dot instead, so an isolated real
              minute between two gaps is still visible, not silently dropped. */}
          {dotsOf(tpsRuns, "tps", (b) => b.tpsMean, mid, yOf).map(({ b, cx, cy }) => (
            <circle key={"tps-pt-" + b.startMs} data-point="tps" cx={cx} cy={cy} r={2.5} fill="var(--grass)" />
          ))}
          {bucketMinutes === 1 && buckets.filter((b) => b.thin).map((b) => (
            <circle key={"thin-" + b.startMs} data-thin="true" cx={mid(b)} cy={yOf("tps", b.tpsMean)} r={3}
              fill="var(--grass)" fillOpacity={0.35} stroke="var(--text-mute)" strokeDasharray="1.5 1.5" />
          ))}
          {summary.gapMidpointsMs.map((t) => (
            <line key={"gap-" + t} data-gap="true" x1={x(t)} x2={x(t)}
              y1={PANEL_H / 2 - GAP_MARKER_HALF_H} y2={PANEL_H / 2 + GAP_MARKER_HALF_H}
              stroke="var(--text-mute)" strokeDasharray="2 2" />
          ))}
        </g>

        {/* --- p95, dropped entirely when the window holds no tail at all --- */}
        {hasP95 && (
          <>
            <text x={0} y={panelY("mspt-p95") - 4} className="mono" fontSize={10} fill="var(--text-mute)">p95 MSPT · 0-{p95Cap.toFixed(0)}ms</text>
            <g data-testid="tc-p95-panel" transform={`translate(0, ${panelY("mspt-p95")})`}>
              <line x1={0} y1={PANEL_H} x2={width} y2={PANEL_H} stroke="var(--line)" />
              {pathOf(p95Runs, "mspt-p95", (b) => b.p95Max ?? 0).map((d, i) => (
                <path key={"p95-" + i} data-series="mspt-p95" d={d} fill="none" stroke="var(--text-dim)" strokeWidth={1.5} strokeLinecap="butt" />
              ))}
              {dotsOf(p95Runs, "mspt-p95", (b) => b.p95Max ?? 0, mid, yOf).map(({ b, cx, cy }) => (
                <circle key={"p95-pt-" + b.startMs} data-point="mspt-p95" cx={cx} cy={cy} r={2.5} fill="var(--text-dim)" />
              ))}
              {/* A tail-less stretch is its own kind of gap: a bucket can hold
                  a fine TPS reading while its core reported no p95 at all.
                  Derived from THIS panel's own runs, not the TPS summary, so
                  the two panels never silently share a marker that means
                  something different on each. */}
              {panelGapXs(buckets, p95Runs, mid).map((px, i) => (
                <line key={"p95gap-" + i} data-gap="true" x1={px} x2={px}
                  y1={PANEL_H / 2 - GAP_MARKER_HALF_H} y2={PANEL_H / 2 + GAP_MARKER_HALF_H}
                  stroke="var(--text-mute)" strokeDasharray="2 2" />
              ))}
            </g>
          </>
        )}

        {/* --- players --- */}
        <text x={0} y={panelY("players") - 4} className="mono" fontSize={10} fill="var(--text-mute)">Players · 0-{playersCap}</text>
        <g transform={`translate(0, ${panelY("players")})`}>
          <line x1={0} y1={PANEL_H} x2={width} y2={PANEL_H} stroke="var(--line)" />
          {pathOf(playerRuns, "players", (b) => b.playersMax).map((d, i) => (
            <path key={"pl-" + i} data-series="players" d={d} fill="none" stroke="var(--text-dim)" strokeWidth={1.2} strokeLinecap="butt" />
          ))}
          {dotsOf(playerRuns, "players", (b) => b.playersMax, mid, yOf).map(({ b, cx, cy }) => (
            <circle key={"pl-pt-" + b.startMs} data-point="players" cx={cx} cy={cy} r={2.5} fill="var(--text-dim)" />
          ))}
        </g>

        {hover && (
          <line x1={hover.x} x2={hover.x} y1={LABEL_H} y2={totalH - AXIS_LABEL_H}
            stroke="var(--text)" strokeWidth={1} opacity={0.5} pointerEvents="none" />
        )}

        <text x={0} y={totalH - 2} className="mono" fontSize={10} fill="var(--text-mute)">{edge(domainStartMs)}</text>
        <text x={width} y={totalH - 2} textAnchor="end" className="mono" fontSize={10} fill="var(--text-mute)">{edge(domainEndMs)}</text>

        <rect data-testid="tc-overlay" x={0} y={0} width={width} height={totalH} fill="transparent"
          onPointerMove={onMove} onPointerLeave={() => setHover(null)} />

        {/* Markers for lag-diagnostics auto-snapshots (Task 12), painted
            AFTER tc-overlay on purpose: SVG hit-tests in document order like
            HTML, so a marker declared before the overlay would have every
            one of its own pointer events swallowed by the full-chart
            transparent rect sitting on top of it. Placed in absolute chart
            coordinates (not nested inside the tps panel's own translated
            <g>) so this block can live here, after the overlay, without
            re-deriving panelY("tps") twice. */}
        {markers.map(({ id, bucket }) => (
          <circle
            key={"diag-" + id}
            data-testid="tc-diag-marker"
            data-diagnostic-id={id}
            cx={mid(bucket)}
            cy={panelY("tps") + yOf("tps", bucket.tpsMean)}
            r={4.5}
            fill="var(--surface)"
            stroke="var(--warn)"
            strokeWidth={2}
            role="button"
            tabIndex={0}
            aria-label="Lag diagnostic snapshot — open its breakdown"
            style={{ cursor: "pointer" }}
            onClick={() => window.dispatchEvent(new CustomEvent(DIAGNOSTIC_SELECT_EVENT, { detail: id }))}
            onKeyDown={(e) => {
              if (e.key !== "Enter" && e.key !== " ") return;
              e.preventDefault();
              window.dispatchEvent(new CustomEvent(DIAGNOSTIC_SELECT_EVENT, { detail: id }));
            }}
          />
        ))}
      </svg>
      {/* Rendered as DOM text, not as an SVG <title>: a screen reader and a
          touch user both get the reading, and it survives being copied. */}
      <div data-testid="tc-readout" className="mchart-readout" aria-live="polite">
        {hover
          ? hover.bucket
            ? readoutText(hover.bucket, bucketMinutes, targetTps)
            : GAP_READOUT
          : ""}
      </div>
    </div>
  );
}
