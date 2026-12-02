import { listPosts } from "@/lib/blog";

// Static RSS 2.0 feed for the blog. Generated from the same content collection as
// the sitemap and llms.txt so it can't drift. Advertised via a <link rel="alternate">
// in the root layout for readers/aggregators (and some AI ingest paths).
export const dynamic = "force-static";

const SITE = "https://truetick.gg";

function escapeXml(s: string): string {
  return s.replace(/[<>&'"]/g, c => ({ "<": "&lt;", ">": "&gt;", "&": "&amp;", "'": "&apos;", '"': "&quot;" }[c] as string));
}

export function GET(): Response {
  const items = listPosts()
    .map(
      p => `    <item>
      <title>${escapeXml(p.title)}</title>
      <link>${SITE}/blog/${p.slug}</link>
      <guid>${SITE}/blog/${p.slug}</guid>
      <pubDate>${new Date(p.updated ?? p.date).toUTCString()}</pubDate>
      <description>${escapeXml(p.description)}</description>
    </item>`,
    )
    .join("\n");

  const xml = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>TrueTick Blog</title>
    <link>${SITE}/blog</link>
    <description>Notes on Minecraft hosting: TPS, overselling, and running servers that don't lie.</description>
    <language>en</language>
${items}
  </channel>
</rss>`;

  return new Response(xml, {
    headers: { "Content-Type": "application/rss+xml; charset=utf-8" },
  });
}
