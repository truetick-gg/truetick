import type { Region } from "@/lib/api";

const DANGER = "var(--bad)";

export function HealthStrip({ regions }: { regions: Region[] }) {
  return (
    <div style={{ display: "flex", gap: 12, flexWrap: "wrap", marginBottom: 20 }}>
      {regions.map((r) => {
        const c = r.capacity;
        const corePct = c.coresUsable > 0 ? Math.round((c.coresUsed / c.coresUsable) * 100) : null;
        const ramPct = c.ramUsableMb > 0 ? Math.round((c.ramUsedMb / c.ramUsableMb) * 100) : null;
        const diskPct = c.diskTotalMb > 0 ? Math.round(((c.diskTotalMb - c.diskFreeMb) / c.diskTotalMb) * 100) : null;
        const critical = !r.available || (diskPct != null && diskPct > 90);
        const parts: string[] = [];
        if (corePct != null) parts.push(`cores ${corePct}%`);
        if (ramPct != null) parts.push(`RAM ${ramPct}%`);
        if (diskPct != null) parts.push(`disk ${diskPct}%`);
        return (
          <div key={r.region} className="block mono" style={{ padding: "8px 12px", fontSize: 13, borderColor: critical ? DANGER : undefined }}>
            <span style={{ color: critical ? DANGER : "var(--text-mute)" }}>● </span>
            {r.label}
            {r.available
              ? (parts.length ? ` · ${parts.join(" · ")}` : "")
              : " · down"}
          </div>
        );
      })}
    </div>
  );
}
