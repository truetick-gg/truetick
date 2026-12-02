// The change Terms §8 announces — on this page and by email at least 14 days
// before it takes effect: paid servers that haven't run for 60 days may be removed
// (internal/api/idlereaper.go: paidReapAfter, a warning email at least
// paidReapAfter - paidReapWarnAfter = 7 days before, the backup the reap takes
// kept, the wallet untouched). Decided by the founder on 2026-10-30. Shown on
// /terms and /privacy until that day, with the new wording itself (the email
// points here for it); the email (controlplane announce-terms) names the same
// day, and the reaper waits for it (paidReapFrom). On that day the sections
// take the new wording and this notice goes.
export const TERMS_CHANGE_EFFECTIVE = "December 1, 2026";

// The sentence added to Terms §5 and to Privacy §4, published ahead of the day.
export const NEW_TERMS_IDLE_REMOVAL =
  "A paid server that hasn't run for 60 days may be deleted. We email its owner at least 7 days before, and keep a final backup of its files, which we can restore on request. The account's wallet balance isn't affected.";
export const NEW_PRIVACY_IDLE_REMOVAL =
  "A paid server that hasn't run for 60 days may be deleted, after an email to its owner at least 7 days before; we keep a final backup of its files, which we can restore on request.";

export function TermsChangeNotice({ section, newText }: { section: string; newText: string }) {
  return (
    <div className="callout" role="note" style={{ margin: "0 0 28px" }}>
      <h3>Changes on {TERMS_CHANGE_EFFECTIVE}</h3>
      <p>From that day, {section} will also say:</p>
      <p>&ldquo;{newText}&rdquo;</p>
      <p>
        Until {TERMS_CHANGE_EFFECTIVE}, a stopped paid server is kept however long it stays stopped.
        The 60 days count from when the server last ran.
      </p>
    </div>
  );
}
