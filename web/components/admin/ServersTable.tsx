"use client";
import { useMemo, useState } from "react";
import Link from "next/link";
import type { AdminServer } from "@/lib/api";
import { StatusChip } from "@/components/StatusChip";
import { formatDate } from "@/lib/formatDate";
import { serverBucket, type ServerBucket } from "@/lib/adminServerStatus";
import { sortRows } from "@/lib/adminTableSort";
import { useAdminTablePrefs } from "@/lib/useAdminTablePrefs";
import { SortableTh } from "@/components/admin/SortableTh";
import { FilterChips } from "@/components/admin/FilterChips";
import { hasTPSReading } from "@/lib/tps";

const gb = (mb?: number) => (mb == null ? "—" : `${Math.round((mb / 1024) * 10) / 10}`);

function matchRow(r: AdminServer, q: string) {
  return r.server.hostname.toLowerCase().includes(q) || r.server.id.toLowerCase().includes(q) || r.ownerEmail.toLowerCase().includes(q);
}

// live=true means tick data is real (mspt below), but NOT necessarily that a
// TPS reading exists yet — the `tick` flavor can set it before the
// tick-counter rate tracker ever produces a rate (first poll after start/
// wake, or a pause-when-empty world). Without gating on hasTPSReading, that
// state rendered "0.0 / Xms" with no marker — indistinguishable from a core
// that actually reported a measured zero (exactly the mislabel the "~"
// marker exists to prevent).
function tpsCellText(r: AdminServer): string {
  if (!r.live) return "—";
  if (!hasTPSReading(r.tpsSource)) return `— / ${r.mspt.toFixed(0)}ms`;
  const marker = r.tpsSource === "TPS_SOURCE_MEASURED" ? "~" : "";
  return `${marker}${r.tps.toFixed(1)} / ${r.mspt.toFixed(0)}ms`;
}
function tpsCellTitle(r: AdminServer): string | undefined {
  if (!r.live) return undefined;
  if (!hasTPSReading(r.tpsSource)) return "TPS not measured yet";
  // Deliberately says what WE did, not what the core lacks. Since Task 3 the
  // MEASURED set is every core answering `tick query` — Paper and Purpur from
  // 1.20.3 included — and those cores DO have a /tps of their own; we prefer
  // our own count off the world tick counter so one number means one thing
  // fleet-wide (ADR-0060 §1). The old "(core reports no TPS)" was true only
  // while MEASURED meant Vanilla/Fabric.
  return r.tpsSource === "TPS_SOURCE_MEASURED" ? "TPS counted off the world tick counter, not taken from the core" : undefined;
}

type ServerFilter = "all" | ServerBucket;

const SORT_ACCESSORS: Record<string, (r: AdminServer) => number | string | null | undefined> = {
  hostname: (r) => r.server.hostname.toLowerCase(),
  mspt: (r) => (r.live ? r.mspt : null),
  players: (r) => (r.live ? r.players : null),
  owner: (r) => r.ownerEmail.toLowerCase(),
  ram: (r) => r.server.ramMb,
  disk: (r) => (r.server.diskUsageKnown ? r.server.diskUsageMb : null),
  lastActive: (r) => r.server.lastActiveAt,
};

// Self-contained: rows are plain (serializable) data fetched by the server-component
// page, so this can be a client component without ever taking a function prop across
// the RSC boundary (Next.js 15 throws at request time if it does).
export function ServersTable({ rows }: { rows: AdminServer[] }) {
  const [q, setQ] = useState("");
  const { sortKey, sortDir, filter, setSort, setFilter } = useAdminTablePrefs<ServerFilter>("admin.servers.tablePrefs", {
    sortKey: "lastActive", sortDir: "desc", filter: "all",
  });

  const counts = useMemo(() => {
    const c: Record<ServerFilter, number> = { all: rows.length, running: 0, sleeping: 0, transitional: 0, problem: 0 };
    for (const r of rows) c[serverBucket(r.server.state, r.server.startError)]++;
    return c;
  }, [rows]);

  const byFilter = filter === "all" ? rows : rows.filter((r) => serverBucket(r.server.state, r.server.startError) === filter);
  const byQuery = q ? byFilter.filter((r) => matchRow(r, q.toLowerCase())) : byFilter;
  const sorted = sortRows(byQuery, SORT_ACCESSORS[sortKey] ?? SORT_ACCESSORS.lastActive, sortDir);

  return (
    <>
      <FilterChips
        active={filter}
        onChange={(k) => setFilter(k as ServerFilter)}
        options={[
          { key: "all", label: "All", count: counts.all },
          { key: "running", label: "Running", count: counts.running },
          { key: "sleeping", label: "Sleeping", count: counts.sleeping },
          { key: "problem", label: "Problem", count: counts.problem },
        ]}
      />
      <input
        className="mono" placeholder="filter by hostname, owner, or id" value={q} onChange={(e) => setQ(e.target.value)}
        style={{ width: "100%", maxWidth: 420, marginBottom: 14, padding: "8px 10px", background: "transparent", border: "1px solid var(--line)", color: "var(--text)" }}
      />
      {sorted.length === 0 ? (
        <p className="mono" style={{ color: "var(--text-mute)" }}>{q || filter !== "all" ? "No matches." : "No servers."}</p>
      ) : (
        <div style={{ overflowX: "auto" }}>
          <table className="mono fs-md" style={{ width: "100%", borderCollapse: "collapse"}}>
            <thead><tr style={{ textAlign: "left", color: "var(--text-mute)" }}>
              <SortableTh label="Hostname" sortKey="hostname" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <th style={{ padding: "6px 8px", fontWeight: 500 }}></th>
              <th style={{ padding: "6px 8px", fontWeight: 500 }}>State</th>
              <SortableTh label="TPS/MSPT" sortKey="mspt" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <SortableTh label="Players" sortKey="players" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <SortableTh label="Owner" sortKey="owner" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <SortableTh label="RAM" sortKey="ram" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <SortableTh label="Disk" sortKey="disk" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <SortableTh label="Last active" sortKey="lastActive" activeKey={sortKey} dir={sortDir} onSort={setSort} />
            </tr></thead>
            <tbody>
              {sorted.map((r) => { const s = r.server; return (
                <tr key={s.id} style={{ borderTop: "2px solid var(--line)" }}>
                  {/* Hostname opens the full owner view (works for admins on any
                      server — the panel resolves the owner account, actions gate
                      via ownsOrAdmin). The forensics view is the secondary link. */}
                  <td style={{ padding: "10px 8px 10px 0" }}><Link href={`/dashboard/servers/${s.id}`}>{s.hostname}</Link></td>
                  <td style={{ padding: "10px 8px" }}><Link className="mono" title="Forensics: timeline, logs, operations" href={`/dashboard/admin/servers/${s.id}`} style={{ fontSize: 12, color: "var(--text-mute)" }}>forensics</Link></td>
                  <td style={{ padding: "10px 8px" }}><StatusChip state={s.state} baked={!!s.bakedAt} startError={s.startError} serverType={s.type} /></td>
                  {/* The "~" marks a MEASURED tps (ADR-0060): the rate was counted off the
                      world tick counter rather than read from the core. That is every core on
                      the `tick` flavor — Paper, Purpur, Vanilla and Fabric from 1.20.3 — not
                      just the ones with no counter of their own. Without the marker the fleet
                      column silently mixes our count with Forge/NeoForge/Pumpkin's self-reported
                      rate. mspt carries no marker: wherever it appears at all it is a direct
                      measurement, one meaning, nothing to disambiguate. (Not "on every core" —
                      a Velocity proxy and pre-1.20.3 Vanilla/Fabric report no tick stats at all,
                      and claims-sentinel is right to reject that phrasing.) A live row with no
                      TPS reading yet shows "— / Xms" — see tpsCellText. */}
                  <td style={{ padding: "10px 8px" }} title={tpsCellTitle(r)}>
                    {tpsCellText(r)}
                  </td>
                  {/* live == false → players is "no data" (backend sends 0), not an actual zero. */}
                  <td style={{ padding: "10px 8px" }}>{r.live ? r.players : "—"}</td>
                  <td style={{ padding: "10px 8px" }}>{r.ownerEmail || "—"}</td>
                  <td style={{ padding: "10px 8px" }}>{s.ramMb ?? "?"} MB</td>
                  {/* Compact usage/quota readout only — the quota-override form
                      lives on the forensics page (the table didn't fit on screen). */}
                  <td style={{ padding: "10px 8px", whiteSpace: "nowrap" }}>{s.diskUsageKnown ? `${gb(s.diskUsageMb)}/${gb(s.diskQuotaEffectiveMb)} GB` : `—/${gb(s.diskQuotaEffectiveMb)} GB`}</td>
                  <td style={{ padding: "10px 8px" }}>{s.lastActiveAt ? formatDate(s.lastActiveAt) : "—"}</td>
                </tr>
              ); })}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
