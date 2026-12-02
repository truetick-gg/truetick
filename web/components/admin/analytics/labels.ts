// Shared names for admin analytics v2. Category / metric / type keys come from
// the control plane (see the AdminAnalyticsOverviewRequest comment in
// proto/controlplane/v1/controlplane.proto) — this file only maps them to
// labels and, for the stacked charts, to a fixed color per entity.
//
// Chart colors: the --viz-* tokens (tokens.css — validated categorical set) in
// their fixed order. Color follows the entity: a series keeps its slot even
// when another series is empty.
export const SERIES_COLORS = {
  payment: "var(--viz-1)",
  credit_signup: "var(--viz-2)",
  credit_admin: "var(--viz-3)",
  credit_promo: "var(--viz-4)",
  credit_rest: "var(--viz-5)",
  charge_flat: "var(--viz-1)",
  charge_metered: "var(--viz-2)",
} as const;

export const TYPE_LABELS: Record<string, string> = {
  payment: "Paddle payment",
  refund: "Refund",
  charge_flat: "Flat-plan charge",
  charge_metered: "Metered charge",
  credit_signup: "Welcome credit",
  credit_admin: "Admin grant",
  credit_clawback: "Admin clawback",
  credit_promo: "Promo code",
  credit_referral: "Referral bonus",
  credit_contribution: "Contribution reward",
  other: "Other ledger entry",
  signup: "Signup",
  server_create: "Server created",
  server_delete: "Server deleted",
  server_reap: "Removed by reaper",
  server_resize: "Server resized",
  server_migrate: "Server moved (admin)",
  server_auto_migrate: "Server moved (auto)",
  server_owner_move: "Server moved (owner)",
  wake: "Wake on join",
  start_error: "Start error",
  wake_timeout: "Wake timeout",
  quota_stop: "Stopped: disk quota",
};

// Feed types grouped for the filter chips, in display order. Must cover
// internal/api.ActivityTypes exactly (test/admin-analytics-v2.test.ts pins it).
export const TYPE_GROUPS: { label: string; types: string[] }[] = [
  { label: "Money", types: ["payment", "refund"] },
  { label: "Credits", types: ["credit_signup", "credit_admin", "credit_clawback", "credit_promo", "credit_referral", "credit_contribution", "other"] },
  { label: "Accounts & servers", types: ["signup", "server_create", "server_delete", "server_reap", "server_resize", "server_migrate", "server_auto_migrate", "server_owner_move"] },
  { label: "Usage", types: ["charge_flat", "charge_metered"] },
  { label: "Runtime", types: ["wake", "start_error", "wake_timeout", "quota_stop"] },
];

export const ALL_TYPES = TYPE_GROUPS.flatMap((g) => g.types);

// What the feed shows when no type filter is set: money, credits and
// account/server lifecycle. Charges (one row per server per day) and runtime
// events (thousands of wakes/timeouts) would bury them — one click away.
export const DEFAULT_TYPES = TYPE_GROUPS.filter((g) => g.label !== "Usage" && g.label !== "Runtime").flatMap((g) => g.types);

export function typeLabel(t: string): string {
  return TYPE_LABELS[t] ?? t;
}
