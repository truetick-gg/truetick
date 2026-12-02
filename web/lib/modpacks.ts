import fs from "fs";
import path from "path";

export type PackMeta = {
  slug: string;
  title: string;
  summary: string;
  metaSummary: string;
  bodyExcerpt: string;
  iconUrl: string;
  loaders: string[];
  gameVersions: string[];
  downloads: number;
  followers: number;
  updated: string;
  categories: string[];
  modrinthUrl: string;
};

type Dataset = { fetchedAt: string; packs: PackMeta[]; retired?: string[] };

// Loaders we actually run (matches the gate in scripts/gen-modpack-data.mjs). A pack's raw
// `loaders` array can still list ones we don't host (e.g. a forge+quilt cross-pack) — badges and
// fact panels must filter through this before rendering, so we never claim support we don't have.
export const SUPPORTED_LOADERS = ["neoforge", "forge", "fabric"];
export const LOADER_LABEL: Record<string, string> = { forge: "Forge", neoforge: "NeoForge", fabric: "Fabric" };

export function runnableLoaders(loaders: string[]): string[] {
  return loaders.filter(l => SUPPORTED_LOADERS.includes(l));
}

function dataset(): Dataset {
  const p = path.join(process.cwd(), "content", "modpacks.json");
  return JSON.parse(fs.readFileSync(p, "utf8"));
}

export function listModpacks(): PackMeta[] {
  return dataset().packs;
}

export function getModpack(slug: string): PackMeta | null {
  return dataset().packs.find(p => p.slug === slug) ?? null;
}

/** A pack that had a page in an earlier snapshot (see retiredSlugs in modpacks-gen.mjs). */
export function isRetiredModpack(slug: string): boolean {
  return (dataset().retired ?? []).includes(slug);
}

export function modpacksFetchedAt(): string {
  return dataset().fetchedAt;
}

/**
 * Meta description for a pack page.
 *
 * Measured 2026-08-12: all 30 pack descriptions were shorter than 120 characters
 * (32 / 77 / 157 for min / median / max) because they came from `metaSummary`, an
 * excerpt of the Modrinth body — often a single clause. Google rewrites those.
 *
 * This composes from fields we hold instead, so length is controlled and the text
 * describes what WE do with the pack, which the Modrinth listing does not.
 *
 * Honesty: no tick-metric claim here. Fabric packs below Minecraft 1.20.3 have no
 * tick command at all, so a blanket "live TPS" on all 30 pages would be false for
 * some of them — the page body states the per-loader truth, a 155-character
 * snippet cannot.
 */
export function packMetaDescription(pack: PackMeta): string {
  const loaders = runnableLoaders(pack.loaders).map(l => LOADER_LABEL[l]);
  const loaderText = loaders.length ? loaders.join("/") : "modded";
  // Newest game version we actually list for the pack, if the snapshot has one.
  const version = pack.gameVersions.length ? pack.gameVersions[pack.gameVersions.length - 1] : "";
  const head = `Run a ${pack.title} server on TrueTick: the ${loaderText} pack${version ? ` for Minecraft ${version}` : ""} installs automatically from its Modrinth manifest.`;
  const tails = [
    " Metered billing charges only the hours it is awake, and a sleeping server costs nothing.",
    " Metered billing charges only the hours it is awake.",
    " Billed per active hour, not per month.",
    "",
  ];
  // Pick the longest tail that keeps the whole thing inside the snippet window.
  for (const tail of tails) {
    const s = head + tail;
    if (s.length <= 158) return s;
  }
  // Pack titles are long enough (up to ~43 chars) that the head alone can overflow;
  // trim on a word boundary rather than shipping a mid-word cut.
  return head.slice(0, 155).replace(/\s+\S*$/, "") + "…";
}

/**
 * Other packs sharing a category, most-downloaded first.
 *
 * Each pack page had exactly ONE contextual inbound link (the hub) and ONE
 * outbound, making 30 of the site's 62 URLs a dead end that received crawl budget
 * and passed nothing on. Category siblings are the honest relation available in
 * the snapshot — no invented "people also liked".
 */
export function relatedModpacks(pack: PackMeta, limit = 6): PackMeta[] {
  const cats = new Set(pack.categories);
  if (cats.size === 0) return [];
  const all = listModpacks();
  const candidates = all
    .filter(p => p.slug !== pack.slug && p.categories.some(c => cats.has(c)))
    .sort((a, b) => {
      const shared = (p: PackMeta) => p.categories.filter(c => cats.has(c)).length;
      return shared(b) - shared(a) || b.downloads - a.downloads || a.slug.localeCompare(b.slug);
    });
  if (candidates.length <= limit) return candidates;
  // Straight "top N by downloads" concentrates every inbound link on the popular
  // packs and starves the tail — measured: 6 packs would have received ZERO links
  // from siblings, which is the opposite of what a long-tail cluster needs. So each
  // page starts at its own offset in the candidate list. Deterministic (derived from
  // the pack's index, no randomness — the build must be reproducible) and honest:
  // every candidate genuinely shares a category, only the pick order rotates.
  const offset = Math.max(0, all.findIndex(p => p.slug === pack.slug)) % candidates.length;
  return Array.from({ length: limit }, (_, i) => candidates[(offset + i) % candidates.length]);
}
