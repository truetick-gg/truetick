// Wallet display logic — pure functions, no imports from server-only modules.

import { microsToUsd } from "./money";

/** Balance threshold (in USD) below which a low-balance warning is shown. */
export const LOW_BALANCE_USD = 5;

/** Balance threshold in micros (derived from LOW_BALANCE_USD). */
export const LOW_BALANCE_MICROS = LOW_BALANCE_USD * 1_000_000;

/**
 * Returns true when the wallet should show an empty state instead of the
 * normal balance + ledger view.
 *
 * Rules (honest):
 *  - Balance is exactly $0 AND there are no ledger entries → true (brand-new user, never topped up)
 *  - Balance is $0 but there IS ledger history → false (spent it down; show normal view + low-balance banner)
 *  - Any positive balance → false (normal view)
 */
export function shouldShowEmpty(balanceMicros: number, ledgerCount: number): boolean {
  return balanceMicros === 0 && ledgerCount === 0;
}

/**
 * Returns true when the low-balance warning banner should be displayed.
 * Shown whenever the balance is below the threshold (including $0 with history).
 * Not shown in the empty state (the empty state has its own CTA).
 */
export function isLowBalance(balanceMicros: number): boolean {
  return balanceMicros < LOW_BALANCE_MICROS;
}

/**
 * Honest spend forecast: how many days the current balance lasts at the
 * account's real last-7-days burn rate.
 *
 * Only from >=3 days of real metering, never extrapolated from thin data
 * (rule #5 — no invented numbers). Returns null (honest empty-state) when
 * there isn't enough history, there's no measurable burn, or the balance
 * is already zero.
 */
export function forecastDaysLeft(
  balanceMicros: number,
  weeklyBurnMicros: number,
  activeDays: number,
): number | null {
  if (activeDays < 3 || weeklyBurnMicros <= 0 || balanceMicros <= 0) return null;
  return balanceMicros / (weeklyBurnMicros / 7);
}

/**
 * Display text for the wallet's forecast line. Picks the honest cause when
 * there is no computable forecast, instead of a single catch-all string
 * (rule #5 — never assert a wrong reason):
 *
 *  - A real forecast exists → the day-count line (correctly pluralized).
 *  - No forecast AND balance is already $0 → say so (the real cause is
 *    zero balance, not thin data — a spent-down account can have weeks of
 *    metering history).
 *  - No forecast for any other reason (thin data, no measurable burn, or
 *    the forecast fetch failed) → the thin-data empty-state.
 */
export function forecastLine(
  balanceMicros: number,
  forecast: { weeklyBurnMicros: number; activeDays: number } | null,
): string {
  const days = forecast
    ? forecastDaysLeft(balanceMicros, forecast.weeklyBurnMicros, forecast.activeDays)
    : null;

  if (days != null) {
    const n = Math.floor(days);
    if (n <= 0) return "Less than a day left at your last-7-days usage.";
    if (n === 1) return "At your last-7-days usage this lasts ~1 day.";
    return `At your last-7-days usage this lasts ~${n} days.`;
  }

  if (balanceMicros <= 0) return "Balance is $0. Top up to see a usage forecast.";

  return "Usage forecast appears after 3+ days of metering.";
}

/**
 * Display text for the wallet's free-tier hours tile (getFreeUsage's
 * grantSeconds/usedSeconds — real operator-configured grant + real metered
 * awake-seconds this UTC calendar month, never invented — rule #6).
 *
 *  - Used up (usedSeconds >= grantSeconds) → say so plainly; the grant always
 *    resets on the 1st (internal/billing/meter.go month-key rollover) — the
 *    same fact already surfaced by the in-game wake-denial message
 *    (internal/proxy/proxy.go) and the grant-exhausted email.
 *  - Otherwise → floor hours remaining "of" the floor total grant hours
 *    (honest floor, never a fabricated fraction). When under a full hour
 *    remains, say so instead of showing "0 of N" — that would read as
 *    already-exhausted, which would be false (mirrors forecastLine's
 *    "Less than a day left" sub-unit handling).
 */
export function freeHoursLine(usedSeconds: number, grantSeconds: number): string {
  if (usedSeconds >= grantSeconds) return "Free hours used up. They reset on the 1st.";
  const grantHours = Math.floor(grantSeconds / 3600);
  const remainingHours = Math.floor((grantSeconds - usedSeconds) / 3600);
  if (remainingHours <= 0) return "Less than an hour of free hours left this month";
  return `${remainingHours} of ${grantHours} free hours left this month`;
}

/**
 * Display text for the wallet's monthly spend-cap card: live month-to-date
 * metered spend against the configured ceiling (spend-cap spec, Task 6).
 * Both figures come straight from GetSpendCap — never invented (rule #6).
 * Caller is responsible for only rendering this when a cap is actually set
 * (capMicros > 0); with no cap there is nothing to show progress against.
 */
export function spendCapLine(monthSpendMicros: number, capMicros: number): string {
  return `${microsToUsd(monthSpendMicros)} of ${microsToUsd(capMicros)} spent this month`;
}
