import { requireStaff } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { adminListNodes, adminFleetSpend } from "@/lib/api";
import { microsToUsd } from "@/lib/money";
import { SectionCard } from "@/components/ui";

export const metadata = { title: "Admin · Fleet" };

function formatTs(unixSec: number): string {
  // <= 0 catches both NULL (0) and a Go zero-time (negative unix) — a node that
  // is still provisioning has no provisioned_at yet, so show "—" not "0001-01-01".
  if (unixSec <= 0) return "—";
  return new Date(unixSec * 1000).toISOString().replace("T", " ").slice(0, 16) + " UTC";
}

const th = { padding: "6px 8px", fontWeight: 500 } as const;
const td = { padding: "10px 8px" } as const;

export default async function AdminFleet() {
  // Layout gates too, but pages render concurrently with layouts — keep auth next to the data.
  const s = await requireStaff();
  const [nodes, spend] = await Promise.all([adminListNodes(callerOf(s)), adminFleetSpend(callerOf(s))]);

  return (
    <>
      <h1 className="section-title" style={{ marginBottom: 20 }}>Admin · Fleet</h1>

      <div className="section-stack">
        {/* Spend summary */}
        {!spend.enabled ? (
          <div className="block" style={{ padding: 16, color: "var(--text-mute)" }}>
            <span className="mono">Fleet autoscaling disabled — no burst nodes will be provisioned.</span>
          </div>
        ) : (
          <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(200px, 1fr))", gap: 14 }}>
            <div className="block" style={{ padding: 16 }}>
              <div className="mono">Run rate / hr</div>
              <div className="h-display" style={{ fontSize: 28 }}>{microsToUsd(spend.runRateMicrosPerHour)}</div>
            </div>
            <div className="block" style={{ padding: 16 }}>
              <div className="mono">Projected / month</div>
              <div className="h-display" style={{ fontSize: 28 }}>{microsToUsd(spend.projectedMonthMicros)}</div>
            </div>
            <div className="block" style={{ padding: 16 }}>
              <div className="mono">Budget cap / month</div>
              <div className="h-display" style={{ fontSize: 28 }}>{spend.budgetCapMicrosMonth > 0 ? microsToUsd(spend.budgetCapMicrosMonth) : "—"}</div>
            </div>
            <div className="block" style={{ padding: 16 }}>
              <div className="mono">Active burst nodes</div>
              <div className="h-display" style={{ fontSize: 28 }}>{spend.activeBurstNodes}</div>
              <div className="mono" style={{ color: "var(--text-mute)" }}>of {spend.totalNodes} total</div>
            </div>
          </div>
        )}

        {/* Nodes table — on the same .block surface as the spend tiles above it. */}
        <SectionCard title={`Nodes (${nodes.length})`}>
          <div style={{ overflowX: "auto" }}>
            <table className="mono fs-md">
              <thead>
                <tr style={{ textAlign: "left", color: "var(--text-mute)" }}>
                  <th style={{ ...th, paddingLeft: 0 }}>ID</th>
                  <th style={th}>Region</th>
                  <th style={th}>Role</th>
                  <th style={th}>State</th>
                  <th style={th}>Provider</th>
                  <th style={th}>Cost / hr</th>
                  <th style={th}>Servers</th>
                  <th style={th}>Running</th>
                  <th style={th}>IP</th>
                  <th style={th}>Provisioned</th>
                </tr>
              </thead>
              <tbody>
                {nodes.length === 0 ? (
                  <tr>
                    <td colSpan={10} style={{ padding: "20px 8px", color: "var(--text-mute)", textAlign: "center" }}>
                      No nodes registered.
                    </td>
                  </tr>
                ) : (
                  nodes.map((n) => (
                    <tr key={n.id} style={{ borderTop: "2px solid var(--line)" }}>
                      <td style={{ ...td, paddingLeft: 0 }}>{n.id}</td>
                      <td style={td}>{n.region || "—"}</td>
                      <td style={td}>{n.role || "—"}</td>
                      <td style={td}>{n.state || "—"}</td>
                      <td style={td}>{n.provider || "—"}</td>
                      <td style={td}>{n.costPerHourMicros > 0 ? microsToUsd(n.costPerHourMicros) : "—"}</td>
                      <td style={td}>{n.serversTotal}</td>
                      <td style={td}>{n.runningServers}</td>
                      <td style={td}>{n.publicIp || "—"}</td>
                      <td style={td}>{formatTs(n.provisionedAtUnix)}</td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          </div>
        </SectionCard>
      </div>
    </>
  );
}
