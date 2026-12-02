// Date-gated seasonal skin for the marketing pages. Marketing routes are
// statically rendered, so a server-side date check would freeze into the build
// and outlive the season until the next deploy. Instead an inline <head> script
// (SEASON_SCRIPT, root layout) stamps data-season on <html> from the viewer's
// clock before first paint, and every seasonal rule in CSS hangs off that
// attribute — when the window closes the skin and the strip vanish on their
// own, no second deploy needed.
//
// The Halloween window ends exactly when the HALLOWEEN26 promo code expires
// (admin form date 2026-11-03 → expires_at 2026-11-03 00:00 UTC; RedeemPromo
// accepts it while expires_at > now(), i.e. through Nov 2 23:59:59 UTC), so
// the strip that advertises the code can never outlive it.
export const HALLOWEEN_START_MS = Date.UTC(2026, 9, 31); // 2026-10-31 00:00 UTC
export const HALLOWEEN_END_MS = Date.UTC(2026, 10, 3); // 2026-11-03 00:00 UTC, exclusive

export function seasonAt(nowMs: number): "halloween" | null {
  return nowMs >= HALLOWEEN_START_MS && nowMs < HALLOWEEN_END_MS ? "halloween" : null;
}

export const SEASON_SCRIPT =
  `(function(){var n=Date.now();if(n>=${HALLOWEEN_START_MS}&&n<${HALLOWEEN_END_MS})` +
  `document.documentElement.setAttribute("data-season","halloween")})();`;
