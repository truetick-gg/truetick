// Pure display/eligibility logic for the /dashboard/earn page. No server-only
// imports here — this module is used from both the server page and the
// client SubmitForm, so it must not pull in lib/api.ts (which starts with
// `import "server-only"`).
//
// Honesty invariant for this feature: -1 is a config SENTINEL, never a real
// number. It means:
//  - a rate (postMicros/videoMicros/modpackMicros) of -1 or 0 -> that kind is
//    switched off, not "free" or "unpriced" — never offer it as an option.
//  - accountCapMicros of -1 -> submissions are CLOSED for this account, not
//    "no cap" / unlimited. Doing arithmetic on it (cap - used) would print a
//    fabricated negative dollar amount next to a still-enabled button.
//  - monthlySubmissionsLeft of -1 -> no monthly limit is configured. It must read
//    as "no limit", never as "-1 left" or as a reason to close the form.
import { microsToUsd } from "./money";

export type EarnRates = { postMicros: number; videoMicros: number; modpackMicros: number };
export type EarnCaps = { accountCapMicros: number; accountUsedMicros: number };
export type EarnStatusLike = EarnRates & EarnCaps & { programPaused: boolean; monthlySubmissionsLeft: number };

export type EarnKind = "post" | "video" | "modpack";

// The exact sentence a submitter needs to have already put in their post/video
// (FTC: hosting credit is "anything of value" — internal/api/contribution_rpc.go).
// Lives here (not in the client-only SubmitForm) so the public, pre-signup
// /earn rules page can quote the identical string instead of a hand-copied
// duplicate that could drift from what SubmitContribution actually requires.
export const DISCLOSURE_TEXT = "This was made in exchange for hosting credit from TrueTick.";

// "Modpack or plugin" (not just "Modpack") so a plugin author coming from the
// public /earn page — which uses that exact phrase — recognizes this kind as
// theirs (fix round 1, Task 10 review: the two pages disagreed on the word).
const KIND_LABEL: Record<EarnKind, string> = {
  post: "Written post (blog / forum / Reddit)",
  video: "Video (YouTube / TikTok / etc.)",
  modpack: "Modpack or plugin (Modrinth / CurseForge)",
};

/**
 * Kinds actually open for submission, each labeled with its real payout.
 * A non-positive rate means the kind is switched off in config — it must
 * not appear as a choosable option at all (rule: negative/zero = off, never
 * a price of $0.00 or a promise the API will refuse).
 */
export function enabledKinds(status: EarnRates): { kind: EarnKind; micros: number; label: string }[] {
  const all: { kind: EarnKind; micros: number }[] = [
    { kind: "post", micros: status.postMicros },
    { kind: "video", micros: status.videoMicros },
    { kind: "modpack", micros: status.modpackMicros },
  ];
  return all
    .filter((k) => k.micros > 0)
    .map((k) => ({ ...k, label: `${KIND_LABEL[k.kind]} — ${microsToUsd(k.micros)}` }));
}

/** Smallest positive tariff among the enabled kinds, or 0 when none are enabled. */
export function cheapestEnabledRateMicros(status: EarnRates): number {
  const rates = [status.postMicros, status.videoMicros, status.modpackMicros].filter((v) => v > 0);
  return rates.length ? Math.min(...rates) : 0;
}

/**
 * Remaining headroom under the account's monthly cap, or null when the cap
 * itself is off (accountCapMicros < 0 — "submissions closed", NOT
 * "unlimited"). Never negative: a cap already exceeded reads as $0 left,
 * not a negative dollar amount next to an enabled button.
 */
export function capRemainingMicros(status: EarnCaps): number | null {
  if (status.accountCapMicros < 0) return null;
  return Math.max(0, status.accountCapMicros - status.accountUsedMicros);
}

/**
 * Display line for the account's monthly cap headroom. Blank when the cap
 * is off (-1) — there is nothing honest to show, not a negative figure.
 */
export function capRemainingLine(status: EarnCaps): string {
  const remaining = capRemainingMicros(status);
  if (remaining === null) return "";
  return `${microsToUsd(remaining)} left of your ${microsToUsd(status.accountCapMicros)} monthly cap`;
}

/**
 * The one honest reason submissions are closed right now, or null when open.
 * Checked in order from the most program-wide fact to the most specific:
 *  1. program-wide pause (the server's own verdict — GetEarnStatus.programPaused)
 *  2. account cap switched off (-1 sentinel, not "unlimited")
 *  3. no kind has a positive rate at all
 *  4. this month's submission count is exhausted (0 left; -1 never closes)
 *  5. the cheapest enabled kind no longer fits the account's remaining cap
 */
export function submissionClosedReason(status: EarnStatusLike): string | null {
  if (status.programPaused) return "The program isn't accepting new submissions right now.";
  if (status.accountCapMicros < 0) return "Submissions are closed for this account.";
  const cheapest = cheapestEnabledRateMicros(status);
  if (cheapest === 0) return "No submission types are open right now.";
  if (status.monthlySubmissionsLeft === 0) return "You've used this month's submission limit.";
  const remaining = capRemainingMicros(status);
  if (remaining !== null && remaining < cheapest) return "Your monthly cap is used up.";
  return null;
}

export function isSubmissionClosed(status: EarnStatusLike): boolean {
  return submissionClosedReason(status) !== null;
}

/**
 * Display line for this month's remaining submission count. -1 means no
 * monthly limit is configured and must read as "no limit", never as "-1 left".
 */
export function monthlyLeftLine(monthlySubmissionsLeft: number): string {
  if (monthlySubmissionsLeft < 0) return "No monthly submission limit";
  if (monthlySubmissionsLeft === 0) return "0 submissions left this month";
  if (monthlySubmissionsLeft === 1) return "1 submission left this month";
  return `${monthlySubmissionsLeft} submissions left this month`;
}
