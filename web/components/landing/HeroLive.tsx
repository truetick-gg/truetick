import { getPublicServerStatus, type PublicServerStatus } from "@/lib/api";
import { SHOWCASE_SLUG } from "@/lib/links";
import { HeroCard } from "./HeroCard";

// I1 (final whole-branch review): cp() (lib/api.ts) hardcodes `cache:
// "no-store"`, which opts this segment out of the data cache — there is no
// cached copy to serve while a slow control plane is waited out, so the
// timeout here IS the worst-case added latency on the landing page's TTFB,
// for every visitor and every crawler. 2s is ample for a card that already
// degrades gracefully to "temporarily unavailable" on ANY failure, timeout
// included — see HeroCard's fail-soft state === null branch.
const HERO_STATUS_TIMEOUT_MS = 2_000;

/**
 * Fetches the showcase server's public status for the hero.
 *
 * Same call and the same fail-soft contract the /s/[slug] page uses: a
 * control plane that is down (or slow) must degrade the hero to a card with
 * no numbers, never take the landing page down or slow with it. Unlike
 * /s/[slug], this call passes a short timeout (above) instead of the 20s
 * default, and the page carries no `revalidate` export — cp()'s `no-store`
 * means every request is live regardless, so there is nothing for
 * `revalidate` to apply to (a previous version of this comment claimed a
 * 15s cache that was never actually in effect).
 */
export async function HeroLive() {
  let status: PublicServerStatus | null = null;
  try {
    status = await getPublicServerStatus(SHOWCASE_SLUG, HERO_STATUS_TIMEOUT_MS);
  } catch {
    status = null;
  }
  return <HeroCard slug={SHOWCASE_SLUG} status={status} />;
}
