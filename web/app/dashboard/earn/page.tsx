import { EarnEnded } from "@/components/earn/EarnEnded";
import { UNPAID_CREDIT_ENDED } from "@/lib/pricing";
import { notFound } from "next/navigation";
import { requireSession, forceLogout } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { getEarnStatus, listContributions, ApiError, type EarnStatus, type Contribution } from "@/lib/api";
import { microsToUsd } from "@/lib/money";
import { formatDate } from "@/lib/formatDate";
import { enabledKinds, capRemainingLine, monthlyLeftLine, submissionClosedReason } from "@/lib/earnUtils";
import { Chip, RunBanner, SectionCard } from "@/components/ui";
import { SubmitForm } from "@/components/earn/SubmitForm";
import { ResendVerifyControl } from "@/components/ResendVerifyControl";

export const metadata = { title: "Earn credits" };

function fmtUnix(ts: number): string {
  if (!ts) return "—";
  return formatDate(new Date(ts * 1000).toISOString());
}

const STATUS_CHIP: Record<string, { text: string; dot: "good" | "warn" | "bad" | "mute" }> = {
  pending: { text: "Pending review", dot: "warn" },
  approved: { text: "Approved", dot: "good" },
  rejected: { text: "Rejected", dot: "bad" },
};

export default async function EarnPage() {
  // { revalidate: true }: this page has no LivePoller (single load, refreshed
  // via revalidatePath on submit), same convention as api-keys/members —
  // see wallet/page.tsx's comment for why polled pages must NOT do this.
  const s = await requireSession({ revalidate: true });
  if (UNPAID_CREDIT_ENDED) return <EarnEnded />;

  let status: EarnStatus;
  let contributions: Contribution[];
  try {
    [status, contributions] = await Promise.all([
      getEarnStatus(callerOf(s)),
      listContributions(callerOf(s)),
    ]);
  } catch (e) {
    // GetEarnStatus/ListContributions both gate at requireMemberOf(..., "member"):
    // a caller with no membership row at all (removed from the account) gets
    // NotFound — same "no longer belongs here" signal the wallet page treats
    // as a stale session.
    if (e instanceof ApiError && e.status === 404) return forceLogout();
    // A "limited" member (ADR-0077) IS a member of the account, so the gate
    // answers PermissionDenied / 403 rather than 404. The menu no longer
    // offers them this link, but a typed URL or an old bookmark still lands
    // here; 404 is the right answer — the same one every other page this role
    // may not use gives — rather than an error boundary that reads as a bug on
    // our side. Anything else (timeout, 500) rethrows unchanged.
    if (e instanceof ApiError && e.status === 403) notFound();
    throw e;
  }

  const kinds = enabledKinds(status);
  const closedReason = submissionClosedReason(status);
  const capLine = capRemainingLine(status);

  return (
    <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60, maxWidth: 720 }}>
      <h1 className="section-title" style={{ marginBottom: 8 }}>Earn credits</h1>
      <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginBottom: 24 }}>
        {/* "up to", not "for the amount shown below". The rate is the ceiling a
            submission reserves, and a reviewer may deliberately approve LESS —
            which is why each pending row below says "Quoted at $X" rather than
            promising the figure. Two lines on one page cannot describe the same
            payout differently. */}
        Submit a post, video, or modpack about running a server here. A person reviews each
        submission by hand. We don&rsquo;t promise a turnaround time. An approved submission
        credits your wallet with up to the amount shown below; a reviewer can approve less,
        never more.
      </p>

      {/* One stack for banners and cards; "Your submissions" used to be a bare
          heading on the body grid under two cards. */}
      <div className="section-stack">
        {/* SubmitContribution gates on a verified email UNCONDITIONALLY
            (internal/api/contribution_rpc.go) — not under the
            NEXT_PUBLIC_EMAIL_VERIFY flag that gates the dashboard-wide
            VerifyBanner, so an unverified visitor on a deployment with that
            flag off would otherwise fill out the form below and get refused
            with no warning at all. A warning, not a lock: the form still
            renders and works the moment the account verifies. */}
        {!s.emailVerified && (
          <RunBanner tone="warn" action={<ResendVerifyControl />}>
            Submitting requires a verified email, and yours isn&rsquo;t verified yet. We sent a link to{" "}
            <strong>{s.email}</strong>.
          </RunBanner>
        )}

        {closedReason && (
          <RunBanner tone="warn">{closedReason}</RunBanner>
        )}

        <SectionCard title="What each kind pays">
          {kinds.length === 0 ? (
            <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
              No submission types are open right now.
            </p>
          ) : (
            <ul className="mono fs-sm" style={{ color: "var(--text)", paddingLeft: 18 }}>
              {kinds.map((k) => <li key={k.kind}>{k.label}</li>)}
            </ul>
          )}
          <p className="mono" style={{ fontSize: 12.5, color: "var(--text-mute)", marginTop: 14 }}>
            {/* capLine is "" when accountCapMicros < 0 — that sentinel means
                submissions are CLOSED (see the banner above), not "no cap set".
                Printing a placeholder here would contradict the banner, so we
                print nothing rather than invent a second, wrong meaning for -1
                (fix round 1/5, Task 8 review). */}
            {capLine && <>{capLine} · </>}
            {monthlyLeftLine(status.monthlySubmissionsLeft)}
          </p>
        </SectionCard>

        <SectionCard title="Submit for review">
          <SubmitForm kinds={kinds} closedReason={closedReason} />
        </SectionCard>

        <SectionCard title="Your submissions">
          {contributions.length === 0 ? (
            <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
              No submissions yet. Submitted links show up here with their review status.
            </p>
          ) : (
            <div>
              {contributions.map((c, i) => {
                const chip = STATUS_CHIP[c.status] ?? { text: c.status, dot: "mute" as const };
                return (
                  // Rows with dividers, not cards inside a card.
                  <div key={c.id} style={{ padding: i === 0 ? "0 0 14px" : "14px 0", borderTop: i === 0 ? "none" : "1px solid var(--line-soft)" }}>
                    <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                      <Chip dot={chip.dot}>{chip.text}</Chip>
                      <span className="mono fs-xs" style={{ color: "var(--text-mute)", textTransform: "capitalize" }}>{c.kind}</span>
                      <span className="mono fs-xs" style={{ color: "var(--text-mute)", marginLeft: "auto" }}>{fmtUnix(c.createdAtUnix)}</span>
                    </div>
                    <div className="mono fs-sm" style={{ marginTop: 8, wordBreak: "break-all" }}>
                      <a href={c.url} target="_blank" rel="noopener noreferrer" style={{ color: "var(--text)" }}>{c.url}</a>
                    </div>
                    {c.note && (
                      <p className="mono" style={{ fontSize: 12.5, color: "var(--text-mute)", marginTop: 6 }}>{c.note}</p>
                    )}
                    {c.status === "approved" && (
                      <p className="mono fs-sm" style={{ color: "var(--good)", marginTop: 8 }}>
                        +{microsToUsd(c.rewardMicros)} credited
                      </p>
                    )}
                    {c.status === "pending" && (
                      <p className="mono" style={{ fontSize: 12.5, color: "var(--text-mute)", marginTop: 8 }}>
                        {/* "Quoted at", not "$X if approved": the stored reward is the
                            amount this row reserved at submission time, and a reviewer
                            may approve for less (reward_micros <= the row's reserved
                            amount in the proto, AdminReviewContributionRequest) —
                            "if approved" reads as a promise of this exact amount,
                            which the review process does not guarantee (fix round
                            1/5, Task 8 review). */}
                        Quoted at {microsToUsd(c.rewardMicros)}
                      </p>
                    )}
                    {c.status === "rejected" && (
                      <p className="mono" style={{ fontSize: 12.5, color: "var(--bad)", marginTop: 8 }}>
                        {c.rejectReason || "Not approved."}
                      </p>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </SectionCard>
      </div>
    </main>
  );
}
