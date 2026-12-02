import Link from "next/link";
import type { Server } from "@/lib/api";
import { GrassCube, StatusChip, CopyChip } from "@/components/ui";

export function ServerCard({ s }: { s: Server }) {
  const plan = s.plan ?? "metered";
  const core = s.type ?? "Paper";
  const ver = s.version ?? "";
  const ram = s.ramMb != null ? `${s.ramMb} MB` : "?";

  return (
    <Link
      href={`/dashboard/servers/${s.id}`}
      className="block"
      style={{ display: "block", padding: 20, textDecoration: "none" }}
    >
      <div style={{ display: "flex", alignItems: "center", gap: 12 }}>
        <GrassCube size={26} />
        <strong style={{ fontFamily: "var(--f-mono)" }}>{s.hostname}</strong>
        <span style={{ marginLeft: "auto" }}>
          <StatusChip state={s.state} baked={!!s.bakedAt} startError={s.startError} serverType={s.type} />
        </span>
      </div>
      <div className="mono fs-sm"
        style={{
          display: "flex",
          alignItems: "center",
          gap: 10,
          color: "var(--text-mute)",
          marginTop: 12,
          flexWrap: "wrap",
        }}>
        <CopyChip text={s.hostname} />
        <span>
          {core} {ver} · {ram} · {plan}
          {s.nodeLabel ? ` · ${s.nodeLabel}` : s.region ? ` · ${s.region}` : ""}
        </span>
      </div>
    </Link>
  );
}
