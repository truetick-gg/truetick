// Persistent, honest notice shown when the active account is frozen
// (admin-ops, slice 3, Task 6). Server component — no interactivity, no
// client JS: unlike VerifyBanner there is nothing to retry or resend, so the
// banner is a plain static block. Visual shell mirrors VerifyBanner's (mono
// full-width bar under the top nav) with the danger tone (--bad) instead of
// warn, since a suspended account is a harder stop than an unverified email.
//
// Copy is exact and deliberate: the internal freeze reason (visible to
// admins only) is never shown to the owner here.
export function SuspendedBanner() {
  return (
    <div className="mono fs-sm"
      style={{
        background: "color-mix(in srgb, var(--bad) 10%, transparent)",
        borderBottom: "2px solid var(--bad)",
        color: "var(--text)",
        padding: "10px 0",
      }}>
      <div className="wrap" style={{ display: "flex", alignItems: "center", gap: 12, flexWrap: "wrap" }}>
        <span>Account suspended: server starts are disabled. Contact support.</span>
      </div>
    </div>
  );
}
