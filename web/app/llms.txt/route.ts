import { listDocs } from "@/lib/content";
import { listPosts } from "@/lib/blog";
import { listModpacks } from "@/lib/modpacks";

// llms.txt (llmstxt.org) — a plain-text site map for LLM crawlers/answer engines.
// Generated from the same content collections as sitemap.ts so it never drifts.
// Honesty rule applies here too: factual descriptions, no superlatives.
export const dynamic = "force-static";

const SITE = "https://truetick.gg";
const DOCS = "https://docs.truetick.gg";

export async function GET() {
  const lines = [
    "# TrueTick: Minecraft server hosting with live TPS and no overselling",
    "",
    "> Minecraft hosting built around one invariant: no hidden overselling. Per-server CPU is guaranteed. The dashboard shows live TPS/MSPT plus a 24-hour tick history for tick-capable cores (Paper, Purpur, Forge, NeoForge, plus Vanilla and Fabric from Minecraft 1.20.3). On Paper, Purpur, Vanilla and Fabric from Minecraft 1.20.3 the rate is counted off the world's own tick counter rather than inferred from tick time; Forge, NeoForge and older Paper/Purpur report their own rate and we pass it through. Billing is metered ($0.012 per active GB-hour, scale-to-zero, and sleeping servers cost nothing) or flat ($3/GB-month). Public REST API, TypeScript SDK, CLI with a live plugin dev loop, and an MCP server.",
    "",
    "## Product",
    `- [Home](${SITE}/): what TrueTick is and how wake-on-join + metered billing work`,
    `- [Pricing](${SITE}/pricing): metered vs flat, price by RAM tier`,
    `- [For developers](${SITE}/developers): REST API, TypeScript SDK, CLI dev loop, MCP server`,
    `- [Live fleet status](${SITE}/status): aggregated fleet TPS, at most 15 seconds old`,
    `- [Trust & security](${SITE}/trust): where data sits, how backups and node auth work, what we never touch`,
    "",
    "## Comparisons",
    ...listDocs("compare").map(d => `- [${d.title}](${SITE}/compare/${d.slug}): ${d.description}`),
    "",
    "## Guides",
    ...listDocs("guides").map(d => `- [${d.title}](${SITE}/guides/${d.slug}): ${d.description}`),
    "",
    "## Help: using the panel",
    ...listDocs("help").map(d => `- [${d.title}](${SITE}/help/${d.slug}): ${d.description}`),
    "",
    "## Modpack hosting",
    `- [Modpacks index](${SITE}/modpacks): run popular Modrinth packs with automatic install`,
    ...listModpacks().map(p => `- [${p.title} server hosting](${SITE}/modpacks/${p.slug})`),
    "",
    "## Blog",
    ...listPosts().map(p => `- [${p.title}](${SITE}/blog/${p.slug}): ${p.description}`),
    "",
    "## Developer docs",
    `- [Docs portal](${DOCS}/): quickstart, authentication, concepts, guides`,
    `- [API reference](${DOCS}/api-reference): generated from source; public key-accessible endpoints only`,
    `- [OpenAPI spec](${DOCS}/openapi.json)`,
    "",
  ];
  return new Response(lines.join("\n"), {
    headers: { "content-type": "text/plain; charset=utf-8" },
  });
}
