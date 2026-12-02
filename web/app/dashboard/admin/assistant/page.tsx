import Link from "next/link";
import { notFound } from "next/navigation";
import { requireStaff } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { adminListAssistantThreads } from "@/lib/api";
import { microsToUsd } from "@/lib/money";
import { SectionCard } from "@/components/ui";

export const metadata = { title: "Admin · Assistant" };

// The control plane returns only the latest 200 threads
// (internal/assistant/handler.go adminThreads, AdminList limit) — the count
// here is of that window, not an all-time total (final review M2).
const ADMIN_THREADS_LIMIT = 200;

const th = { padding: "6px 8px", fontWeight: 500 } as const;
const td = { padding: "8px" } as const;

export default async function AdminAssistantPage() {
  const s = await requireStaff();
  // The control plane serves this list to platform admins only; staff gets
  // the same 404 the API would give.
  if (s.role !== "admin") notFound();
  const rows = await adminListAssistantThreads(callerOf(s));
  const escalated = rows.filter((r) => r.escalated).length;
  const solved = rows.filter((r) => r.solved === true).length;
  return (
    <>
      <h1 className="section-title" style={{ marginBottom: 20 }}>Admin · Assistant</h1>
      <div className="section-stack">
        {/* Counts only. A "support deflected" share needs the pre-launch
            baseline (spec, goal and metric) — without it, it would be invented. */}
        <SectionCard title={`Latest ${rows.length} threads (up to ${ADMIN_THREADS_LIMIT}) · ${escalated} escalated · ${solved} marked solved`}>
          {rows.length === 0 ? (
            <p className="mono fs-sm" style={{ color: "var(--text-mute)"}}>No conversations yet.</p>
          ) : (
            <div style={{ overflowX: "auto" }}>
              <table className="mono fs-sm">
                <thead>
                  <tr style={{ textAlign: "left", color: "var(--text-mute)" }}>
                    <th style={{ ...th, paddingLeft: 0 }}>Last activity</th>
                    <th style={th}>Server</th>
                    <th style={th}>Model</th>
                    <th style={th}>Messages</th>
                    <th style={th}>Cost</th>
                    <th style={th}>Escalated</th>
                    <th style={th}>Solved</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((r) => (
                    <tr key={r.id} style={{ borderTop: "1px solid var(--line)" }}>
                      <td style={{ ...td, paddingLeft: 0 }}>{r.lastAt.slice(0, 16).replace("T", " ")}</td>
                      <td style={td}>{r.serverId}</td>
                      <td style={td}>{r.model}</td>
                      <td style={td}>{r.messages}</td>
                      <td style={td}>{microsToUsd(r.costMicros)}</td>
                      {/* Only escalated threads open: the drawer promises support
                          reads a conversation once it is sent to a human. */}
                      <td style={td}>{r.escalated ? <Link href={`/dashboard/admin/assistant/${r.id}`}>yes · open</Link> : "no"}</td>
                      <td style={td}>{r.solved === null ? "—" : r.solved ? "yes" : "no"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </SectionCard>
      </div>
    </>
  );
}
