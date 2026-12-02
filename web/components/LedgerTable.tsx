import type { LedgerEntry } from "@/lib/api";
import { microsToUsd } from "@/lib/money";
import { ledgerDescription } from "@/lib/ledger";
import { formatDate } from "@/lib/formatDate";
import { ScrollArea } from "@/components/ui";

export function LedgerTable({ entries }: { entries: LedgerEntry[] }) {
  if (entries.length === 0) return <p style={{ color: "var(--text-dim)" }}>No transactions yet.</p>;
  return (
    <div>
      <ScrollArea maxHeight={360} style={{ overflowX: "auto" }}>
        <table className="mono ledger-table fs-sm" style={{ width: "100%", borderCollapse: "collapse" }}>
          <thead>
            <tr style={{ textAlign: "left", color: "var(--text-mute)" }}>
              <th style={{ padding: "6px 8px", fontWeight: 500 }}>Date</th>
              <th style={{ padding: "6px 8px", fontWeight: 500 }}>Description</th>
              <th style={{ padding: "6px 8px", fontWeight: 500, textAlign: "right" }}>Amount</th>
            </tr>
          </thead>
          <tbody>
            {entries.map(e => (
              <tr key={e.id} style={{ borderTop: "2px solid var(--line)" }}>
                <td style={{ padding: "10px 8px", color: "var(--text-mute)", whiteSpace: "nowrap" }}>{formatDate(e.ts)}</td>
                <td style={{ padding: "10px 8px" }}>{ledgerDescription(e.kind, e.note)}</td>
                <td style={{ padding: "10px 8px", textAlign: "right", whiteSpace: "nowrap",
                  color: e.amountMicros >= 0 ? "var(--good)" : "var(--text)" }}>
                  {e.amountMicros > 0 ? "+" : ""}{microsToUsd(e.amountMicros)}
                  {e.listAmountMicros !== undefined && e.listAmountMicros !== e.amountMicros && (
                    <div className="fs-2xs" style={{ color: "var(--text-mute)" }}>list {microsToUsd(e.listAmountMicros)}</div>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </ScrollArea>
      {entries.length === 50 && (
        <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 8 }}>Showing the last 50 transactions.</p>
      )}
    </div>
  );
}
