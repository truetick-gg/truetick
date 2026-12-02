import Link from "next/link";
import type { AttentionItem } from "@/lib/adminHealth";

const CRIT = "var(--bad)";
const WARN = "var(--warn)";

export function AttentionPanel({ items }: { items: AttentionItem[] }) {
  if (items.length === 0) {
    return (
      <div className="block mono" style={{ padding: 16, marginBottom: 20, color: "var(--text-mute)" }}>
        All clear — no servers need attention.
      </div>
    );
  }
  return (
    <div className="block" style={{ padding: 8, marginBottom: 20 }}>
      {items.map((it, i) => (
        <div key={i} className="mono"
          style={{ display: "flex", gap: 10, alignItems: "baseline", padding: "8px 10px", borderTop: i ? "1px solid var(--line)" : undefined }}>
          {/* Main link = owner view; the trailing 🔍 opens the forensics view. */}
          <Link href={it.href} style={{ display: "flex", gap: 10, alignItems: "baseline", flex: 1, textDecoration: "none" }}>
            <span style={{ color: it.severity === "crit" ? CRIT : WARN, minWidth: 96, fontSize: 12 }}>{it.kind}</span>
            <span style={{ fontWeight: 600 }}>{it.label}</span>
            <span style={{ color: "var(--text-mute)" }}>{it.detail}</span>
          </Link>
          {it.forensicsHref && (
            <Link className="fs-xs" href={it.forensicsHref} title="Forensics: timeline, logs, operations"
              style={{ color: "var(--text-mute)" }}>🔍</Link>
          )}
        </div>
      ))}
    </div>
  );
}
