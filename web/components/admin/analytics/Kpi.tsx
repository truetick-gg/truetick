import type { ReactNode } from "react";

// Period-over-period change as text. Both real numbers from the control
// plane; no % is invented when the previous period was zero.
export function deltaText(cur: number, prev: number): { text: string; dir: "up" | "down" | "flat" } {
  if (cur === prev) return { text: "no change", dir: "flat" };
  const dir = cur > prev ? "up" : "down";
  const arrow = dir === "up" ? "▲" : "▼";
  if (prev === 0) return { text: `${arrow} from 0`, dir };
  const pct = ((cur - prev) / Math.abs(prev)) * 100;
  const shown = Math.abs(pct) >= 10 ? Math.round(Math.abs(pct)).toString() : Math.abs(pct).toFixed(1);
  return { text: `${arrow} ${shown}%`, dir };
}

// One KPI: the range value, the previous-range value and the change. `good`
// says which direction is good news (colors the change with a status color;
// the arrow + text carry the meaning, so it is never color-alone). Omit it for
// numbers where neither direction is good or bad on its own.
// noPrev: the previous period reaches back before this number's source has
// data (never recorded, or pruned) — a comparison would be against a fake
// zero, so the delta is replaced by the reason. partial: the same for the
// current range — the value itself is an undercount.
export function Kpi({
  label, cur, prev, format, good, hint, noPrev, partial,
}: {
  label: string;
  cur: number;
  prev: number;
  format: (v: number) => string;
  good?: "up" | "down";
  hint?: ReactNode;
  noPrev?: string;
  partial?: string;
}) {
  const d = deltaText(cur, prev);
  const color = !good || d.dir === "flat" ? "var(--text-mute)" : d.dir === good ? "var(--good)" : "var(--bad)";
  return (
    <div className="kpi">
      <div className="k">{label}</div>
      <div className="v">{format(cur)}</div>
      <div className="d">
        {noPrev ? (
          <span style={{ color: "var(--text-mute)" }}>prev: {noPrev}</span>
        ) : (
          <>
            <span style={{ color }}>{d.text}</span>
            <span style={{ color: "var(--text-mute)" }}>prev {format(prev)}</span>
          </>
        )}
      </div>
      {partial && <div className="h" style={{ color: "var(--warn)" }}>partial: {partial}</div>}
      {hint && <div className="h">{hint}</div>}
    </div>
  );
}

export function KpiGroup({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section style={{ marginBottom: 18 }}>
      <h2 className="h-sub" style={{ margin: "0 0 8px" }}>{title}</h2>
      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(170px, 1fr))", gap: 8 }}>{children}</div>
    </section>
  );
}
