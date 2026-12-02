// Server-rendered inline-SVG stacked bar chart for admin analytics v2. Same
// honesty contract as components/admin/BarChart.tsx: no client JS, every
// bucket of the range drawn (an empty bucket is a visible zero tick, not a
// gap), and a range with no data renders "no data in range" instead of a
// healthy-looking empty axis.
//
// Mark spec (dataviz skill): thin bars, 2-unit surface gap between stacked
// segments, one hairline baseline, a single axis hint (the range max) instead
// of a number on every bar. Hover layer: a native <title> per segment and per
// bucket column. Identity is never color-alone: with >= 2 series a legend
// carries every series' label and range total next to its swatch. Text stays
// in text tokens; only the marks and swatches carry series color.
//
// Values must be >= 0 (callers pass spend as positive; negative inputs are
// clamped for geometry but still reported in tooltips and legend totals).

export type StackSeries = {
  key: string;
  label: string;
  color: string;
  values: Record<string, number>; // bucket → value
};

const W = 640;

export function StackedBarChart({
  title,
  buckets,
  series,
  format,
  height = 140,
  bucketLabel,
}: {
  title: string;
  buckets: string[];
  series: StackSeries[];
  format: (v: number) => string;
  height?: number;
  bucketLabel?: (b: string) => string;
}) {
  const label = bucketLabel ?? ((b: string) => b);
  const totals = series.map((s) => buckets.reduce((acc, b) => acc + (s.values[b] ?? 0), 0));
  const columnTotals = buckets.map((b) => series.reduce((acc, s) => acc + Math.max(s.values[b] ?? 0, 0), 0));
  const max = Math.max(0, ...columnTotals);
  const anyData = series.some((s) => buckets.some((b) => (s.values[b] ?? 0) !== 0));

  const head = (
    <div className="mono fs-xs" style={{ color: "var(--text-dim)", marginBottom: 6, display: "flex", justifyContent: "space-between", gap: 8 }}>
      <span>{title}</span>
      {anyData && <span style={{ color: "var(--text-mute)" }}>max {format(max)}</span>}
    </div>
  );

  if (!anyData || buckets.length === 0) {
    return (
      <div>
        {head}
        <div className="mono fs-xs" style={{ color: "var(--text-mute)" }}>no data in range</div>
      </div>
    );
  }

  const slot = W / buckets.length;
  const barW = Math.max(1, Math.min(14, slot * 0.72));
  const segGap = 2;
  const axisY = height - 2;
  const plotH = axisY - 4;

  return (
    <div>
      {head}
      <svg
        viewBox={`0 0 ${W} ${height}`}
        width="100%"
        role="img"
        aria-label={title}
        style={{ display: "block", height: "auto" }}
      >
        <line x1={0} y1={axisY} x2={W} y2={axisY} stroke="var(--line)" strokeWidth={1} />
        {buckets.map((b, i) => {
          const x = i * slot + (slot - barW) / 2;
          const total = columnTotals[i];
          let y = axisY;
          let cum = 0;
          const columnTitle = [
            label(b),
            ...series.map((s) => `${s.label}: ${format(s.values[b] ?? 0)}`),
            ...(series.length > 1 ? [`total: ${format(total)}`] : []),
          ].join("\n");
          return (
            <g key={b} data-bucket={b}>
              <title>{columnTitle}</title>
              {/* Hit target taller and wider than the marks. */}
              <rect x={i * slot} y={0} width={slot} height={axisY} fill="transparent" />
              {total <= 0 && <rect x={x} y={axisY - 1} width={barW} height={1} fill="var(--text-mute)" />}
              {total > 0 &&
                series.map((s) => {
                  const v = Math.max(s.values[b] ?? 0, 0);
                  if (v <= 0) return null;
                  // Segment edges come from the running total, so the stack
                  // height is exactly total/max of the plot. The surface gap
                  // is cut out of the segment below it (never added on top),
                  // and skipped when the segment is too thin to give it up.
                  const bottom = y;
                  const top = axisY - ((cum += v) / max) * plotH;
                  y = top;
                  const isTop = cum >= total;
                  const span = bottom - top;
                  const segTop = !isTop && span > segGap + 1 ? top + segGap : top;
                  return (
                    <rect key={s.key} x={x} y={segTop} width={barW} height={Math.max(bottom - segTop, 0.75)} fill={s.color}>
                      <title>{`${label(b)} · ${s.label}: ${format(s.values[b] ?? 0)}`}</title>
                    </rect>
                  );
                })}
            </g>
          );
        })}
      </svg>
      <div className="mono fs-2xs" style={{ display: "flex", justifyContent: "space-between", color: "var(--text-mute)", marginTop: 4 }}>
        <span>{label(buckets[0])}</span>
        <span>{label(buckets[buckets.length - 1])}</span>
      </div>
      {series.length > 1 && (
        <div className="mono fs-xs" style={{ display: "flex", flexWrap: "wrap", gap: "4px 14px", marginTop: 8 }}>
          {series.map((s, i) => (
            <span key={s.key} style={{ display: "inline-flex", alignItems: "center", gap: 6, color: "var(--text-dim)" }}>
              <span aria-hidden style={{ width: 10, height: 10, background: s.color, display: "inline-block", borderRadius: 2 }} />
              {s.label} <span style={{ color: "var(--text)" }}>{format(totals[i])}</span>
            </span>
          ))}
        </div>
      )}
    </div>
  );
}
