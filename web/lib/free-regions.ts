import type { RegionFreeSlots } from "@/lib/api";

// Every free-enabled region from GetFreeAvailability, code-sorted for a stable
// render. A region the operator hasn't opted in reports freeSlotsTotal=0 and is
// honestly omitted (never guessed) — /free's availability card and CTA band and
// the Free plan card (components/landing/FreeRegions.tsx) only ever speak about
// regions with a real pool, and they share this one filter so they cannot
// disagree about which regions those are (rule 5).
//
// Type-only import: lib/api is server-only, and this module must stay safe to
// import from anywhere.
export function freeRegionPools(regions: RegionFreeSlots[]) {
  return regions
    .filter((r) => r.freeSlotsTotal > 0)
    .sort((a, b) => a.region.localeCompare(b.region))
    .map((r) => ({ code: r.region, freeSlotsTotal: r.freeSlotsTotal, freeSlotsOpen: r.freeSlotsOpen, wakeSlots: r.wakeSlots }));
}
