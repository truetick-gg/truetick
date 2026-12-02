import type { CSSProperties } from "react";
import { adminGetStats, getRegions, getFleetStats, adminListServers, type Region, type AdminServer } from "@/lib/api";
import { callerOf } from "@/lib/caller";
import { requireStaff } from "@/lib/session";
import { microsToUsd } from "@/lib/money";
import { computeAttention, playersOnline } from "@/lib/adminHealth";
import { HealthStrip } from "@/components/admin/HealthStrip";
import { AttentionPanel } from "@/components/admin/AttentionPanel";
import { AutoRefresh } from "@/components/admin/AutoRefresh";

export const metadata = { title: "Admin" };

const gb = (mb: number) => (mb / 1024).toFixed(0);

const FAIL_BLOCK: CSSProperties = { padding: 16, marginBottom: 20, color: "var(--bad)" };

export default async function AdminOverview() {
  const s = await requireStaff();
  // Degrade gracefully: a single dead node/region must not 500 the whole board.
  // Catch to `null` (not `[]`) — an empty array is indistinguishable from "no
  // problems found" and would make computeAttention lie with a fabricated
  // "All clear" during an actual RPC outage (honesty invariant).
  const [stats, regions, fleet, servers] = await Promise.all([
    adminGetStats(callerOf(s)),
    getRegions().catch(() => null as Region[] | null),
    getFleetStats().catch(() => null),
    adminListServers(callerOf(s)).catch(() => null as AdminServer[] | null),
  ]);
  const states = Object.entries(stats.serversByState).map(([k, v]) => `${k}: ${v}`).join(" · ") || "—";
  return (
    <>
      <div style={{ display: "flex", justifyContent: "space-between", alignItems: "baseline", marginBottom: 20 }}>
        <h1 className="section-title">Admin · Overview</h1>
        <AutoRefresh />
      </div>

      {regions === null
        ? <div className="block mono" style={FAIL_BLOCK}>Region list unavailable — regions fetch failed.</div>
        : <HealthStrip regions={regions} />}
      {servers === null
        ? (
          <div className="block mono" style={FAIL_BLOCK}>
            Attention data unavailable — server list fetch failed. Not fabricating a healthy status without data.
          </div>
        )
        : <AttentionPanel items={computeAttention(servers, Date.now())} />}

      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(220px, 1fr))", gap: 14 }}>
        {(regions ?? []).map((r) => {
          const c = r.capacity;
          const diskLine = c.diskTotalMb > 0
            ? `disk ${gb(c.diskTotalMb - c.diskFreeMb)}/${gb(c.diskTotalMb)} GB`
            : "disk —";
          return (
            <div key={r.region} className="block" style={{ padding: 16 }}>
              <div className="mono">Capacity · {r.label}{r.available ? "" : " (down)"}</div>
              <div className="h-display" style={{ fontSize: 36 }}>{c.activeServers} active</div>
              <div className="mono" style={{ color: "var(--text-mute)" }}>cores {c.coresUsed}/{c.coresUsable} · RAM {c.ramUsedMb}/{c.ramUsableMb} MB · {diskLine}</div>
            </div>
          );
        })}
        <div className="block" style={{ padding: 16 }}><div className="mono">Fleet TPS</div><div className="h-display" style={{ fontSize: 36 }}>{fleet && fleet.liveSamples > 0 ? fleet.avgTps.toFixed(1) : "—"}</div><div className="mono" style={{ color: "var(--text-mute)" }}>{fleet && fleet.liveSamples > 0 ? `min ${fleet.minTps.toFixed(1)}` : "no live samples"}</div></div>
        {/* Snapshot of live RCON samples only. A failed server-list fetch shows "—",
            never a fabricated 0; running servers without live stats are called out
            so the total doesn't silently undercount. */}
        {(() => {
          const online = servers === null ? null : playersOnline(servers);
          return (
            <div className="block" style={{ padding: 16 }}>
              <div className="mono">Players online</div>
              <div className="h-display" style={{ fontSize: 36 }}>{online === null ? "—" : online.players}</div>
              <div className="mono" style={{ color: "var(--text-mute)" }}>
                {online === null
                  ? "server list unavailable"
                  : `on ${online.liveServers} live server${online.liveServers === 1 ? "" : "s"}${online.notReporting > 0 ? ` · ${online.notReporting} not reporting` : ""}`}
              </div>
            </div>
          );
        })()}

        <div className="block" style={{ padding: 16 }}><div className="mono">Users</div><div className="h-display" style={{ fontSize: 36 }}>{stats.usersTotal}</div><div className="mono" style={{ color: "var(--text-mute)" }}>+{stats.usersNew} in {stats.days}d</div></div>
        <div className="block" style={{ padding: 16 }}><div className="mono">Servers</div><div className="h-display" style={{ fontSize: 36 }}>{stats.serversTotal}</div><div className="mono" style={{ color: "var(--text-mute)" }}>{states}</div></div>
        <div className="block" style={{ padding: 16 }}><div className="mono">Paddle top-ups (net) {stats.days}d</div><div className="h-display" style={{ fontSize: 36 }}>{microsToUsd(stats.topupMicros)}</div></div>
        <div className="block" style={{ padding: 16 }}><div className="mono">Usage charged {stats.days}d</div><div className="h-display" style={{ fontSize: 36 }}>{microsToUsd(stats.chargeMicros)}</div></div>
      </div>
    </>
  );
}
