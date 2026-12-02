import { getFreeAvailability } from "@/lib/api";
import { freeRegionPools } from "@/lib/free-regions";

// Same budget and the same reason as HeroLive's: cp() is `no-store`, so this
// timeout is the most a slow control plane can add to the landing's TTFB. The
// two fetches run side by side while the page renders, so it adds no latency
// on top of HeroLive's.
const FREE_REGIONS_TIMEOUT_MS = 2_000;

/**
 * The regions the Free plan card names — read live, never typed in.
 *
 * The card used to say "EU" while /free offered EU and NA: which regions have a
 * free pool is operator config (free_pool_cores per node), so it is read from
 * the endpoint /free uses and filtered by the same helper. Anything short of a
 * clean answer — an error, a timeout, no region with a pool — names no region
 * at all rather than a guessed one (rule 5).
 *
 * Renders its own separator so the card can place it after the unit without
 * knowing whether anything came back.
 */
export async function FreeRegions() {
  let codes: string[];
  try {
    const { regions } = await getFreeAvailability(FREE_REGIONS_TIMEOUT_MS);
    codes = freeRegionPools(regions).map((r) => r.code.toUpperCase());
  } catch {
    return null;
  }
  if (codes.length === 0) return null;
  return <>{` · ${codes.join(" & ")}`}</>;
}
