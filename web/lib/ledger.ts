// Human descriptions for ledger rows. Internal kinds and dedup keys
// (flat-day:<id>:<date>, admin:<email>: <reason>, paddle:<evt>) must not leak
// to users; unknown kinds render raw — honesty over prettiness.
//
// NB: legacy crypto-rail top-ups (removed 2026-06) fall through to the generic
// "Top-up" label — honest, no stale rail name.
export function ledgerDescription(kind: string, note?: string): string {
  switch (kind) {
    case "topup":
      if (note?.startsWith("paddle:")) return "Paddle top-up";
      return "Top-up";
    case "accrual": {
      const m = note?.match(/^accrual-day:(.+):\d{4}-\d{2}-\d{2}$/);
      return m ? `Usage — ${m[1]} (metered)` : "Usage charge (metered)";
    }
    case "flat": {
      // A RAM upgrade's one-off proration is also kind "flat" (note
      // "flat-resize:<server>:<n>"), so it used to be captioned "Daily flat
      // charge" — a wrong label on a real charge, not just an ugly one.
      const resize = note?.match(/^flat-resize:([^:]+):/);
      if (resize) return `RAM upgrade — rest of today (${resize[1]})`;
      const m = note?.match(/^flat-day:(.+):\d{4}-\d{2}-\d{2}$/);
      return m ? `Daily flat charge — ${m[1]}` : "Daily flat charge";
    }
    // Money out after a card refund or chargeback. The note is the Paddle
    // dedup key ("paddle-adj:adj_…"), which meant an unexplained debit shown at
    // exactly the moment the customer is asking why their balance dropped.
    case "refund":
      return "Refund / chargeback";
    // Referral rows: the dedup key names the OTHER party
    // ("referral_reward:<referee account>") and used to be rendered raw, so a
    // referrer's statement displayed another customer's account id. The note is
    // deliberately ignored here — rows written before the backend stopped
    // storing it are still in the ledger.
    case "referral_reward":
      return "Referral reward";
    case "referral_bonus":
      return "Referral bonus";
    // An approved Earn-program contribution. Its note is the row's own dedup
    // material — kind + " " + url_norm, written by ApproveContributionAndCredit
    // (internal/store/contributions.go) — so falling through to default printed
    // the internal kind AND that dedup key on the customer's statement
    // ("contribution_reward · video youtube.com/watch?v=abc"). Same treatment as
    // referral_reward above: the note is deliberately ignored.
    case "contribution_reward":
      return "Contribution reward";
    case "admin_adjust": {
      const m = note?.match(/^admin:[^:]+:\s*(.*)$/);
      return m?.[1] ? `Admin adjustment — ${m[1]}` : "Admin adjustment";
    }
    case "signup_credit":
      return "Welcome credit";
    default:
      return note ? `${kind} · ${note}` : kind;
  }
}
