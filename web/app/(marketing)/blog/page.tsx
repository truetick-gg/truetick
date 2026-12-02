import { listPosts } from "@/lib/blog";
import { DocIndex } from "@/components/marketing/DocIndex";
import { collectionJsonLd, ldJson } from "@/lib/jsonld";
import { og } from "@/lib/og";

export const metadata = {
  title: "Blog",
  description: "Notes on Minecraft hosting from the people running it: what a tick is, what overselling does to it at prime time, and how we measure instead of asserting.",
  alternates: { canonical: "/blog" },
  openGraph: og({
    title: "TrueTick Blog — TPS, overselling, and servers that don't lie",
    description: "Notes on Minecraft hosting from the people running it: what a tick is, what overselling does to it at prime time, and how we measure instead of asserting.",
    url: "/blog",
    type: "website",
  }),
};

export default function BlogIndex() {
  const items = listPosts().map(p => ({ href: `/blog/${p.slug}`, title: p.title, date: p.date.slice(0, 10), description: p.description }));
  return (
    <>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(collectionJsonLd({
        path: "/blog",
        name: "Blog",
        description: "Notes on Minecraft hosting: TPS, overselling, and the mechanics behind them.",
        items,
      })) }} />
      <DocIndex
        title="Blog"
        sub="Notes on Minecraft hosting."
        items={items}
        intro={
          <>
            <p>
              Posts here explain the mechanics behind the things hosting pages usually just assert:
              what a tick is and why one CPU thread decides whether your server feels smooth, what
              overselling does to that thread at prime time, and what our own platform does about
              it. They are written for the person running the server, not for a search engine.
            </p>
            <p>
              When a post makes a claim about performance we try to publish the measurement next to
              it rather than the adjective — the{" "}
              <a href="/benchmarks">benchmarks section</a> holds the runs, the method, and the
              attempts that failed review. There is also an{" "}
              <a href="/blog/rss.xml">RSS feed</a> if you would rather not check back.
            </p>
          </>
        }
        related={[
          { href: "/guides", label: "Guides — run a server" },
          { href: "/benchmarks", label: "Benchmarks" },
          { href: "/compare", label: "Compare hosts" },
          { href: "/developers", label: "For developers" },
        ]}
      />
    </>
  );
}
