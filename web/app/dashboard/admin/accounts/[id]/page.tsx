import Link from "next/link";
import { getWallet, listLedger, adminListAccounts, adminListServers, getAccountLimits } from "@/lib/api";
import { callerOf } from "@/lib/caller";
import { requireStaff } from "@/lib/session";
import { microsToUsd } from "@/lib/money";
import { formatDate } from "@/lib/formatDate";
import { discountPercentLabel } from "@/lib/pricing";
import { SectionCard } from "@/components/ui";
import { LedgerTable } from "@/components/LedgerTable";
import { AdminAdjustForm } from "@/components/AdminAdjustForm";
import { AdminMaxRamForm } from "@/components/AdminMaxRamForm";
import { AdminMaxServersForm } from "@/components/AdminMaxServersForm";
import { AdminDiscountForm } from "@/components/AdminDiscountForm";
import { FreezeForm } from "@/components/admin/FreezeForm";

export default async function AdminAccountDetail({ params }: { params: Promise<{ id: string }> }) {
  // Layout gates too, but pages render concurrently with layouts — keep auth next to the data.
  const s = await requireStaff();
  // Staff sees the numbers and changes nothing. The server actions behind these
  // forms carry their own admin check (app/actions.ts), so this is presentation,
  // not the gate.
  const canEdit = s.role === "admin";
  const { id } = await params;
  // getWallet/listLedger/getAccountLimits are account-scoped (API checks
  // x-account-id == the target account). Trusted-gateway: the panel has
  // already gated with requireStaff, so it legitimately asserts the target
  // (customer's) account `id` — NOT callerOf(s), which would assert the
  // ADMIN's own account instead. The acting user is still the admin (s.userId).
  // The admin listing below IS scoped to the admin's own account (callerOf(s)).
  const [wallet, ledger, accounts, servers, limits] = await Promise.all([
    getWallet({ account: id, userId: s.userId }), listLedger({ account: id, userId: s.userId }),
    adminListAccounts(callerOf(s)), adminListServers(callerOf(s)),
    // Catch to null, never to defaults: 16384 is the PUBLIC default, and
    // rendering it after a failed read states a fact about this account that
    // nobody measured (hard rule 5). No number is honest; a wrong one is not.
    getAccountLimits({ account: id, userId: s.userId }).catch(() => null),
  ]);
  const account = accounts.find(a => a.accountId === id);
  const email = account?.email;
  const accountServers = servers.filter(r => r.server.accountId === id);
  return (
    <>
      <h1 className="section-title" style={{ marginBottom: 4 }}>{email || `Account ${id.slice(0, 12)}…`}</h1>
      <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginBottom: 8 }}>{id}</p>
      <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginBottom: 8 }}>
        {account?.createdAt ? `joined ${formatDate(account.createdAt)} · ` : ""}
        {account?.emailVerified ? "email verified ✓" : "email not verified"}
      </p>
      {account?.frozen && (
        <p className="mono fs-xs" style={{ color: "var(--bad)", marginBottom: 8 }}>
          FROZEN — {account.frozenReason}
        </p>
      )}

      {/* Forms, servers and ledger each on a .block card — they used to stand
          bare on the body grid under the header. */}
      <div className="section-stack" style={{ marginTop: 20 }}>
        <SectionCard title="Wallet & limits">
          <p className="mono" style={{ marginBottom: 16 }}>Balance: {microsToUsd(wallet.balanceMicros)}</p>
          {canEdit && <AdminAdjustForm accountId={id} />}
          {limits === null
            ? <p className="mono" style={{ color: "var(--text-mute)" }}>Limits unavailable — the API did not answer.</p>
            : (
                <>
                  {/* Read-only for everyone (staff included) — the numbers, not
                      the ability to change them, are what "staff sees the
                      numbers" requires. maxServers 0 is a real value meaning
                      "no per-account override, config default applies"
                      (accountMaxServers query comment, internal/store/sqlc/
                      query.sql.go) — never "zero servers allowed" — so it is
                      spelled out in words, not printed as the digit 0.
                      discountBps is only ever nonzero when GetAccountLimits
                      considers the discount currently effective (billing.go
                      EffectiveDiscountBps), so omitting the line entirely at 0
                      states a real fact ("no discount right now"), not an
                      absence of data. */}
                  <p className="mono" style={{ color: "var(--text-mute)", fontSize: 13, marginBottom: canEdit ? 12 : 0 }}>
                    Max RAM {Math.round(limits.maxRamMb / 1024)} GB · Max servers {limits.maxServers === 0 ? "default" : limits.maxServers}
                    {limits.discountBps > 0 && ` · discount ${discountPercentLabel(limits.discountBps)}%${limits.discountUntil ? ` until ${formatDate(limits.discountUntil)}` : ""}`}
                  </p>
                  {canEdit && (
                    <>
                      <AdminMaxRamForm accountId={id} currentMb={limits.maxRamMb} />
                      <AdminMaxServersForm accountId={id} current={limits.maxServers} />
                      <AdminDiscountForm accountId={id} current={limits} />
                    </>
                  )}
                </>
              )}
          {canEdit && (
            <FreezeForm accountId={id} frozen={!!account?.frozen} frozenReason={account?.frozenReason ?? ""} />
          )}
        </SectionCard>

        <SectionCard title={`Servers (${accountServers.length})`}>
          {accountServers.length === 0 ? (
            <p className="mono" style={{ color: "var(--text-mute)" }}>No servers.</p>
          ) : (
            <ul className="mono" style={{ listStyle: "none", padding: 0, margin: 0 }}>
              {accountServers.map((r) => (
                <li key={r.server.id} style={{ padding: "6px 0" }}>
                  {/* Owner view first (works for admins on any server); 🔍 = forensics. */}
                  <Link href={`/dashboard/servers/${r.server.id}`}>{r.server.hostname}</Link> · {r.server.state}
                  {" "}<Link href={`/dashboard/admin/servers/${r.server.id}`} title="Forensics: timeline, logs, operations" style={{ fontSize: 12, color: "var(--text-mute)" }}>🔍</Link>
                </li>
              ))}
            </ul>
          )}
        </SectionCard>

        <SectionCard title="Ledger">
          <LedgerTable entries={ledger} />
        </SectionCard>
      </div>
    </>
  );
}
