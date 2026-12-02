import { type Bucket, derive, fmtMs } from "@/lib/tickwait";
import { WAIT_CAUSES } from "./WaitSplit";

// Waiting for a CPU, in ms per second, one stacked bar per bucket (an hour of
// day or an hour of the timeline), split by cause. Server-rendered inline SVG,
// same contract as components/admin/BarChart.tsx: no client JS, a native
// <title> per bar as the hover layer, one hairline baseline and a single axis
// hint (the max) instead of a label on every bar. Buckets with no scheduler
// data are drawn as a dashed "not measured" slot, not as a zero bar.
export function WaitBars({
  buckets,
  slots,
  label,
  slotLabel,
  height = 140,
}: {
  buckets: Bucket[];
  /** Every slot key to draw, in order — gaps stay visible. */
  slots: number[];
  label: string;
  slotLabel: (key: number) => string;
  height?: number;
}) {
  const byKey = new Map(buckets.map(b => [b.key, b]));
  const rows = slots.map(key => {
    const b = byKey.get(key);
    if (!b || b.schedSeconds === 0) return { key, measured: false, total: 0, parts: [] as { color: string; ms: number; label: string }[] };
    const d = derive(b);
    const parts = WAIT_CAUSES.map(c => ({ color: c.color, label: c.label, ms: Number.isNaN(d[c.key]) ? 0 : d[c.key] * d.waitPerSecondMs }));
    return { key, measured: true, total: d.waitPerSecondMs, parts };
  });
  const measured = rows.filter(r => r.measured);
  if (measured.length === 0) {
    return <p className="mono fs-sm tw-muted">{label}: not measured on this host.</p>;
  }
  const max = Math.max(1, ...measured.map(r => r.total));
  const W = 720;
  const gap = 2;
  const bw = Math.max(2, (W - gap * (rows.length - 1)) / rows.length);
  const H = height;
  return (
    <figure className="tw-bars">
      <figcaption className="mono fs-xs tw-muted">
        {label} · max {fmtMs(max)} per second
      </figcaption>
      <svg viewBox={`0 0 ${W} ${H + 14}`} role="img" aria-label={label} preserveAspectRatio="none">
        {rows.map((r, i) => {
          const x = i * (bw + gap);
          if (!r.measured) {
            return (
              <g key={r.key}>
                <title>{`${slotLabel(r.key)}: not measured`}</title>
                <rect x={x} y={H - 6} width={bw} height={6} fill="none" stroke="var(--line)" strokeDasharray="2 2" />
              </g>
            );
          }
          let y = H;
          return (
            <g key={r.key}>
              <title>{`${slotLabel(r.key)}: waited ${fmtMs(r.total)} per second`}</title>
              {r.parts.map(p => {
                const h = (p.ms / max) * (H - 4);
                y -= h;
                return h > 0 ? <rect key={p.label} x={x} y={y} width={bw} height={h} fill={p.color} /> : null;
              })}
              {r.total === 0 && <rect x={x} y={H - 1} width={bw} height={1} fill="var(--text-mute)" />}
            </g>
          );
        })}
        <line x1={0} y1={H + 0.5} x2={W} y2={H + 0.5} stroke="var(--line)" strokeWidth={1} />
        <text x={0} y={H + 12} className="tw-axis">{slotLabel(rows[0].key)}</text>
        <text x={W} y={H + 12} textAnchor="end" className="tw-axis">{slotLabel(rows[rows.length - 1].key)}</text>
      </svg>
    </figure>
  );
}
