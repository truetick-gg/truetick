// JSON-LD builders. Honesty rule: no fabricated ratings/reviews.
import { DISCORD_INVITE, SOCIAL_PROFILES } from "./links";
import { FREE_GRANT_HOURS, FREE_PLAN_ENDED, FREE_RAM_GB } from "./pricing";
import type { FaqItem } from "./faq-data";
import type { PostMeta } from "./blog";
import type { DocMeta } from "./content";
import type { PackMeta } from "./modpacks";
import { benchRun } from "./bench";

const SITE = "https://truetick.gg";
const ORG_ID = `${SITE}/#org`;

/**
 * Serializes a JSON-LD graph for embedding in a <script> tag.
 *
 * JSON.stringify does NOT escape "<", so a literal "</script>" anywhere in a
 * string value closes the tag early and the remainder parses as HTML. Most of
 * our JSON-LD is built from committed markdown, but modpack titles and summaries
 * come from Modrinth — outside this repo, refreshed by a script — so at least one
 * emitter carries third-party text. Escaping "<" here is cheap and covers all of
 * them; < is valid inside a JSON string and parses back to "<".
 */
export function ldJson(data: unknown): string {
  return JSON.stringify(data).replace(/</g, "\\u003c");
}

// Shared Organization node (referenced by @id from Service/WebSite/Article so the
// entity is defined once). sameAs ties the brand to its real profiles so search
// engines resolve the "TrueTick" entity (and don't confuse it with the similarly
// named competitor). Discord is env-gated (omitted when unset — never ship "#");
// the rest are stable public profiles from SOCIAL_PROFILES.
const SAME_AS = [
  ...(DISCORD_INVITE && DISCORD_INVITE !== "#" ? [DISCORD_INVITE] : []),
  ...SOCIAL_PROFILES,
];
const organization = {
  "@type": "Organization",
  "@id": ORG_ID,
  name: "TrueTick",
  url: SITE,
  logo: `${SITE}/brand/icon-512.png`,
  description: "Minecraft server hosting with live TPS, no overselling, and billing only while your server is awake.",
  ...(SAME_AS.length ? { sameAs: SAME_AS } : {}),
};

// Shared Offer nodes (metered + flat + free) — both landingJsonLd and
// pricingJsonLd reference the same source so the Service nodes can't drift.
// The free Offer is bounded (hours/RAM/region/slots) and price "0.00" — no
// aggregateRating anywhere (rule 5: no fabricated ratings). Grant hours/RAM
// are interpolated from lib/pricing.ts so this can't drift from the /free
// page's own copy or the operator-configured default.
const OFFERS = [
  // "while awake", not "per played hour": the meter bills every running tick,
  // including the idle wait after the last player leaves.
  { "@type": "Offer", name: "Metered (pay while awake)", price: "0.012", priceCurrency: "USD", description: "$0.012 per active GB-hour; sleeping servers cost nothing." },
  { "@type": "Offer", name: "Flat (always-on)", price: "3.00", priceCurrency: "USD", description: "$3 per GB of RAM per month, always-on." },
  { "@type": "Offer", name: "Free (limited servers per region)", price: "0.00", priceCurrency: "USD", description: `${FREE_GRANT_HOURS} active hours/month, ${FREE_RAM_GB} GB RAM, one server per account. Limited free servers per region; join the waitlist when full.` },
].filter((o) => !(FREE_PLAN_ENDED && o.price === "0.00"));

export function landingJsonLd() {
  return {
    "@context": "https://schema.org",
    "@graph": [
      organization,
      {
        "@type": "WebSite",
        "@id": `${SITE}/#website`,
        name: "TrueTick",
        url: SITE,
        publisher: { "@id": ORG_ID },
      },
      {
        "@type": "Service",
        name: "TrueTick Minecraft hosting",
        serviceType: "Minecraft server hosting",
        provider: { "@id": ORG_ID },
        url: SITE,
        description: "Metered Minecraft hosting with guaranteed, never-oversold CPU per active server and live TPS/MSPT metrics on Paper, Purpur, Forge and NeoForge, plus Vanilla and Fabric from Minecraft 1.20.3.",
        offers: OFFERS,
      },
    ],
  };
}

// Free tier Offer — a distinct Service node (not merged into OFFERS above)
// because it's bounded by region/slots, not just USD/unit like metered/flat.
// price 0, bounded description (20h/2GB, regions live on-page) — no fabricated rating/uptime
// (rule 5). Backs the /free landing page.
export function freeJsonLd() {
  return {
    "@context": "https://schema.org",
    "@graph": [
      organization,
      {
        "@type": "Service",
        name: "TrueTick free Minecraft hosting",
        serviceType: "Minecraft server hosting",
        provider: { "@id": ORG_ID },
        url: `${SITE}/free`,
        description: `Free Minecraft hosting: ${FREE_GRANT_HOURS} active hours a month on a ${FREE_RAM_GB} GB server. Limited servers per region, shown live; join the waitlist when full.`,
        offers: [
          { "@type": "Offer", name: "Free (limited servers per region)", price: "0.00", priceCurrency: "USD", description: `${FREE_GRANT_HOURS} active hours/month, ${FREE_RAM_GB} GB RAM, one server per account. Limited free servers per region; join the waitlist when full.` },
        ],
      },
    ],
  };
}

export function pricingJsonLd() {
  return {
    "@context": "https://schema.org",
    "@graph": [
      organization,
      {
        "@type": "Service",
        name: "TrueTick Minecraft hosting",
        serviceType: "Minecraft server hosting",
        provider: { "@id": ORG_ID },
        url: `${SITE}/pricing`,
        description: "Metered ($0.012/active GB-hour) or flat ($3/GB-month, always-on) Minecraft hosting with guaranteed, never-oversold CPU.",
        offers: OFFERS,
      },
    ],
  };
}

// FAQPage from the shared FAQ list. Note: Google restricts FAQ rich results to
// authoritative gov/health sites, so don't expect a rich snippet — this is for
// entity understanding and LLM/AI-answer consumption, both of which are cheap wins.
export function faqJsonLd(items: FaqItem[]) {
  return {
    "@context": "https://schema.org",
    "@type": "FAQPage",
    mainEntity: items.map(it => ({
      "@type": "Question",
      name: it.q,
      acceptedAnswer: { "@type": "Answer", text: it.a },
    })),
  };
}

// BlogPosting (Article) + BreadcrumbList for a single post. Author/publisher both
// reference the Organization @id (org-authored content — honest, no invented
// personal byline; a named author is a future E-E-A-T enhancement).
export function blogPostJsonLd(post: PostMeta) {
  const url = `${SITE}/blog/${post.slug}`;
  return {
    "@context": "https://schema.org",
    "@graph": [
      {
        "@type": "BlogPosting",
        "@id": `${url}#article`,
        headline: post.title,
        description: post.description,
        datePublished: post.date,
        // Was pinned to post.date, so an edited post told crawlers it was never
        // touched while OG modifiedTime and the sitemap said otherwise.
        dateModified: post.updated ?? post.date,
        url,
        mainEntityOfPage: url,
        author: { "@id": ORG_ID },
        publisher: { "@id": ORG_ID },
        image: `${SITE}/brand/icon-512.png`,
      },
      {
        "@type": "BreadcrumbList",
        itemListElement: [
          { "@type": "ListItem", position: 1, name: "Home", item: SITE },
          { "@type": "ListItem", position: 2, name: "Blog", item: `${SITE}/blog` },
          { "@type": "ListItem", position: 3, name: post.title, item: url },
        ],
      },
    ],
  };
}

export function comparePageJsonLd(doc: DocMeta) {
  const url = `${SITE}/compare/${doc.slug}`;
  return {
    "@context": "https://schema.org",
    "@graph": [
      {
        "@type": "Article",
        "@id": `${url}#article`,
        headline: doc.title,
        description: doc.description,
        datePublished: doc.date,
        dateModified: doc.updated ?? doc.date,
        url,
        mainEntityOfPage: url,
        author: { "@id": ORG_ID },
        publisher: { "@id": ORG_ID },
      },
      {
        "@type": "BreadcrumbList",
        itemListElement: [
          { "@type": "ListItem", position: 1, name: "Home", item: SITE },
          { "@type": "ListItem", position: 2, name: "Compare", item: `${SITE}/compare` },
          { "@type": "ListItem", position: 3, name: doc.title, item: url },
        ],
      },
    ],
  };
}

export function guideJsonLd(doc: DocMeta) {
  const url = `${SITE}/guides/${doc.slug}`;
  return {
    "@context": "https://schema.org",
    "@graph": [
      // Google stopped showing HowTo rich results in 2023, and HowTo carries no
      // dates — so the guides had no machine-readable freshness at all while
      // their titles say "2026". The Article node supplies dates and authorship;
      // HowTo stays because its steps are still read by other consumers.
      {
        "@type": "Article",
        "@id": `${url}#article`,
        headline: doc.title,
        description: doc.description,
        datePublished: doc.date,
        dateModified: doc.updated ?? doc.date,
        url,
        mainEntityOfPage: url,
        author: { "@id": ORG_ID },
        publisher: { "@id": ORG_ID },
      },
      {
        "@type": "HowTo",
        "@id": `${url}#howto`,
        name: doc.title,
        description: doc.description,
        ...(doc.steps?.length
          ? { step: doc.steps.map((s, i) => ({ "@type": "HowToStep", position: i + 1, text: s })) }
          : {}),
      },
      {
        "@type": "BreadcrumbList",
        itemListElement: [
          { "@type": "ListItem", position: 1, name: "Home", item: SITE },
          { "@type": "ListItem", position: 2, name: "Guides", item: `${SITE}/guides` },
          { "@type": "ListItem", position: 3, name: doc.title, item: url },
        ],
      },
    ],
  };
}

// Help Center article (/help/<slug>) — Article + BreadcrumbList, same shape as
// comparePageJsonLd above. The only article route that shipped without
// structured data (Task 2 review finding); every other collection has one.
export function helpArticleJsonLd(doc: DocMeta) {
  const url = `${SITE}/help/${doc.slug}`;
  return {
    "@context": "https://schema.org",
    "@graph": [
      {
        "@type": "Article",
        "@id": `${url}#article`,
        headline: doc.title,
        description: doc.description,
        datePublished: doc.date,
        dateModified: doc.updated ?? doc.date,
        url,
        mainEntityOfPage: url,
        author: { "@id": ORG_ID },
        publisher: { "@id": ORG_ID },
      },
      {
        "@type": "BreadcrumbList",
        itemListElement: [
          { "@type": "ListItem", position: 1, name: "Home", item: SITE },
          { "@type": "ListItem", position: 2, name: "Help", item: `${SITE}/help` },
          { "@type": "ListItem", position: 3, name: doc.title, item: url },
        ],
      },
    ],
  };
}

export function devPageJsonLd() {
  return {
    "@context": "https://schema.org",
    "@graph": [
      organization,
      {
        "@type": "WebPage",
        "@id": `${SITE}/developers#page`,
        url: `${SITE}/developers`,
        name: "TrueTick for developers — Minecraft server API, SDK, CLI & MCP",
        description: "Minecraft hosting you can script: REST API, TypeScript SDK, CLI with a live plugin dev loop, and an MCP server.",
        publisher: { "@id": ORG_ID },
      },
    ],
  };
}

// Cost calculator page — a plain WebPage, not a Service/Offer (that's
// /pricing's angle) and no ratings (rule 5). The page's own content (the
// Calculator widget + worked scenarios) carries the numbers.
export function costCalcJsonLd() {
  return {
    "@context": "https://schema.org",
    "@graph": [
      organization,
      {
        "@type": "WebPage",
        "@id": `${SITE}/minecraft-server-cost#page`,
        url: `${SITE}/minecraft-server-cost`,
        name: "How much does a Minecraft server cost?",
        description: "Work out what a Minecraft server costs you: metered per active GB-hour vs flat monthly, with worked scenarios.",
        publisher: { "@id": ORG_ID },
      },
    ],
  };
}

export function modpackJsonLd(pack: PackMeta) {
  const url = `${SITE}/modpacks/${pack.slug}`;
  return {
    "@context": "https://schema.org",
    "@graph": [
      {
        "@type": "WebPage",
        "@id": `${url}#page`,
        url,
        name: `${pack.title} Server Hosting`,
        description: pack.metaSummary,
        publisher: { "@id": ORG_ID },
      },
      {
        "@type": "Service",
        name: `${pack.title} server hosting`,
        serviceType: "Minecraft modpack server hosting",
        provider: { "@id": ORG_ID },
        url,
        description: pack.metaSummary,
        // Metered + flat only. The free tier's 2 GB can't run a 4 GB+ modpack, so
        // advertising a $0 offer on a modpack page would be dishonest (rule 5).
        offers: OFFERS.filter(o => o.price !== "0.00"),
      },
      {
        "@type": "BreadcrumbList",
        itemListElement: [
          { "@type": "ListItem", position: 1, name: "Home", item: SITE },
          { "@type": "ListItem", position: 2, name: "Modpacks", item: `${SITE}/modpacks` },
          { "@type": "ListItem", position: 3, name: pack.title, item: url },
        ],
      },
    ],
  };
}

/**
 * /benchmarks/cpu-oversell — Dataset + WebPage + Breadcrumb.
 *
 * Dataset (а не Article) потому, что у страницы есть измеренный набор данных с
 * происхождением и постоянной ссылкой на сырой JSON: цитирующему нужен файл.
 * Все числа приходят из benchRun — ни одного литерала здесь (иначе схема
 * разъедется с таблицей на самой странице при следующем перезамере).
 */
export function benchmarkJsonLd() {
  const url = `${SITE}/benchmarks/cpu-oversell`;
  const m = benchRun.manifest;
  return {
    "@context": "https://schema.org",
    "@graph": [
      organization,
      {
        "@type": "WebPage",
        "@id": `${url}#page`,
        url,
        name: "What overselling one CPU costs a Minecraft server — a measurement",
        publisher: { "@id": ORG_ID },
      },
      {
        "@type": "Dataset",
        "@id": `${url}#dataset`,
        name: "Minecraft server tick cost under a 3:1 CPU oversell",
        description:
          `MSPT and TPS for Paper ${m.mcVersion} servers pinned to a single logical CPU: one server alone versus three sharing that same thread, under an identical ${m.load.count}-entity load.`,
        url,
        creator: { "@id": ORG_ID },
        dateCreated: m.capturedAt,
        license: "https://creativecommons.org/licenses/by/4.0/",
        measurementTechnique: "RCON tick sampling of containerised Minecraft servers pinned with cpuset",
        variableMeasured: ["MSPT", "TPS"],
        distribution: [
          {
            "@type": "DataDownload",
            encodingFormat: "application/json",
            contentUrl: `${url}/data.json`,
          },
        ],
      },
      {
        "@type": "BreadcrumbList",
        itemListElement: [
          { "@type": "ListItem", position: 1, name: "Home", item: SITE },
          { "@type": "ListItem", position: 2, name: "Benchmarks", item: `${SITE}/benchmarks` },
          { "@type": "ListItem", position: 3, name: "CPU oversell", item: url },
        ],
      },
    ],
  };
}

/**
 * CollectionPage + ItemList + BreadcrumbList for a hub (/blog, /compare,
 * /guides, /modpacks, /benchmarks). Measured 2026-08-12: every hub shipped with
 * ZERO JSON-LD, so the pages meant to rank for the category term and to pass
 * weight down into their collection were structurally anonymous.
 *
 * ItemList carries only names and URLs already rendered on the page — no counts,
 * ratings or dates we don't hold.
 */
export function collectionJsonLd(opts: {
  path: string;
  name: string;
  description: string;
  items: { href: string; title: string }[];
}) {
  const url = `${SITE}${opts.path}`;
  return {
    "@context": "https://schema.org",
    "@graph": [
      organization,
      {
        "@type": "CollectionPage",
        "@id": `${url}#page`,
        url,
        name: opts.name,
        description: opts.description,
        publisher: { "@id": ORG_ID },
        mainEntity: {
          "@type": "ItemList",
          numberOfItems: opts.items.length,
          itemListElement: opts.items.map((it, i) => ({
            "@type": "ListItem",
            position: i + 1,
            name: it.title,
            url: `${SITE}${it.href}`,
          })),
        },
      },
      {
        "@type": "BreadcrumbList",
        itemListElement: [
          { "@type": "ListItem", position: 1, name: "Home", item: SITE },
          { "@type": "ListItem", position: 2, name: opts.name, item: url },
        ],
      },
    ],
  };
}

/**
 * Per-core hosting page (/minecraft-server-hosting/<core>) — Article + Service +
 * BreadcrumbList. Service reuses the shared OFFERS so the price nodes cannot
 * drift from /pricing, and carries no aggregateRating (rule 5).
 */
export function corePageJsonLd(page: { slug: string; name: string; metaTitle: string; description: string; updated: string }) {
  const url = `${SITE}/minecraft-server-hosting/${page.slug}`;
  return {
    "@context": "https://schema.org",
    "@graph": [
      organization,
      {
        "@type": "Article",
        "@id": `${url}#article`,
        headline: `${page.name} server hosting`,
        description: page.description,
        datePublished: page.updated,
        dateModified: page.updated,
        mainEntityOfPage: url,
        author: { "@id": ORG_ID },
        publisher: { "@id": ORG_ID },
      },
      {
        "@type": "Service",
        "@id": `${url}#service`,
        name: `${page.name} Minecraft server hosting`,
        description: page.description,
        provider: { "@id": ORG_ID },
        areaServed: "Worldwide",
        offers: OFFERS,
      },
      {
        "@type": "BreadcrumbList",
        itemListElement: [
          { "@type": "ListItem", position: 1, name: "Home", item: SITE },
          { "@type": "ListItem", position: 2, name: "Server software", item: `${SITE}/minecraft-server-hosting/${page.slug}` },
          { "@type": "ListItem", position: 3, name: `${page.name} server hosting`, item: url },
        ],
      },
    ],
  };
}

// /tickwait — the open-source CPU-wait plugin (ADR-0105). A free
// SoftwareApplication with no ratings or download counts (rule 5): the page
// carries its own calibration numbers.
export function tickwaitJsonLd(version: string) {
  const url = `${SITE}/tickwait`;
  return {
    "@context": "https://schema.org",
    "@graph": [
      organization,
      {
        "@type": "SoftwareApplication",
        "@id": `${url}#app`,
        name: "TickWait",
        url,
        softwareVersion: version,
        applicationCategory: "DeveloperApplication",
        operatingSystem: "Linux",
        description:
          "A Minecraft server plugin for Paper, Spigot and Purpur that measures how long the main thread waits for a CPU core and splits the waiting by cause.",
        license: "https://opensource.org/licenses/MIT",
        isAccessibleForFree: true,
        offers: { "@type": "Offer", price: "0", priceCurrency: "USD" },
        publisher: { "@id": ORG_ID },
      },
    ],
  };
}
