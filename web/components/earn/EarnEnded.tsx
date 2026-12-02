// The Earn program has ended (lib/pricing UNPAID_CREDIT_ENDED, founder
// 2026-11-05): TrueTick runs on paid credit only, and unpaid credit —
// including Earn rewards — was removed from wallets. Shown on /earn and
// /dashboard/earn instead of the program.
export function EarnEnded() {
  return (
    <main className="wrap doc-wrap">
      <h1 className="section-title">The Earn program has ended</h1>
      <div className="blog-prose">
        <p>
          TrueTick now runs on paid credit only. Earn and referral rewards, signup bonuses, promo credit and
          grants have been removed from wallets; credit you paid for is untouched. Submissions are closed.
        </p>
        <p>
          Questions: <a href="mailto:support@truetick.gg">support@truetick.gg</a>.
        </p>
      </div>
    </main>
  );
}
