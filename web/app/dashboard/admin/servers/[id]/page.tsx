import Link from "next/link";
import { adminGetServer, adminServerTimeline, type AdminServer } from "@/lib/api";
import { callerOf } from "@/lib/caller";
import { requireStaff } from "@/lib/session";
import { hasTPSReading } from "@/lib/tps";
import { StatusChip } from "@/components/StatusChip";
import { SectionCard } from "@/components/ui";
import { Timeline } from "@/components/admin/Timeline";
import { AdminLogTail } from "@/components/admin/AdminLogTail";
import { AdminOps } from "@/components/admin/AdminOps";
import { AdminDiskQuotaForm } from "@/components/AdminDiskQuotaForm";

export const metadata = { title: "Admin · Server" };

const gb = (mb?: number) => (mb == null ? "—" : `${Math.round((mb / 1024) * 10) / 10}`);

// live=true means the tick stats are fresh — mspt and the player count are real
// measurements — but NOT that a TPS reading exists. The `tick` flavor sets live
// as soon as it parses mspt, while the world tick counter needs a SECOND poll
// to yield a rate, and a pause-when-empty world never yields one. `tps` is then
// 0 purely because 0 is the zero value, and tpsSource is the only field that
// separates that from a core reporting a genuine zero.
//
// Two ways to get this wrong, so both are named: printing "TPS 0.0" invents a
// broken server, and falling back to "not reporting" hides an mspt that IS
// being reported. Only the TPS number degrades. Same gate and same em dash as
// ServersTable's tpsCellText, so the fleet list and this drill-down can't tell
// an operator two different stories about one server.
function metricsLine(row: AdminServer): string {
  if (!row.live) return " not reporting";
  const tps = hasTPSReading(row.tpsSource) ? row.tps.toFixed(1) : "—";
  return ` TPS ${tps} · MSPT ${row.mspt.toFixed(0)}ms · ${row.players} online`;
}

export default async function AdminServerPage({ params }: { params: Promise<{ id: string }> }) {
  const s = await requireStaff();
  // Staff sees the numbers and changes nothing. The server actions behind
  // these controls carry their own admin check (app/actions.ts), so this is
  // presentation, not the gate.
  const canEdit = s.role === "admin";
  const { id } = await params;
  const [row, timeline] = await Promise.all([
    adminGetServer(id, callerOf(s)),
    adminServerTimeline(id, callerOf(s)),
  ]);
  const srv = row.server;
  return (
    <>
      <div style={{ display: "flex", gap: 12, alignItems: "baseline", flexWrap: "wrap", marginBottom: 4 }}>
        <h1 className="section-title">{srv.hostname}</h1>
        <StatusChip state={srv.state} baked={!!srv.bakedAt} startError={srv.startError} serverType={srv.type} />
      </div>
      <p className="mono fs-sm" style={{ color: "var(--text-mute)", marginBottom: 16 }}>
        owner {row.ownerEmail || "—"} · {srv.region || "—"} · {srv.ramMb ?? "?"} MB RAM ·
        disk {srv.diskUsageKnown ? `${gb(srv.diskUsageMb)} / ${gb(srv.diskQuotaEffectiveMb)} GB` : "—"} ·
        {metricsLine(row)}
      </p>
      <p className="mono fs-xs" style={{ marginBottom: 20 }}>
        <Link href="/dashboard/admin/servers">← all servers</Link>
      </p>
      {/* Operations, Timeline and Logs each on a .block card. The forms used to
          stand bare on the body grid while Timeline/Logs drew their own blocks
          beneath them — one surface for the whole page now. */}
      <div className="section-stack">
        {/* Operations is entirely mutating controls (power/resize/plan/version,
            disk-quota override). Hiding the whole card — rather than gating
            AdminOps and AdminDiskQuotaForm individually — avoids leaving an
            empty-shelled "Operations" card for staff (a bare heading with
            nothing under it). This IS a real read loss, not a no-op: the
            server's plan, core type and version exist today only as AdminOps'
            current form values (components/admin/AdminOps.tsx) — the header
            line above shows hostname/owner/region/RAM/disk/tick metrics, and
            StatusChip's `serverType` only picks proxy wording, it never
            displays the type — so none of the three are visible anywhere else
            on this page once Operations is hidden. That's accepted for this
            task: hiding AdminOps is the behavior the brief asked for; adding
            a read-only plan/type/version display would be a separate change. */}
        {canEdit && (
          <SectionCard title="Operations">
            <AdminOps server={row} />
            {/* Quota override moved out of the servers table (it didn't fit on screen);
                this page is its only home now. */}
            <div style={{ marginTop: 24 }}>
              <h3 className="mono fs-sm" style={{ color: "var(--text-mute)", margin: "0 0 8px" }}>
                Disk quota{srv.diskUsageKnown ? ` · ${gb(srv.diskUsageMb)} / ${gb(srv.diskQuotaEffectiveMb)} GB used` : ""}
              </h3>
              <AdminDiskQuotaForm serverId={srv.id} overrideMb={srv.diskQuotaOverrideMb} />
            </div>
          </SectionCard>
        )}
        <SectionCard title="Timeline">
          <Timeline entries={timeline} />
        </SectionCard>
        <SectionCard title="Logs">
          <AdminLogTail serverId={id} />
        </SectionCard>
      </div>
    </>
  );
}
