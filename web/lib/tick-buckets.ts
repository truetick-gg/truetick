import type { TickMinute } from "@/lib/api";
import { TPS_WARN_FLOOR } from "@/lib/tps";

// Pure tick-history math, shared by the route handler (server) and the chart
// (client). No DOM, no React — so the honesty-critical parts (what counts as
// a gap, what a bucket may claim, how a readout is worded) are testable
// without rendering anything.
//
// The load-bearing rule: DRAWING is done on buckets, COUNTING is done on raw
// minutes. A one-minute gap inside a 14-minute bucket is invisible in the
// aggregate but must still be counted — that gap is exactly what the original
// per-minute chart existed to show.

export const THIN_SAMPLES_FLOOR = 6;
export const DEFAULT_TARGET_BUCKETS = 720;

const ONE_MINUTE_MS = 60_000;
const CONTIGUOUS_SLACK_MS = 1_000;

// The sentence a crosshair over an empty stretch prints. Same claim the old
// chart's gap marker carried, worded like the TickHistoryPanel legend.
export const GAP_READOUT =
  "No tick rate for this stretch: asleep, or a rate that couldn't be measured.";

export type TickBucket = {
  startMs: number;
  endMs: number;
  minutesExpected: number;
  minutesMeasured: number;
  tpsMean: number;
  tpsMin: number;
  tpsMax: number;
  p95Max?: number;
  playersMax: number;
  samples: number;
  lagging: boolean;
  thin: boolean;
};

export type WorstStretch = {
  startMs: number;
  endMs: number;
  minutes: number;
  tpsMin: number;
  playersMax: number;
};

export type WindowSummary = {
  gaps: number;
  gapMidpointsMs: number[];
  laggingMinutes: number;
  thinMinutes: number;
  measuredMinutes: number;
  worst?: WorstStretch;
};

export type TickHistoryPayload = {
  hours: number;
  asOfMs: number;
  domainStartMs: number;
  domainEndMs: number;
  bucketMinutes: number;
  buckets: TickBucket[];
  summary: WindowSummary;
  hasP95: boolean;
};

type Pt = { t: number; m: TickMinute };

function parseMinuteMs(iso: string): number {
  const t = Date.parse(iso);
  return Number.isFinite(t) ? t : NaN;
}

function toPoints(minutes: readonly TickMinute[]): Pt[] {
  return minutes
    .map((m) => ({ t: parseMinuteMs(m.minute), m }))
    .filter((p) => Number.isFinite(p.t))
    .sort((a, b) => a.t - b.t);
}

function truncateToMinute(ms: number): number { return Math.floor(ms / ONE_MINUTE_MS) * ONE_MINUTE_MS; }
function ceilToMinute(ms: number): number { return Math.ceil(ms / ONE_MINUTE_MS) * ONE_MINUTE_MS; }

export function hhmm(ms: number): string { return new Date(ms).toISOString().slice(11, 16); }
function isoDate(ms: number): string { return new Date(ms).toISOString().slice(0, 10); }

// segments splits a sorted point list into runs where the predicate holds AND
// consecutive included points are exactly one minute apart. Moved verbatim
// from the old TickHistoryChart, which is why the slack constant travels with
// it: bucket timestamps are minute-truncated, so contiguous rows differ by
// exactly 60_000ms and a second of slack absorbs jitter without bridging a
// real missing minute.
function segments(pts: readonly Pt[], has: (p: Pt) => boolean): Pt[][] {
  const out: Pt[][] = [];
  let cur: Pt[] = [];
  for (const p of pts) {
    if (!has(p)) {
      if (cur.length) out.push(cur);
      cur = [];
      continue;
    }
    if (cur.length && p.t - cur[cur.length - 1].t > ONE_MINUTE_MS + CONTIGUOUS_SLACK_MS) {
      out.push(cur);
      cur = [];
    }
    cur.push(p);
  }
  if (cur.length) out.push(cur);
  return out;
}

// gapsOf reports every break as a midpoint to mark, plus a count: internal
// breaks always, plus a LEADING and TRAILING one against the window bounds.
//
// The edge checks deliberately do not compare raw bounds against the nearest
// row. The aggregator only ever writes a CLOSED minute (buckets.go's writeOnce
// computes now-1m truncated), so a healthy server's newest row is structurally
// at least a minute behind "now"; the trailing check therefore floors the end
// to its own minute and allows two further minutes, which is ordinary write
// lag on a busy control node and not something honest to flag. The leading
// check ceilings the start for the mirror-image reason: domainStart is an
// arbitrary instant, and the backend's own `minute >= since` filter is that
// same ceiling.
function gapsOf(segs: readonly Pt[][], domainStartMs: number, domainEndMs: number): { count: number; midpoints: number[] } {
  if (segs.length === 0) return { count: 0, midpoints: [] };
  const midpoints: number[] = [];
  let count = 0;
  const earliestPossible = ceilToMinute(domainStartMs);
  if (segs[0][0].t > earliestPossible + CONTIGUOUS_SLACK_MS) {
    count++;
    midpoints.push((domainStartMs + segs[0][0].t) / 2);
  }
  for (let i = 0; i < segs.length - 1; i++) {
    count++;
    midpoints.push((segs[i][segs[i].length - 1].t + segs[i + 1][0].t) / 2);
  }
  const latestPossible = truncateToMinute(domainEndMs);
  const last = segs[segs.length - 1];
  if (last[last.length - 1].t < latestPossible - 2 * ONE_MINUTE_MS - CONTIGUOUS_SLACK_MS) {
    count++;
    midpoints.push((last[last.length - 1].t + domainEndMs) / 2);
  }
  return { count, midpoints };
}

export function bucketize(
  minutes: readonly TickMinute[],
  opts: { domainStartMs: number; domainEndMs: number; targetBuckets?: number },
): { buckets: TickBucket[]; bucketMinutes: number } {
  const target = opts.targetBuckets ?? DEFAULT_TARGET_BUCKETS;
  const totalMinutes = Math.max(1, Math.ceil((opts.domainEndMs - opts.domainStartMs) / ONE_MINUTE_MS));
  const bucketMinutes = Math.max(1, Math.ceil(totalMinutes / target));
  const span = bucketMinutes * ONE_MINUTE_MS;
  // Anchored on the domain start, not on the first row: two fetches a minute
  // apart must not shift every boundary and redraw the whole chart differently.
  const origin = truncateToMinute(opts.domainStartMs);

  const byIndex = new Map<number, TickMinute[]>();
  for (const p of toPoints(minutes)) {
    // Both domain bounds must be checked together: minutesExpected clamps the
    // expected count for a trailing partial bucket, but minutesMeasured must be
    // clipped to match, or the readout says "2 of 1 minutes" — a contradiction
    // that is exactly what the honesty-critical contract exists to prevent.
    if (p.t < origin || p.t >= ceilToMinute(opts.domainEndMs)) continue;
    const i = Math.floor((p.t - origin) / span);
    const arr = byIndex.get(i);
    if (arr) arr.push(p.m); else byIndex.set(i, [p.m]);
  }

  const buckets: TickBucket[] = [];
  for (const [i, ms] of [...byIndex.entries()].sort((a, b) => a[0] - b[0])) {
    const startMs = origin + i * span;
    const endMs = startMs + span;
    const sampleSum = ms.reduce((a, m) => a + m.samples, 0);
    const tpsMean = sampleSum > 0
      ? ms.reduce((a, m) => a + m.tps * m.samples, 0) / sampleSum
      : ms.reduce((a, m) => a + m.tps, 0) / ms.length;
    const tails = ms.map((m) => m.msptP95 ?? 0).filter((v) => v > 0);
    // The last bucket of a window is usually shorter than the rest — claiming
    // 14 expected minutes for a stretch the window only covers 6 of would
    // overstate what is missing.
    const minutesExpected = Math.max(
      1,
      Math.min(bucketMinutes, Math.round((Math.min(endMs, ceilToMinute(opts.domainEndMs)) - startMs) / ONE_MINUTE_MS)),
    );
    buckets.push({
      startMs,
      endMs,
      minutesExpected,
      minutesMeasured: ms.length,
      tpsMean,
      tpsMin: Math.min(...ms.map((m) => m.tps)),
      tpsMax: Math.max(...ms.map((m) => m.tps)),
      p95Max: tails.length ? Math.max(...tails) : undefined,
      playersMax: Math.max(...ms.map((m) => m.players)),
      samples: sampleSum,
      lagging: ms.some((m) => m.lagging),
      thin: ms.some((m) => m.samples < THIN_SAMPLES_FLOOR),
    });
  }
  return { buckets, bucketMinutes };
}

// A minute is a worst-stretch candidate when the core called it lagging, or
// when its measured rate fell below the SAME warn floor the tiles already
// paint at (lib/tps.ts). Reusing that constant is the point: a second,
// summary-only threshold would be a number with no source.
function worstStretch(pts: readonly Pt[]): WorstStretch | undefined {
  const runs = segments(pts, (p) => p.m.lagging || p.m.tps < TPS_WARN_FLOOR);
  if (runs.length === 0) return undefined;
  let best = runs[0];
  let bestMin = Infinity;
  for (const r of runs) {
    const lo = Math.min(...r.map((p) => p.m.tps));
    if (lo < bestMin) { bestMin = lo; best = r; }
  }
  return {
    startMs: best[0].t,
    endMs: best[best.length - 1].t + ONE_MINUTE_MS,
    minutes: best.length,
    tpsMin: bestMin,
    playersMax: Math.max(...best.map((p) => p.m.players)),
  };
}

export function summarizeWindow(
  minutes: readonly TickMinute[],
  opts: { domainStartMs: number; domainEndMs: number },
): WindowSummary {
  const pts = toPoints(minutes);
  const g = gapsOf(segments(pts, () => true), opts.domainStartMs, opts.domainEndMs);
  return {
    gaps: g.count,
    gapMidpointsMs: g.midpoints,
    laggingMinutes: pts.filter((p) => p.m.lagging).length,
    thinMinutes: pts.filter((p) => p.m.samples < THIN_SAMPLES_FLOOR).length,
    measuredMinutes: pts.length,
    worst: worstStretch(pts),
  };
}

function plural(n: number, one: string, many: string): string { return n === 1 ? one : many; }

// readoutText never lets an aggregate wear a single minute's clothes: on a
// bucketed window every number carries its own quantifier and the line states
// how much of the bucket was actually measured. One number standing for
// fifteen minutes, unqualified, is a claim about resolution we cannot make.
export function readoutText(b: TickBucket, bucketMinutes: number, targetTps: number): string {
  const cap = targetTps > 0 ? ` of ${targetTps}` : "";
  const lag = b.lagging ? " · core said it couldn't keep up" : "";
  if (bucketMinutes === 1) {
    const p95 = b.p95Max != null ? ` · p95 ${b.p95Max.toFixed(1)}ms` : "";
    return `${hhmm(b.startMs)} UTC · TPS ${b.tpsMean.toFixed(1)}${cap}${p95}` +
      ` · ${b.playersMax} ${plural(b.playersMax, "player", "players")}` +
      ` · ${b.samples} ${plural(b.samples, "poll", "polls")}${lag}`;
  }
  const p95 = b.p95Max != null ? ` · p95 ${b.p95Max.toFixed(1)}ms max` : "";
  return `${hhmm(b.startMs)}–${hhmm(b.endMs - ONE_MINUTE_MS)} UTC` +
    ` · TPS ${b.tpsMean.toFixed(1)} avg${cap}, ${b.tpsMin.toFixed(1)} min${p95}` +
    ` · ${b.playersMax} players max` +
    ` · ${b.minutesMeasured} of ${b.minutesExpected} minutes measured${lag}`;
}

// Players ride along as a measured fact of the same stretch. The wording must
// never imply they caused the dip — we measured a correlation in time and
// nothing more.
//
// N4 (final review): bare HH:MM with no date reads ambiguous or backwards —
// a stretch crossing UTC midnight prints "23:50–00:11" (looks like it goes
// nowhere), and an all-window stretch on a 24h/7d window can print
// "10:16–10:15" (looks like it runs BACKWARDS, when it actually spans most
// of a day or a week). Same rule TickChart already applies to its own axis
// edges: date both ends whenever they fall on different UTC calendar days.
export function worstStretchText(w: WorstStretch, targetTps: number): string {
  const cap = targetTps > 0 ? ` of ${targetTps}` : "";
  const datedBoth = isoDate(w.startMs) !== isoDate(w.endMs);
  const edge = (ms: number) => (datedBoth ? `${isoDate(ms)} ${hhmm(ms)}` : hhmm(ms));
  return `Worst stretch: ${edge(w.startMs)}–${edge(w.endMs)} UTC, ` +
    `${w.tpsMin.toFixed(1)}${cap} TPS at its lowest, ` +
    `${w.playersMax} ${plural(w.playersMax, "player", "players")} online, ` +
    `${w.minutes} ${plural(w.minutes, "minute", "minutes")}.`;
}

// Only states that actually occurred get a chip. There is deliberately no
// "healthy" chip: that would be a verdict, and a verdict is not a measurement.
export function windowChips(s: WindowSummary): { label: string; tone: "warn" | "mute" }[] {
  const out: { label: string; tone: "warn" | "mute" }[] = [];
  if (s.laggingMinutes > 0) out.push({ label: `lagging ${s.laggingMinutes} min`, tone: "warn" });
  if (s.gaps > 0) out.push({ label: `${s.gaps} ${plural(s.gaps, "gap", "gaps")}`, tone: "mute" });
  if (s.thinMinutes > 0) out.push({ label: `${s.thinMinutes} thin ${plural(s.thinMinutes, "minute", "minutes")}`, tone: "mute" });
  return out;
}
