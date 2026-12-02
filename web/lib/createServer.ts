// Pure helpers for the Create-server form — client-safe, no server-only imports.
// Exported here so they can be tested independently without triggering server-only errors.
import { RATE_PER_GB_HR, FLAT_PER_GB_MO, applyDiscount, discountPercentLabel } from "@/lib/pricing";

// ---------------------------------------------------------------------------
// RAM tiers offered in the create-server slider.
// Uniform 2048 MB step so the <input type=range> lands on every value
// (2,4,6,8,10,12,14,16 GB). Backend right-sizes CPU per tier (ADR-0022);
// intermediate values round CPU UP to the next tier — 10/12/14 GB get the
// 16 GB 2.0-CPU tier (generous, never oversold).
// Spec: docs/superpowers/specs/2026-06-17-16gb-server-tier-design.md
// ---------------------------------------------------------------------------
export const RAM_OPTIONS_MB = [2048, 4096, 6144, 8192, 10240, 12288, 14336, 16384] as const;
export const RAM_MIN = RAM_OPTIONS_MB[0];
export const RAM_MAX = RAM_OPTIONS_MB[RAM_OPTIONS_MB.length - 1];
export const RAM_STEP = RAM_OPTIONS_MB[1] - RAM_OPTIONS_MB[0];

// Hard ceiling: a whole node (API maxServerRamMB). The account ceiling
// (max_ram_mb, default 16384) clamps every slider, so only an admin-raised
// account sees past 32 GB; above 32 GB CPU/disk stay at the top tier's.
export const RAM_CEILING_MB = 57344;

/**
 * RAM slider options for an account: 2048 MB → min(RAM_CEILING_MB, maxRamMb),
 * uniform 2048 MB step. Default accounts (16384) get the public 2–16 set; an
 * admin-raised ceiling (e.g. 32768) unlocks 24/32 GB premium tiers.
 */
export function ramOptions(maxRamMb: number): number[] {
  const top = Math.min(RAM_CEILING_MB, Math.max(RAM_MIN, maxRamMb || RAM_MAX));
  const out: number[] = [];
  for (let v = RAM_MIN; v <= top; v += RAM_STEP) out.push(v);
  return out;
}

/** Returns true when `s` is a valid server hostname: lowercase a-z, 0-9, dashes, length >= 3. */
export function validHostname(s: string): boolean {
  return /^[a-z0-9-]{3,}$/.test(s);
}

/**
 * Metered estimate: ~5 active hours/day × 30 days at the real ADR-0012 rate.
 * Labeled "not a quote" in the UI.
 */
export function meteredEstimate(ramGb: number): string {
  const mo = ramGb * RATE_PER_GB_HR * 5 * 30;
  return `~$${mo.toFixed(2)}/mo at 5 h/day`;
}

/**
 * Flat estimate: ramGb × real ADR-0012 flat rate ($/GB/month).
 * Labeled "not a quote" in the UI.
 */
export function flatEstimate(ramGb: number): string {
  const mo = ramGb * FLAT_PER_GB_MO;
  return `$${mo.toFixed(0)}/mo flat`;
}

/**
 * Free-tier estimate line: always $0.00 (no metering), with the REAL
 * operator-configured grant hours (from GetFreeUsage — never a hardcoded
 * number). The grant resets on the 1st of each UTC calendar month.
 */
export function freeEstimate(grantHours: number): string {
  return `$0.00 — ${grantHours} free hours per month, then it sleeps until the 1st`;
}

export type Plan = "metered" | "flat" | "free";

/** Decomposed estimate for the two-pane SummaryPanel's big-number cost display. */
export type PlanEstimate = { big: string; unit: string; detail: string; foot: string };

/**
 * Structured cost estimate for the create-server SummaryPanel — same real
 * ADR-0012 rates as meteredEstimate/flatEstimate/freeEstimate above, split
 * into {big, unit, detail, foot} so the panel can render the big VT323 figure
 * separately from the caption. Every number traces to lib/pricing.ts — the
 * flat line uses the real FLAT_PER_GB_MO ($3/GB-mo), NOT the design
 * prototype's placeholder rate×24×30 (=$8.64/GB-mo). `grantHours` is only
 * read for the free plan (the real per-account grant from GetFreeUsage).
 *
 * `discountBps` (ADR-0076) is the account's EFFECTIVE partner discount from
 * GetAccountLimits — 0 when none/expired. Applied on top of these same
 * constants via lib/pricing's applyDiscount, never a separate rate: `big`
 * becomes the discounted price and `detail` names the list price alongside
 * it (controller ruling — this is still "Estimate — not a quote", not a
 * live-priced surface, so the discount preview lives here rather than in a
 * new API call).
 */
export function planEstimate(plan: Plan, ramGb: number, grantHours = 0, discountBps = 0): PlanEstimate {
  if (plan === "free") {
    return {
      big: "$0.00",
      unit: "/mo",
      detail: `${grantHours} free hours, then sleeps until the 1st`,
      foot: "No card charged while on Free.",
    };
  }
  const pct = discountBps > 0 ? ` · ${discountPercentLabel(discountBps)}% partner discount` : "";
  if (plan === "flat") {
    const list = ramGb * FLAT_PER_GB_MO;
    const mo = applyDiscount(list, discountBps);
    return {
      big: discountBps > 0 ? `$${mo.toFixed(2)}` : `$${mo.toFixed(0)}`,
      unit: "/mo",
      detail: `${ramGb} GB always-on, 24/7${pct}${discountBps > 0 ? `, list $${list.toFixed(0)}/mo` : ""}`,
      foot: "Charged daily while running.",
    };
  }
  const list = ramGb * RATE_PER_GB_HR * 5 * 30;
  const mo = applyDiscount(list, discountBps);
  return {
    big: `~$${mo.toFixed(2)}`,
    unit: "/mo",
    // Hours awake, not hours played: the meter bills every running minute,
    // the idle wait before sleep included (internal/billing/meter.go).
    detail: `${ramGb} GB at ~5 h/day awake${pct}${discountBps > 0 ? `, list ~$${list.toFixed(2)}/mo` : ""}`,
    foot: "Estimate, not a quote. Sleeps free.",
  };
}
