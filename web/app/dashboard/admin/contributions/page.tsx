import { requireAdminShell } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { adminListContributions, type Contribution } from "@/lib/api";
import { microsToUsd } from "@/lib/money";
import { formatDate } from "@/lib/formatDate";
import { Card, Chip, Empty } from "@/components/ui";
import { ContributionReviewRow } from "@/components/admin/ContributionReviewRow";

export const metadata = { title: "Admin · Contributions" };

function fmtUnix(ts: number): string {
  if (!ts) return "—";
  return formatDate(new Date(ts * 1000).toISOString());
}

const HISTORY_CHIP: Record<string, "good" | "warn" | "bad" | "mute"> = {
  approved: "good",
  pending: "warn",
  rejected: "bad",
};

// The account's earlier submissions, rendered under the row being reviewed.
//
// This is not decoration. The duplicate index keys on url_norm, and url_norm
// keeps query parameters it does not recognize — ?v=abc&foo=1 is a different
// key for the same video — so the reviewer is the compensating control for a
// resubmitted link. A reviewer shown a bare account id cannot compensate for
// anything. AdminListContributions fetches this for every account in the queue
// and hard-fails rather than returning a partial list, so an empty list here
// really does mean "nothing else from this account", not "we didn't look".
function AccountHistory({ rows }: { rows: (Contribution & { accountId: string })[] }) {
  return (
    <div style={{ marginTop: 10, borderTop: "1px solid var(--line)", paddingTop: 8 }}>
      <div className="mono fs-2xs" style={{ color: "var(--text-mute)", letterSpacing: ".06em", textTransform: "uppercase" }}>
        {/* "most recent 25", not just "other submissions": the server caps
            this list at contribHistoryPerAccount (internal/api/contribution_admin.go),
            and that cap is NOT bounded by the account's monthly cap — a
            rejected row costs nothing against it, and the history spans
            every month the account has existed (the monthly submission
            limit is config and -1 lifts it). Saying "other submissions" with no caveat would claim
            completeness the API doesn't guarantee for exactly the account a
            reviewer most needs full history on. */}
        This account&rsquo;s other submissions (most recent 25)
      </div>
      {rows.length === 0 ? (
        <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 6 }}>None — this is their first.</p>
      ) : (
        <ul style={{ listStyle: "none", padding: 0, margin: "6px 0 0", display: "grid", gap: 4 }}>
          {rows.map((h) => (
            <li key={h.id} style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
              <Chip dot={HISTORY_CHIP[h.status] ?? "mute"}>{h.status}</Chip>
              <span className="mono fs-xs" style={{ color: "var(--text-mute)", textTransform: "capitalize" }}>{h.kind}</span>
              {/* An approved row's reward_micros is what was actually credited;
                  a rejected row's is zeroed by the API, and a pending row's is
                  what it reserved. Only the paid case is stated as money. */}
              <span className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
                {h.status === "approved" ? `paid ${microsToUsd(h.rewardMicros)}` : h.status === "pending" ? `reserved ${microsToUsd(h.rewardMicros)}` : "—"}
              </span>
              <span className="mono fs-xs" style={{ color: "var(--text-mute)", marginLeft: "auto" }}>{fmtUnix(h.createdAtUnix)}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export default async function AdminContributionsPage() {
  const s = await requireAdminShell();
  // Staff sees the numbers and changes nothing; a reviewer (ADR-0082) is here
  // precisely to decide. The server action behind the review row carries its
  // own role check (app/actions.ts), so this is presentation, not the gate.
  const canEdit = s.role === "admin" || s.role === "reviewer";
  const { contributions, programCapMicros, programUsedMicros, accountHistory } = await adminListContributions(callerOf(s));
  // Group the flat history list by account once, instead of filtering it inside
  // every row's render.
  const historyByAccount = new Map<string, (Contribution & { accountId: string })[]>();
  for (const h of accountHistory) {
    const list = historyByAccount.get(h.accountId);
    if (list) list.push(h);
    else historyByAccount.set(h.accountId, [h]);
  }
  // The row under review is in its own account's history (the API sends the
  // whole account, pending rows included) — drop it so "other submissions"
  // means what it says.
  const historyFor = (accountId: string, selfId: string) =>
    (historyByAccount.get(accountId) ?? []).filter((h) => h.id !== selfId);
  // Defensive, not a workaround: AdminListContributions already returns only
  // pending rows (ListPendingContributions, internal/api/contribution_admin.go)
  // — this filter keeps the queue correct if that ever changes, without
  // claiming the endpoint sends anything else today.
  const pending = contributions.filter((c) => c.status === "pending");

  return (
    <>
      <h1 className="section-title" style={{ marginBottom: 8 }}>Admin · Contributions</h1>
      <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginBottom: 20 }}>
        {/* programCapMicros < 0 is a config sentinel ("program switched off"),
            never a dollar figure — arithmetic on it would print a fabricated
            negative number. Shown in words instead, and shown HERE (above the
            queue, before any decision) so a reviewer sees remaining headroom
            before clicking Approve, not after it fails.

            The cap gates SUBMISSION, not payout: AdminReviewContribution
            (internal/api/contribution_admin.go) never reads programCapMicros
            at all, so an already-queued row stays fully approvable/payable
            while the program is switched off — the copy below must say both
            true things (new submissions closed, existing queue still live),
            never "no approval can be credited" (fix-round-1/5, Important 1:
            that claim was false, and stood right next to a live Approve
            button that disproved it). */}
        {programCapMicros < 0
          ? "The contribution program is switched off in config — new submissions are refused, but anything already in this queue can still be reviewed and paid."
          : `${microsToUsd(Math.max(0, programCapMicros - programUsedMicros))} left of this month's ${microsToUsd(programCapMicros)} program cap`}
      </p>

      {pending.length === 0 ? (
        <Empty title="No pending submissions" body="Everything in the queue has already been reviewed." cube={false} />
      ) : (
        <div style={{ display: "grid", gap: 12 }}>
          {pending.map((c) => (
            <Card key={c.id} style={{ padding: 16 }}>
              <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                <span className="mono fs-xs" style={{ color: "var(--text-mute)", textTransform: "capitalize" }}>{c.kind}</span>
                <span className="mono fs-xs" style={{ color: "var(--text-mute)" }}>account {c.accountId}</span>
                <span className="mono fs-xs" style={{ color: "var(--text-mute)", marginLeft: "auto" }}>{fmtUnix(c.createdAtUnix)}</span>
              </div>
              <div className="mono fs-sm" style={{ marginTop: 8, wordBreak: "break-all" }}>
                <a href={c.url} target="_blank" rel="noopener noreferrer" style={{ color: "var(--text)" }}>{c.url}</a>
              </div>
              {c.note && (
                <p className="mono" style={{ fontSize: 12.5, color: "var(--text-mute)", marginTop: 6 }}>{c.note}</p>
              )}
              <p className="mono" style={{ fontSize: 12.5, color: "var(--text-mute)", marginTop: 6 }}>
                {/* What the account's own cap admitted at submission time, and the
                    ONLY bound AdminReviewContribution enforces — the live tariff
                    is no longer consulted in either direction, so this figure is
                    payable in full however the config has drifted since. Earlier
                    copy here warned that a tariff cut could shrink it; that clamp
                    is gone and the warning would now be false. */}
                Reserved: {microsToUsd(c.rewardMicros)} — payable in full, or less if you approve for less
              </p>
              <AccountHistory rows={historyFor(c.accountId, c.id)} />
              {canEdit && (
                <div style={{ marginTop: 12 }}>
                  <ContributionReviewRow id={c.id} reservedMicros={c.rewardMicros} />
                </div>
              )}
            </Card>
          ))}
        </div>
      )}
    </>
  );
}
