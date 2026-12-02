import { requireStaff } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { adminListPromos } from "@/lib/api";
import { microsToUsd } from "@/lib/money";
import { SectionCard } from "@/components/ui";
import { AdminPromoForm } from "@/components/AdminPromoForm";
import { PromoRowActions } from "@/components/PromoRowActions";

export const metadata = { title: "Admin · Promos" };

function formatExpiry(unix: number): string {
  if (!unix) return "—";
  return new Date(unix * 1000).toISOString().slice(0, 10);
}

const th = { padding: "6px 8px", fontWeight: 500 } as const;
const td = { padding: "8px" } as const;

export default async function AdminPromosPage() {
  const s = await requireStaff();
  // Staff sees the numbers and changes nothing. The server actions behind
  // these controls carry their own admin check (app/actions.ts), so this is
  // presentation, not the gate.
  const canEdit = s.role === "admin";
  const promos = await adminListPromos(callerOf(s));
  return (
    <>
      {/* "Admin · Promos", like every other admin tab — this one said "Promo Codes". */}
      <h1 className="section-title" style={{ marginBottom: 20 }}>Admin · Promos</h1>
      <div className="section-stack">
        {/* The Create card has no content for staff besides the form — hide the
            whole card rather than leave an empty shell. */}
        {canEdit && (
          <SectionCard title="Create">
            <AdminPromoForm />
          </SectionCard>
        )}
        <SectionCard title={`All codes (${promos.length})`}>
          {promos.length === 0 ? (
            <p className="mono fs-sm" style={{ color: "var(--text-mute)"}}>No promo codes yet.</p>
          ) : (
            <div style={{ overflowX: "auto" }}>
              <table className="mono fs-sm">
                <thead>
                  <tr style={{ textAlign: "left", color: "var(--text-mute)" }}>
                    <th style={{ ...th, paddingLeft: 0 }}>Code</th>
                    <th style={th}>Used / Max</th>
                    <th style={th}>Source</th>
                    <th style={th}>Amount</th>
                    <th style={th}>Expiry</th>
                    <th style={th}>Status</th>
                    {canEdit && <th style={th}></th>}
                  </tr>
                </thead>
                <tbody>
                  {promos.map((p) => (
                    <tr key={p.code} style={{ borderTop: "1px solid var(--line)", opacity: p.disabled ? 0.55 : 1 }}>
                      <td style={{ ...td, paddingLeft: 0 }}>{p.code}</td>
                      <td style={td}>{p.used} / {p.maxUses}</td>
                      <td style={td}>{p.source}</td>
                      <td style={td}>{microsToUsd(p.amountMicros)}</td>
                      <td style={td}>{formatExpiry(p.expiresAtUnix)}</td>
                      <td style={{ ...td, color: p.disabled ? "var(--text-mute)" : "inherit" }}>
                        {p.disabled ? "disabled" : "active"}
                      </td>
                      {canEdit && (
                        <td style={td}>
                          <PromoRowActions code={p.code} used={p.used} disabled={p.disabled} />
                        </td>
                      )}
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
