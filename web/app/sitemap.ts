import type { MetadataRoute } from "next";
import { listPosts } from "@/lib/blog";
import { listDocs } from "@/lib/content";
import { listModpacks, modpacksFetchedAt } from "@/lib/modpacks";
import { benchRun } from "@/lib/bench";
import { listCorePages } from "@/lib/cores";

export default function sitemap(): MetadataRoute.Sitemap {
  const SITE = "https://truetick.gg";
  const docRoutes = (col: "compare" | "guides" | "help") =>
    listDocs(col).map(d => ({ url: `${SITE}/${col}/${d.slug}`, lastModified: new Date(d.updated ?? d.date), changeFrequency: "monthly" as const, priority: 0.7 }));
  // Home lastModified tracks the freshest content date, not build time, so the
  // "/" entry doesn't churn on every rebuild (a noisy signal for crawlers).
  const contentDates = [
    ...listPosts().map(p => p.updated ?? p.date),
    ...listDocs("compare").map(d => d.updated ?? d.date),
    ...listDocs("guides").map(d => d.updated ?? d.date),
    modpacksFetchedAt(),
  ].sort();
  const homeLastMod = new Date(contentDates[contentDates.length - 1] ?? modpacksFetchedAt());
  return [
    { url: `${SITE}/`, lastModified: homeLastMod, changeFrequency: "weekly", priority: 1 },
    { url: `${SITE}/pricing`, changeFrequency: "monthly", priority: 0.9 },
    // /free is the free-tier SEO acquisition landing page (FIX 5, free-funnel
    // review) — its whole purpose is discovery, so it gets the same priority
    // band as /pricing, not the default omission.
    { url: `${SITE}/free`, changeFrequency: "daily" as const, priority: 0.9 },
    // /earn — the contribution-program acquisition page (fix round 1, Task 10
    // review): built to attract links, like /free, so it belongs in the same
    // discovery tier rather than being omitted.
    { url: `${SITE}/earn`, changeFrequency: "monthly" as const, priority: 0.8 },
    { url: `${SITE}/developers`, changeFrequency: "monthly" as const, priority: 0.8 },
    { url: `${SITE}/minecraft-server-cost`, changeFrequency: "monthly" as const, priority: 0.8 },
    { url: `${SITE}/blog`, changeFrequency: "weekly", priority: 0.8 },
    { url: `${SITE}/compare`, changeFrequency: "monthly" as const, priority: 0.7 },
    { url: `${SITE}/guides`, changeFrequency: "monthly" as const, priority: 0.7 },
    { url: `${SITE}/help`, changeFrequency: "monthly" as const, priority: 0.7 },
    { url: `${SITE}/modpacks`, changeFrequency: "weekly" as const, priority: 0.8 },
    // /benchmarks — измерения с сырыми данными: ссылочный актив, не витрина,
    // поэтому индексируем оба адреса. Данные статичны до следующего прогона.
    { url: `${SITE}/benchmarks`, changeFrequency: "monthly" as const, priority: 0.7 },
    { url: `${SITE}/benchmarks/cpu-oversell`, lastModified: new Date(benchRun.manifest.capturedAt), changeFrequency: "yearly" as const, priority: 0.8 },
    // /tickwait — the open-source CPU-wait plugin (ADR-0105), built to be linked
    // to. Report pages (/tickwait/r/<id>) are noindex and stay out of here.
    { url: `${SITE}/tickwait`, changeFrequency: "weekly" as const, priority: 0.8 },
    { url: `${SITE}/status`, changeFrequency: "always" as const, priority: 0.6 },
    { url: `${SITE}/trust`, changeFrequency: "monthly" as const, priority: 0.6 },
    // Trust surface: the site took card payments with no /about and no /contact
    // at all until 2026-08-12 (measured — both returned 404).
    { url: `${SITE}/about`, changeFrequency: "monthly" as const, priority: 0.6 },
    { url: `${SITE}/contact`, changeFrequency: "monthly" as const, priority: 0.6 },
    { url: `${SITE}/terms`, changeFrequency: "yearly" as const, priority: 0.3 },
    { url: `${SITE}/privacy`, changeFrequency: "yearly" as const, priority: 0.3 },
    { url: `${SITE}/refunds`, changeFrequency: "yearly" as const, priority: 0.3 },
    // Per-core hosting pages — the phase-0 probe for the "<core> server hosting"
    // query class (lib/cores.ts explains why only one ships today).
    ...listCorePages().map(c => ({ url: `${SITE}/minecraft-server-hosting/${c.slug}`, lastModified: new Date(c.updated), changeFrequency: "monthly" as const, priority: 0.8 })),
    ...listPosts().map(p => ({ url: `${SITE}/blog/${p.slug}`, lastModified: new Date(p.updated ?? p.date), changeFrequency: "monthly" as const, priority: 0.7 })),
    ...docRoutes("compare"),
    ...docRoutes("guides"),
    ...docRoutes("help"),
    ...listModpacks().map(p => ({ url: `${SITE}/modpacks/${p.slug}`, lastModified: new Date(modpacksFetchedAt()), changeFrequency: "monthly" as const, priority: 0.6 })),
  ];
}
