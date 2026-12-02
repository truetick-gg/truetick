import type { TimelineEntry } from "@/lib/api";
import { formatDate } from "@/lib/formatDate";

const KIND_COLOR: Record<string, string> = {
  "wake.timeout": "var(--bad)", "error.start": "var(--bad)", "error.install": "var(--bad)", "quota.stop": "var(--bad)",
};

export function Timeline({ entries }: { entries: TimelineEntry[] }) {
  if (entries.length === 0) {
    return (
      <div className="mono" style={{ color: "var(--text-mute)" }}>
        No events yet — events recorded since this feature was deployed; older history was not captured.
      </div>
    );
  }
  return (
    <div>
      {entries.map((e, i) => (
        <div key={i} className="mono" style={{ display: "flex", gap: 10, alignItems: "baseline", padding: "6px 0", fontSize: 13, borderTop: i ? "1px solid var(--line)" : undefined }}>
          <span style={{ color: "var(--text-mute)", minWidth: 150 }}>{formatDate(e.ts)}</span>
          <span style={{ color: KIND_COLOR[e.kind] ?? "var(--text)", minWidth: 130 }}>{e.kind}</span>
          <span style={{ color: "var(--text-mute)" }}>{e.source === "user" ? `by ${e.actor || "user"}` : "system"}</span>
          <span style={{ color: "var(--text-mute)" }}>{e.detail}</span>
        </div>
      ))}
    </div>
  );
}
