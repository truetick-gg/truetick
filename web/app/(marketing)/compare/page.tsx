import { listDocs } from "@/lib/content";
import { DocIndex } from "@/components/marketing/DocIndex";
import { collectionJsonLd, ldJson } from "@/lib/jsonld";
import { og } from "@/lib/og";

export const metadata = {
  title: "Compare",
  description: "Comparisons between TrueTick and other Minecraft hosts. TrueTick wrote them, so every claim about a competitor links to their own site for you to check.",
  alternates: { canonical: "/compare" },
  openGraph: og({
    title: "Compare TrueTick vs other Minecraft hosts",
    description: "Comparisons between TrueTick and other Minecraft hosts, with every competitor claim linked to its source.",
    url: "/compare",
    type: "website",
  }),
};

export default function CompareIndex() {
  const items = listDocs("compare").map(d => ({ href: `/compare/${d.slug}`, title: d.title, description: d.description }));
  return (
    <>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(collectionJsonLd({
        path: "/compare",
        name: "Compare",
        description: "Comparisons between TrueTick and other Minecraft server hosts.",
        items,
      })) }} />
      <DocIndex
        title="Compare"
        sub="How TrueTick compares with other Minecraft hosts, with sources you can check."
        items={items}
        intro={
          <>
            {/* The count is derived from the collection, never typed in, so it cannot
                drift when a page is added or removed. No claim here about what any
                competitor does or doesn't do — those live per-page, each sourced. */}
            <p>
              We wrote these {items.length} pages, and we are one of the hosts being compared. So
              each claim about a competitor links to that competitor&apos;s own pricing or docs, and
              where they do something better than us, the page says so.
            </p>
            <p>
              Two questions run through every page: <strong>whether CPU is oversold</strong> and{" "}
              <strong>how you are billed</strong>. On CPU, our admission control refuses to start a
              server when a node is full, and we published a measurement of{" "}
              <a href="/benchmarks/cpu-oversell">what a 3:1 CPU oversell costs a Minecraft server</a>.
              On billing, our metered plan charges only for the hours a server is awake. That is cheaper for some
              servers and more expensive for others; the{" "}
              <a href="/minecraft-server-cost">cost calculator</a> shows which case you are in.
            </p>
          </>
        }
        related={[
          { href: "/guides", label: "Guides: running a server" },
          { href: "/benchmarks", label: "Benchmarks" },
          { href: "/minecraft-server-cost", label: "Cost calculator" },
          { href: "/pricing", label: "Pricing" },
        ]}
      />
    </>
  );
}
