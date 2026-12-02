// Client-side display copies of the ADR-0012 rates. The backend's config.yaml
// is the billing source of truth; these are for marketing/preview text only.
export const RATE_PER_GB_HR = 0.012; // USD per active GB-hour
export const FLAT_PER_GB_MO = 3.0;   // USD per GB per month, flat 24/7

// Free-tier marketing constants (free-tier public funnel spec §12 — every
// number must trace to code/config). These mirror the backend DEFAULTS:
//   - FREE_GRANT_HOURS: cmd/controlplane/config.go defaults FreeGrantHours
//     0 -> 20 (monthly free-tier awake-hour grant, spec §5a).
//   - FREE_RAM_GB: the free plan is hard-pinned to 2048 MB (errFreeRAM,
//     internal/api/service.go) — not configurable per account.
// The live per-account grant (GetFreeUsage) is account-scoped and can't be
// read from the public, unauthenticated /free page, so this is the
// operator-configured default, not a live read. If the operator ever changes
// freeGrantHours in config, update this constant to match.
export const FREE_GRANT_HOURS = 20;
export const FREE_RAM_GB = 2;

// How long an empty metered or free server stays awake before it hibernates —
// and so stays billed (metered) or keeps counting against the free grant.
// Mirrors the platform default `idleTimeout: "8m"` in config.prod.example.yaml
// and config.agent.prod.example.yaml (seen live: containers exited ~8 min
// after the last player left on eu-4 2026-08-17 and na-3 2026-08-21,
// docs/ops/fleet.md). Owners can override it per server (0 = this default,
// up to 1440 min); flat servers never idle-sleep. ServerSettings.tsx quotes
// the same "8 min" — change all of them together with the config.
export const IDLE_SLEEP_MINUTES = 8;

// CPU per RAM tier, as published on /pricing. Mirrors dataPlane.cpuTiers +
// burstFactor on every prod box (read 2026-09-29 from config.prod.yaml on NA
// control and config.agent.yaml on all 7 agents — identical except eu-2's
// 16 GB burst 4.0, which only understates the cap here). `guaranteed` is the
// tier baseline: the share admission control sums per node and the container
// gets as cpu weight. `burst` is the cpu.max hard cap it may reach while
// neighbours are idle — best-effort, not a promise: the explicit burst column
// for 2–16 GB, cpus × burstFactor 2.0 for 24/32 GB (lifecycle.BurstForRAM).
// Calibration: docs/reports/2026-09-09-model-b-harvest.md. 1 CPU = one
// hardware thread's time (docker --cpus). test/pricing-cpu-tiers.test.tsx pins
// this table to config.prod.example.yaml and config.agent.prod.example.yaml.
export const CPU_TIERS: ReadonlyArray<{ ramGb: number; guaranteed: number; burst: number }> = [
  { ramGb: 2, guaranteed: 0.25, burst: 1 },
  { ramGb: 4, guaranteed: 0.5, burst: 2 },
  { ramGb: 8, guaranteed: 1, burst: 2 },
  { ramGb: 16, guaranteed: 1.5, burst: 3 },
  { ramGb: 24, guaranteed: 3, burst: 6 },
  { ramGb: 32, guaranteed: 4, burst: 8 },
];
// Every prod box (lscpu 2026-09-29): AMD Ryzen 7 9700X, 8 cores / 16 threads,
// Zen 5. Admission ceiling per box = cores 8.0 − headroomCores 1.5 (config on
// all 8 boxes) — the free pool is carved out of it, not added on top.
export const NODE_CPU_MODEL = "AMD Ryzen 7 9700X (Zen 5)";
export const NODE_CORES = 8;
export const NODE_GUARANTEED_CPU_CEILING = 6.5;
export function cpuTierFor(ramGb: number) {
  return CPU_TIERS.find((t) => t.ramGb === ramGb);
}

// Contribution ("Earn") program marketing constants — mirror the DEFAULTS in
// cmd/controlplane/config.go's applyDefaults (ContributionConfig:
// PostMicros/VideoMicros/ModpackMicros/AccountMonthlyCapMicros/
// ProgramMonthlyCapMicros/MonthlySubmissions). Config is the billing source of
// truth and an operator can override it per deployment, so the public /earn
// page calls these "current published rates" rather than fixed ones, and
// points readers at the panel's Earn tab (GetEarnStatus, a live read) for the
// number that actually applies before they submit. If you change a rate or
// cap in config.go, update these numbers in the same change — nothing here
// re-reads config.go automatically.
export const EARN_POST_USD = 3;
export const EARN_VIDEO_USD = 5;
export const EARN_MODPACK_USD = 10;
export const EARN_ACCOUNT_CAP_USD = 50;
export const EARN_PROGRAM_CAP_USD = 300;
export const EARN_MONTHLY_SUBMISSIONS_DEFAULT = 6;

// Monthly bill math shared by the landing/cost-page calculator widget AND the
// server-rendered cost scenarios. Lives here (not in the "use client" widget) so
// server components can call it — a client module's exports are client references.
// Rates per ADR-0012 (4 GB → flat $12/mo); test/calculator.test.tsx pins the values.
export function computeBill(ramGB: number, hoursPerDay: number) {
  const metered = ramGB * hoursPerDay * 30 * RATE_PER_GB_HR;
  const flat = ramGB * FLAT_PER_GB_MO;
  const savePct = Math.max(0, Math.round((1 - metered / flat) * 100));
  return { metered, flat, savePct };
}

// Partner discount (ADR-0076) — DISPLAY math only. The backend charges exact
// integer µ$ through billing.Discounted; these two helpers exist so the panel
// can caption a price the API already discounted, or preview a create-time
// estimate with the account's effective bps from GetAccountLimits.
export function applyDiscount(usd: number, bps: number): number {
  if (!bps || bps <= 0) return usd;
  return (usd * (10000 - Math.min(bps, 10000))) / 10000;
}
// 5000 → "50", 2550 → "25.5" (no trailing zeros, no rounding surprises).
// A 100 % discount is a comp (internal/store CompBps): nothing is charged and a
// $0 or negative wallet does not stop or block the account's servers.
export const COMP_BPS = 10000;
export function isComp(discountBps: number | null | undefined): boolean {
  return (discountBps ?? 0) >= COMP_BPS;
}

// May this account start servers? Mirrors store.AccountFunded: a positive
// wallet or an active comp. balanceMicros null = unknown (member, or a failed
// read) → assume funded and let the backend's own refusal speak.
export function accountFunded(balanceMicros: number | null | undefined, discountBps: number | null | undefined): boolean {
  if (balanceMicros === null || balanceMicros === undefined) return true;
  return balanceMicros > 0 || isComp(discountBps);
}

export function discountPercentLabel(bps: number): string {
  return String(Math.round(bps) / 100);
}

// The free plan has ended (founder, 2026-11-05: TrueTick stays open for a
// month on paid plans only). The control plane refuses free creates and hides
// free slots (api.FreePlanEnded); this hides the plan everywhere the site
// offers it — the Free price card, its JSON-LD Offer, the footer link and the
// /free landing, which now says the plan has ended.
export const FREE_PLAN_ENDED = true;

// Only paid credit exists now (founder, 2026-11-05): no signup bonus, no
// referral rewards, and the Earn program has ended (api.UnpaidCreditEnded);
// existing unpaid credit was zeroed. Hides Earn and the invite card, and
// /earn says the program ended.
export const UNPAID_CREDIT_ENDED = true;
