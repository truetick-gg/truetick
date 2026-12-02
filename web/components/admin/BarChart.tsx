// Pure server-side inline-SVG bar chart for the admin growth dashboard (admin
// analytics, slice 4, Task 3). Same honesty contract as
// components/ui/Sparkline.tsx: no client JS, no fake data — a trailing `days`
// window is always expanded day-by-day in UTC so the axis stays continuous
// even when a day has no rows (a visible zero-tick, not a gap), and a window
// with no real data renders an honest "no data" line instead of a
// healthy-looking empty axis.
//
// Colors follow the panel's existing tokens (var(--grass) primary /
// var(--text-dim) secondary / var(--text-mute) axis labels), same as
// Sparkline — no new palette introduced. Mark spec (dataviz skill): thin
// bars, a small top radius squared off at the baseline, a 2-unit surface
// gap between bars, one hairline baseline axis, and a single mono axis
// hint (the window max) instead of a label on every bar. A native SVG
// <title> on every bar (including zero-ticks) is the hover layer — no
// client JS needed for the tooltip, and it never gates the value: the
// axis hint plus the day-by-day tooltip both carry it.
function utcDayKey(ms: number): string {
  return new Date(ms).toISOString().slice(0, 10);
}

const DAY_MS = 86_400_000;

export function BarChart({
  points,
  days,
  height = 120,
  color,
  format,
  label,
}: {
  points: { day: string; value: number }[];
  days: number;
  height?: number;
  color?: string;
  format: (v: number) => string;
  label: string;
}) {
  // "Today" from real wall-clock UTC date parts (not points[0]) — the window
  // must be anchored to now even if the backend has no data for today yet.
  const now = new Date();
  const todayUTC = Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate());

  const byDay = new Map(points.map((p) => [p.day, p.value]));
  const series: { day: string; value: number }[] = [];
  for (let i = days - 1; i >= 0; i--) {
    const day = utcDayKey(todayUTC - i * DAY_MS);
    series.push({ day, value: byDay.get(day) ?? 0 });
  }

  // "No data" is strictly *no signal*: every point in the window is exactly
  // zero, including an all-empty points[] (Array.prototype.every is
  // vacuously true on []). A window where every day nets negative (refunds
  // exceed that day's top-ups — a real scenario for the revenue chart) is
  // still real data and must render the chart, not this empty-state:
  // collapsing an all-negative window into "no data" would bury the adverse
  // signal an admin most needs to see.
  const allZero = series.every((s) => s.value === 0);
  const barColor = color ?? "var(--grass)";
  const titleFor = (day: string, value: number) => `${day} · ${format(value)}`;

  if (allZero) {
    return (
      <div style={{ marginBottom: 8 }}>
        <div className="mono fs-xs" style={{ color: "var(--text-dim)", marginBottom: 6 }}>{label}</div>
        <div className="mono fs-xs" style={{ color: "var(--text-mute)" }}>no data in window</div>
      </div>
    );
  }

  // series is non-empty from here (an empty series would make allZero
  // vacuously true above). trueMax/trueMin are the *unclamped* window
  // extremes — used only for the summary hint, so it never claims a day hit
  // $0 when the real high point was itself negative.
  const trueMax = series.reduce((m, s) => Math.max(m, s.value), series[0].value);
  const trueMin = series.reduce((m, s) => Math.min(m, s.value), series[0].value);
  const hasNegative = trueMin < 0;

  // Clamp negatives to 0 for the bar geometry (a single-direction bar chart
  // can't dip below its baseline) while the <title> tooltip still reports the
  // real, possibly-negative value — see revenueByDay: a day can net negative
  // if refunds exceed that day's top-ups. Height honesty > geometry purity.
  // Flooring at 0 here only feeds the positive-bar ratio below, which is
  // never evaluated for a day whose value isn't itself > 0 — so the clamp
  // never hides a negative day's geometry, only its own baseline tick.
  const max = Math.max(trueMax, 0);
  // Mixed-sign/all-negative windows also surface the true min alongside the
  // max, so a chart full of refund-days doesn't quietly read as "max $0".
  const hintText = hasNegative ? `${format(trueMax)} · min ${format(trueMin)}` : format(max);

  const barW = 8;
  const gap = 3; // the 2px "surface gap" spec, scaled to this viewBox's units
  const slot = barW + gap;
  const width = series.length * slot;
  const axisY = height - 14; // room below the plot for the baseline + hint row
  const plotH = axisY - 10;  // room above the plot for the max-value hint text

  return (
    <div style={{ marginBottom: 8 }}>
      <div className="mono fs-xs" style={{ color: "var(--text-dim)", marginBottom: 6 }}>{label}</div>
      <svg
        width={width}
        height={height}
        viewBox={`0 0 ${width} ${height}`}
        role="img"
        aria-label={label}
        style={{ maxWidth: "100%", height: "auto", display: "block" }}
      >
        <text x={0} y={10} className="mono" fontSize={10} fill="var(--text-mute)">{hintText}</text>
        <line x1={0} y1={axisY} x2={width} y2={axisY} stroke="var(--line)" strokeWidth={1} />
        {series.map((s, i) => {
          const x = i * slot;
          const isZero = s.value <= 0;
          const barH = isZero ? 1 : Math.max(2, Math.round((Math.max(s.value, 0) / max) * plotH));
          const y = axisY - barH;
          // 4px-rounded data-end squared at the baseline: draw the full bar
          // rounded, then re-square the bottom with a small solid patch —
          // cheaper than a clip-path and never mis-renders at tiny heights.
          const rounded = !isZero && barH > 4;
          return (
            <g key={s.day} data-bar data-day={s.day} data-zero={isZero ? "true" : "false"}>
              <title>{titleFor(s.day, s.value)}</title>
              <rect x={x} y={y} width={barW} height={barH} rx={rounded ? 2 : 0} fill={barColor} />
              {rounded && <rect x={x} y={axisY - 3} width={barW} height={3} fill={barColor} />}
            </g>
          );
        })}
      </svg>
    </div>
  );
}
