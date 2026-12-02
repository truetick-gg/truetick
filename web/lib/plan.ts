// Pure display helpers for a server's billing plan — the one place the panel's
// money sentences per plan live: the server detail page's spec line
// (web/app/dashboard/servers/[id]/page.tsx feeds planTileInfo into
// ServerSpecLine), PlanSwitch's labels and confirm dialog, the "Servers"
// summary line (lib/serversSummary.ts) and its empty state
// (components/dashboard/ServersEmptyOrList.tsx), and the wallet page. Extracted so each
// plan's copy is unit-testable without rendering the async server-component
// pages (mirrors the web/lib/createServer.ts estimate-fn pattern).
//
// Every sentence here restates how a biller actually charges:
//   - metered: internal/billing/meter.go debits running servers per 60 s
//     tick, per GB-hour of RAM; a hibernated server is not in the sweep.
//   - flat: internal/billing/flat.go sweeps running servers hourly and charges
//     each at most one daily price per UTC day (dedup key
//     flat-day:<id>:<day>); a day it stays stopped is not charged, and a run
//     that ends before the next sweep isn't either. That is not "one charge a
//     day": a mid-day RAM increase posts its own prorated kind='flat' charge
//     (internal/api/resize.go ProrateRemainderOfDay ->
//     store.ResizeServerWithCharge), so no sentence here says "once".
//   - free: meter.go counts awake seconds against the monthly grant and never
//     touches the wallet.
//
// No prices here. The panel's convention (ResourcesPane) is that a price
// shown to a customer comes from the API quote — config-backed and already
// net of the account's partner discount (ADR-0076, "Prices in the panel
// already include it") — never from lib/pricing's marketing constants, which
// know neither the account's discount nor a config change. The free grant's
// number likewise lives only in getFreeUsage/freeHoursLine (rule #6, no
// invented numbers).

import { discountPercentLabel } from "@/lib/pricing";

export type Plan = "metered" | "flat" | "free";

/** Short plan label shared by the info-tile and PlanSwitch. */
export const PLAN_LABEL: Record<Plan, string> = {
  metered: "Metered",
  flat: "Flat 24/7",
  free: "Free",
};

const PLAN_ORDER: Plan[] = ["metered", "flat", "free"];

/**
 * The distinct plans among `servers`, in a fixed order. A missing or unknown
 * plan counts as metered, mirroring every caller's `plan ?? "metered"`.
 */
export function accountPlans(servers: { plan?: string }[]): Plan[] {
  const seen = new Set<Plan>(servers.map((s) => (s.plan === "flat" || s.plan === "free" ? s.plan : "metered")));
  return PLAN_ORDER.filter((p) => seen.has(p));
}

/** How each plan draws from the wallet — one sentence each, restating its biller. */
const WALLET_RULE: Record<Plan, string> = {
  metered: "Metered servers bill per GB-hour while awake. Asleep, they cost nothing.",
  flat: "Flat servers bill per UTC day they run. A day one stays stopped isn't charged.",
  free: "Free-plan servers never draw from the wallet. They use a monthly grant of awake hours.",
};

/**
 * The wallet page's billing sentences for the plans this account actually
 * has. With no servers yet — or when the server list couldn't be read (null)
 * — there is no account to be specific about, so it states both paid plans'
 * rules: platform rules, not a claim about what this account runs.
 */
export function walletBillingNote(plans: Plan[] | null): string {
  const ps: Plan[] = plans && plans.length > 0 ? plans : ["metered", "flat"];
  return ps.map((p) => WALLET_RULE[p]).join(" ");
}

/**
 * The empty wallet's body. Funds are needed "to start" on every account, Free
 * included: no server starts or wakes while the balance isn't positive —
 * admit's BalanceOK is WalletPositive (balance_micros > 0) with no plan check
 * (cmd/controlplane/main.go), and an agent node's AuthorizeWake checks the
 * balance before the free-grant gate (internal/clustersvc/controlserver.go) —
 * and this state renders only at exactly $0 (walletUtils.shouldShowEmpty).
 * Free-plan servers never draw from the wallet, so where the account has one
 * the lead says the gate covers them too; otherwise "to start" reads as a
 * contradiction of the rule after it.
 */
export function walletEmptyBody(plans: Plan[] | null, payMethods: string): string {
  const lead = plans?.includes("free")
    ? `Add funds by ${payMethods} to start. At a $0 balance no server can start or wake, Free-plan ones included.`
    : `Add funds by ${payMethods} to start.`;
  return `${lead} ${walletBillingNote(plans)}`;
}

/**
 * Info-tile main label + sub-caption for a server's plan. An unrecognized or
 * omitted plan defaults to metered, mirroring every caller's `plan ?? "metered"`.
 */
export function planTileInfo(plan?: string): { label: string; sub: string } {
  if (plan === "flat") return { label: PLAN_LABEL.flat, sub: "billed per UTC day it runs" };
  if (plan === "free") return { label: PLAN_LABEL.free, sub: "monthly free hours" };
  return { label: PLAN_LABEL.metered, sub: "pay per GB-hour" };
}

/**
 * One server's price on each paid plan at the size it has now: the API's
 * resize quote (GetResizeQuote) asked for the current size, which it refuses
 * as a resize but still prices — its documented contract in
 * internal/api/resize.go. hourly/daily are already net of the account's
 * partner discount; discountBps is the discount that was applied.
 */
export type PlanPrice = { ramMb: number; hourlyMicros: number; dailyMicros: number; discountBps: number };

/**
 * How long PlanSwitch waits for that price before it opens the dialog without
 * a number ("This server's price couldn't be loaded right now").
 */
export const PLAN_PRICE_WAIT_MS = 4000;

/**
 * The bound getPlanPriceAction puts on the quote request itself. Giving up in
 * the browser frees nothing: Next runs a tab's server actions one at a time,
 * so the confirmed switch — and every other button in the tab — queues behind
 * a price action that is still waiting. The quote asks the server's node for
 * capacity, and a remote node's GetCapacity has no deadline of its own, so
 * the action bounds the quote below PLAN_PRICE_WAIT_MS and has normally
 * returned by the time the dialog opens without it. It bounds only the
 * quote: the session check and GetServer before it keep cp()'s 20 s default.
 */
export const PLAN_PRICE_QUOTE_TIMEOUT_MS = 3000;

function usd(micros: number, dp: number): string {
  return `$${(micros / 1_000_000).toFixed(dp)}`;
}

function gb(ramMb: number): string {
  return `${Math.round((ramMb / 1024) * 10) / 10} GB`;
}

// The dialog's disclosures (see isPlanSwitchCaveat below).
const METERED_KEPT = "Metered time already billed today isn't refunded.";
const FLAT_KEPT = "If today's flat day is already charged, it isn't refunded, and metered time today is billed on top of it.";
const PRICE_MISSING = "This server's price couldn't be loaded right now.";

/**
 * What PlanSwitch's confirm dialog lists under "Takes effect now": the target
 * plan's price for THIS server (or the rule alone when no price could be
 * loaded — never a guessed number), then what the switch does to money.
 * Every line restates a biller rule (see the file header):
 *   - to flat: nothing is charged by the switch itself (SetServerPlan only
 *     writes the plan); the first hourly sweep that sees it running charges
 *     the whole UTC day, however late it started (flat.go: "a mid-day start
 *     pays the full day"). The copy says what a CHARGED day costs, not that
 *     every day it runs is charged: a run that ends between two sweeps isn't.
 *   - a mid-day switch keeps what the old plan already charged today, and the
 *     new plan bills today as well (review bill-08): from metered, the
 *     morning's accruals stay; from flat, a posted flat-day charge has no
 *     refund path and the meter starts charging on top of it. Said here rather
 *     than left for the owner to find on the ledger.
 *   - from free: the meter debits the wallet for any plan but free.
 */
export function planSwitchConsequences(from: string, to: "metered" | "flat", price: PlanPrice | null): string[] {
  const out: string[] = [];
  if (to === "flat") {
    out.push(
      price
        ? `Flat: ${usd(price.dailyMicros, 2)} for each UTC day this ${gb(price.ramMb)} server runs. A day it stays stopped isn't charged.`
        : "Flat is billed per UTC day it runs. A day it stays stopped isn't charged.",
    );
    out.push("Nothing is charged now. A charged day costs the full daily price, even if the server started late in the day.");
    if (from === "metered") out.push(METERED_KEPT);
  } else {
    out.push(
      price
        ? `Metered: ${usd(price.hourlyMicros, 3)} per hour this ${gb(price.ramMb)} server is awake. Asleep, it costs nothing.`
        : "Metered is billed per GB-hour while it's awake. Asleep, it costs nothing.",
    );
    if (from === "flat") out.push(FLAT_KEPT);
  }
  if (from === "free") out.push("From now on it draws from your wallet, not the free-hour grant.");
  if (price && price.discountBps > 0) out.push(`Includes your ${discountPercentLabel(price.discountBps)}% partner discount.`);
  if (!price) out.push(PRICE_MISSING);
  return out;
}

/**
 * Whether a planSwitchConsequences line is a disclosure rather than a term of
 * the new plan: money the switch doesn't give back (bill-08), or a price the
 * dialog couldn't show. PlanSwitch passes these to the dialog as caveats — a
 * warn mark — instead of under the green check the plan's terms get.
 */
export function isPlanSwitchCaveat(line: string): boolean {
  return line === METERED_KEPT || line === FLAT_KEPT || line === PRICE_MISSING;
}
