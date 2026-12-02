// Halloween strip above the marketing nav. Always in the HTML, hidden by CSS
// unless SEASON_SCRIPT stamped data-season="halloween" on <html> (lib/season.ts),
// so it disappears by itself when the window closes — which is the moment the
// HALLOWEEN26 code expires. Every fact here is enforced by the promo row and
// RedeemPromo: $2, one per account, 100 redemptions, expires_at 2026-11-03 00:00 UTC
// (redeemable through Nov 2 23:59:59 UTC).
export function SeasonStrip() {
  return (
    <div className="season-strip" data-season-only="halloween">
      <div className="wrap season-strip-in">
        <span className="season-strip-tag">Halloween</span>
        <span>
          Redeem <code>HALLOWEEN26</code> in Wallet for $2 of credit. One per account, first 100
          redemptions, until Nov 2, 23:59 UTC.
        </span>
        <a href="/blog/bedrock-crossplay-works-again-on-26-60">Also new: Bedrock crossplay on 26.60 →</a>
      </div>
    </div>
  );
}
