// TrueTick is shutting down (founder, 2026-11-03). Shown on every marketing
// page, on /signup and in the panel until the end. Both days match the control
// plane's api.ServiceClosesOn / api.ServiceRequestsUntil and the shutdown email
// (announce-shutdown); every promise here exists or is one the operator keeps:
// the panel's Backups → Download until the day, the most recent backup of each
// server kept until SHUTDOWN_REQUESTS_UNTIL, refunds of unspent paid credit per
// /refunds. Static server component — no client JS.
export const SHUTDOWN_DAY = "November 7, 2026";
export const SHUTDOWN_REQUESTS_UNTIL = "December 7, 2026";

export function ShutdownBanner() {
  return (
    <div role="status" className="mono fs-sm"
      style={{
        background: "color-mix(in srgb, var(--bad) 10%, transparent)",
        borderBottom: "2px solid var(--bad)",
        color: "var(--text)",
        padding: "10px 0",
      }}>
      <div className="wrap" style={{ display: "flex", alignItems: "center", gap: 12, flexWrap: "wrap" }}>
        <span>
          <b>TrueTick is shutting down on {SHUTDOWN_DAY}.</b> New servers, sign-ups and top-ups are
          closed. Download your worlds from your server&apos;s Backups before then; after that, email{" "}
          <a href="mailto:support@truetick.gg">support@truetick.gg</a> by {SHUTDOWN_REQUESTS_UNTIL} for
          your server&apos;s most recent backup. Credit you paid for and didn&apos;t spend is refundable:
          email support@truetick.gg.
        </span>
      </div>
    </div>
  );
}
