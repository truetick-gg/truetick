import { type Derived, fmtPct } from "@/lib/tickwait";

// Where the main thread's waiting came from, as one stacked bar plus a legend.
// Server-rendered, no client JS. Shares are 0–1 of the waiting; a NaN share
// (not measured on that host) is left out of the bar and marked "—" in the
// legend, never drawn as an empty-but-real 0%.
export const WAIT_CAUSES = [
  { key: "capShare", label: "At the plan's CPU limit", hint: "the server's cgroup was throttled: it had used its CPU allowance for the period", color: "var(--warn)" },
  { key: "selfShare", label: "Behind the server's other threads", hint: "garbage collection, chunk workers and plugin threads held the cores", color: "var(--text-dim)" },
  { key: "outsideShare", label: "Other work on the same cores", hint: "the cores were busy with work that isn't this server's: other servers, the host", color: "var(--bad)" },
  { key: "unattrShare", label: "Not attributable here", hint: "this host doesn't expose enough to tell", color: "var(--text-mute)" },
] as const;

export function WaitSplit({ d }: { d: Derived }) {
  const parts = WAIT_CAUSES.map(c => ({ ...c, share: d[c.key] }));
  const drawn = parts.filter(p => !Number.isNaN(p.share) && p.share > 0);
  return (
    <div className="tw-split">
      <div className="tw-split-bar" role="img" aria-label={parts.map(p => `${p.label}: ${fmtPct(p.share)}`).join(", ")}>
        {drawn.length === 0 ? (
          <span className="tw-split-empty mono fs-xs">no waiting to split</span>
        ) : (
          drawn.map(p => (
            <span key={p.key} style={{ width: `${(p.share * 100).toFixed(2)}%`, background: p.color }} title={`${p.label}: ${fmtPct(p.share)}`} />
          ))
        )}
      </div>
      <ul className="tw-legend">
        {parts.map(p => (
          <li key={p.key}>
            <i style={{ background: p.color }} />
            <b className="mono">{fmtPct(p.share)}</b> {p.label}
            <span className="tw-legend-hint">{p.hint}</span>
          </li>
        ))}
      </ul>
    </div>
  );
}
