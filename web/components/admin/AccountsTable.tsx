"use client";
import { useMemo, useState } from "react";
import Link from "next/link";
import type { AdminAccount } from "@/lib/api";
import { microsToUsd } from "@/lib/money";
import { formatDate } from "@/lib/formatDate";
import { sortRows } from "@/lib/adminTableSort";
import { useAdminTablePrefs } from "@/lib/useAdminTablePrefs";
import { SortableTh } from "@/components/admin/SortableTh";
import { FilterChips } from "@/components/admin/FilterChips";

function matchRow(a: AdminAccount, q: string) {
  return a.email.toLowerCase().includes(q) || a.accountId.toLowerCase().includes(q);
}

type AccountFilter = "all" | "unverified" | "frozen";

const SORT_ACCESSORS: Record<string, (a: AdminAccount) => number | string | null | undefined> = {
  email: (a) => a.email.toLowerCase(),
  verified: (a) => (a.emailVerified ? 1 : 0),
  balance: (a) => a.balanceMicros,
  servers: (a) => a.serversCount,
  // createdAt is proto3-JSON RFC3339 UTC ("2026-07-20T09:00:00Z"), so plain string
  // order == chronological order; rows the API sent without one sort last.
  registered: (a) => a.createdAt ?? null,
};

// Self-contained: accounts are plain (serializable) data fetched by the server-component
// page, so this can be a client component without ever taking a function prop across
// the RSC boundary (Next.js 15 throws at request time if it does).
export function AccountsTable({ accounts }: { accounts: AdminAccount[] }) {
  const [q, setQ] = useState("");
  // Default "Registered desc" = newest signup first — the order the API already
  // returns (AdminListAccounts is ORDER BY a.created_at DESC) and the order this
  // table had before sortable headers existed. Prefs saved before this column
  // existed carry sortKey "": those keep untouched API order and show no arrow,
  // so the header never claims a sort the rows aren't in.
  const { sortKey, sortDir, filter, setSort, setFilter } = useAdminTablePrefs<AccountFilter>("admin.accounts.tablePrefs", {
    sortKey: "registered", sortDir: "desc", filter: "all",
  });

  const counts = useMemo(() => {
    let unverified = 0, frozen = 0;
    for (const a of accounts) {
      if (!a.emailVerified) unverified++;
      if (a.frozen) frozen++;
    }
    return { all: accounts.length, unverified, frozen };
  }, [accounts]);

  const byFilter = filter === "all" ? accounts : accounts.filter((a) => (filter === "unverified" ? !a.emailVerified : a.frozen));
  const byQuery = q ? byFilter.filter((a) => matchRow(a, q.toLowerCase())) : byFilter;
  const accessor = SORT_ACCESSORS[sortKey];
  const sorted = accessor ? sortRows(byQuery, accessor, sortDir) : byQuery;

  return (
    <>
      <FilterChips
        active={filter}
        onChange={(k) => setFilter(k as AccountFilter)}
        options={[
          { key: "all", label: "All", count: counts.all },
          { key: "unverified", label: "Unverified", count: counts.unverified },
          { key: "frozen", label: "Frozen", count: counts.frozen },
        ]}
      />
      <input
        className="mono" placeholder="filter by email or account id" value={q} onChange={(e) => setQ(e.target.value)}
        style={{ width: "100%", maxWidth: 420, marginBottom: 14, padding: "8px 10px", background: "transparent", border: "1px solid var(--line)", color: "var(--text)" }}
      />
      {sorted.length === 0 ? (
        <p className="mono" style={{ color: "var(--text-mute)" }}>{q || filter !== "all" ? "No matches." : "No accounts."}</p>
      ) : (
        <div style={{ overflowX: "auto" }}>
          <table className="mono fs-md" style={{ width: "100%", borderCollapse: "collapse"}}>
            <thead><tr style={{ textAlign: "left", color: "var(--text-mute)" }}>
              <SortableTh label="Email" sortKey="email" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <SortableTh label="Verified" sortKey="verified" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <SortableTh label="Balance" sortKey="balance" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <SortableTh label="Servers" sortKey="servers" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <SortableTh label="Registered" sortKey="registered" activeKey={sortKey} dir={sortDir} onSort={setSort} />
              <th style={{ padding: "6px 8px", fontWeight: 500 }}>Status</th>
              <th style={{ padding: "6px 8px", fontWeight: 500 }}>Account</th>
            </tr></thead>
            <tbody>
              {sorted.map((a) => (
                <tr key={a.accountId} style={{ borderTop: "2px solid var(--line)" }}>
                  <td style={{ padding: "10px 8px 10px 0" }}>{a.email || <span style={{ color: "var(--text-mute)" }}>(no user)</span>}</td>
                  <td style={{ padding: "10px 8px" }} title={a.emailVerified ? "email verified" : "email not verified"}>{a.emailVerified ? "✓" : "—"}</td>
                  <td style={{ padding: "10px 8px" }}>{microsToUsd(a.balanceMicros)}</td>
                  <td style={{ padding: "10px 8px" }}>{a.serversCount}</td>
                  {/* No createdAt on the wire → dash, never a guessed date. */}
                  <td style={{ padding: "10px 8px", whiteSpace: "nowrap" }}>
                    {a.createdAt ? formatDate(a.createdAt) : <span title="registration date not reported by the API" style={{ color: "var(--text-mute)" }}>—</span>}
                  </td>
                  <td style={{ padding: "10px 8px" }}>
                    {a.frozen ? <span title={a.frozenReason || "frozen"} style={{ color: "var(--bad)" }}>❄ frozen</span> : <span style={{ color: "var(--text-mute)" }}>—</span>}
                  </td>
                  <td style={{ padding: "10px 8px" }}><Link href={`/dashboard/admin/accounts/${a.accountId}`}>{a.accountId.slice(0, 12)}…</Link></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
