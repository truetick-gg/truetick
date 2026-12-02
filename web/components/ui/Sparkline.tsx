// Tiny dependency-free SVG sparkline. Honest by design: renders nothing
// when there is no data (no fake flatlines).
//
// Style: a soft gradient area fill under the line (stroke colour → transparent)
// plus a dot on the latest sample, so the current value reads at a glance.
// The gradient id is derived from `label` (unique per chart on a page) so
// sibling sparklines don't share a <defs> — no hooks needed, SSR-safe.
export function Sparkline({
  values,
  max,
  width = 220,
  height = 48,
  stroke = "var(--grass)",
  label = "metric history",
  fill = true,
}: {
  values: number[];
  max: number;
  width?: number;
  height?: number;
  stroke?: string;
  label?: string;
  /** Draw the gradient area fill + latest-point dot (default on). */
  fill?: boolean;
}) {
  if (values.length < 2) return null;
  const stepX = width / (values.length - 1);
  const y = (v: number) => height - (Math.min(Math.max(v, 0), max) / max) * height;
  const pts = values.map((v, i) => [i * stepX, y(v)] as const);
  const line = pts.map(([x, yy]) => `${x.toFixed(1)},${yy.toFixed(1)}`).join(" ");
  const [lastX, lastY] = pts[pts.length - 1];
  // Area polygon: baseline-left → line → baseline-right (auto-closed by <polygon>).
  const area = `0,${height} ${line} ${width.toFixed(1)},${height}`;
  const gradId = "spark-" + label.replace(/[^a-z0-9]+/gi, "-").toLowerCase();

  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      role="img"
      aria-label={label}
      style={{ maxWidth: "100%", height: "auto", display: "block" }}
    >
      {fill && (
        <>
          <defs>
            <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor={stroke} stopOpacity="0.28" />
              <stop offset="100%" stopColor={stroke} stopOpacity="0" />
            </linearGradient>
          </defs>
          <polygon points={area} fill={`url(#${gradId})`} stroke="none" />
        </>
      )}
      <polyline points={line} fill="none" stroke={stroke} strokeWidth="2" />
      {fill && <circle cx={lastX.toFixed(1)} cy={lastY.toFixed(1)} r="2.5" fill={stroke} />}
    </svg>
  );
}
