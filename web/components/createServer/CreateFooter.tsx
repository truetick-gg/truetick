"use client";
import type { WaitlistStatus } from "@/lib/api";
import { Button, RunBanner } from "@/components/ui";
import { IconAlert } from "@/components/icons";
import { PAY_METHODS_SHORT } from "@/lib/payment-methods";

export type CreateFooterProps = {
  err: string;
  poolFull: boolean;
  waitlist: WaitlistStatus | null;
  waitlistErr: string;
  waitlistRegionLabel: string;
  joining: boolean;
  onJoinWaitlist: () => void;
  gateNotice: boolean; // show the at-capacity banner (Classic); Guided shows it in the result card
  regionLabel: string;
  accountCap: number;
  count: number;
  atAccountCap: boolean;
  canCreate: boolean;
  pending: boolean;
  submitLabel: string;
  busyLabel: string;
  /** Why the submit button is disabled (derive().blockReason). Classic passes
   *  it; Guided prints it in its result card instead. Omit when the reason is
   *  already on screen (the capacity banner, the server-limit line). */
  blockReason?: string;
};

// Everything under the create summary that both views share: account-cap
// line, waitlist banner, capacity gate notice, create error / free-pool-full
// waitlist CTA, and the submit button. Moved unchanged from CreateServerForm.
export function CreateFooter(p: CreateFooterProps) {
  return (
    <>
      {p.accountCap > 0 ? (
        <p className="mono" style={{ fontSize: 12, color: p.atAccountCap ? "var(--bad)" : "var(--text-mute)" }}>
          {p.count} / {p.accountCap} servers{p.atAccountCap ? ". Server limit reached: delete one to add another." : ""}
        </p>
      ) : null}

      {/* Shown as soon as we know the account is on the free waitlist (FIX 1.3,
          free-funnel review); the poolFull block below skips re-rendering it. */}
      {p.waitlist?.onList ? (
        <p className="field-hint ok" style={{ margin: 0 }}>
          You&apos;re on the waitlist for {p.waitlistRegionLabel} · position {p.waitlist.position}. We&apos;ll email you when a free server opens up.
        </p>
      ) : null}

      {!p.err && p.gateNotice ? (
        <RunBanner tone="warn">
          <IconAlert size={15} style={{ color: "var(--warn)", verticalAlign: "-2px" }} /> {p.regionLabel} is at capacity, and we don&apos;t oversell. Pick another region.
        </RunBanner>
      ) : null}

      {/* errFreePoolFull is the one free-create rejection that gets an action
          instead of a dead error; every other rejection is a plain paragraph. */}
      {p.err ? (
        p.poolFull ? (
          <div className="field-hint" style={{ display: "grid", gap: 8 }}>
            {p.waitlist?.onList ? null : (
              <>
                <p style={{ margin: 0 }}>
                  The free pool is full right now. Join the waitlist and we&apos;ll email you when a free server opens up.
                </p>
                <Button type="button" busy={p.joining} busyLabel="Joining…" onClick={p.onJoinWaitlist} style={{ justifySelf: "start" }}>
                  Join the waitlist
                </Button>
              </>
            )}
            {p.waitlistErr ? <p className="field-hint bad" style={{ margin: 0 }}>{p.waitlistErr}</p> : null}
          </div>
        ) : (
          <p className="mono fs-sm" style={{ color: "var(--bad)"}}>{p.err}</p>
        )
      ) : null}

      {/* The disabled button used to be the only signal in Classic (UI/UX
          audit 2026-09-23). role=status so the reason is announced as it
          changes, like Guided's live region. */}
      {/* Classic always renders the line (min-height one row): it used to
          disappear the moment a name was typed and the Create button jumped
          up under the cursor (live QA 2026-09-24). */}
      {p.blockReason !== undefined ? (
        <p className="field-hint" role="status" style={{ margin: 0, minHeight: "1.5em" }}>{p.pending ? "" : p.blockReason}</p>
      ) : null}
      <Button variant="primary" size="lg" type="submit" disabled={!p.canCreate} busy={p.pending} busyLabel={p.busyLabel} style={{ width: "100%" }}>
        {p.submitLabel}
      </Button>
      {/* No boot time: develop has no first-boot measurement, and the
          "~a minute" this caption used to promise had no source (see
          HibernatedHero.tsx for the three numbers that disagreed). */}
      <p className="mono create-footer-caption fs-2xs" style={{ color: "var(--text-mute)", margin: 0, textAlign: "center" }}>
        Top up by {PAY_METHODS_SHORT}.
      </p>
    </>
  );
}
