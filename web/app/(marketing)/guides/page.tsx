import { listDocs } from "@/lib/content";
import { DocIndex } from "@/components/marketing/DocIndex";
import { collectionJsonLd, ldJson } from "@/lib/jsonld";
import { og } from "@/lib/og";

export const metadata = {
  title: "Guides",
  description: "Plain-English guides for running a Minecraft server: first setup, choosing server software, RAM by player count, server networks and the configs we ship.",
  alternates: { canonical: "/guides" },
  openGraph: og({
    title: "TrueTick guides — run a Minecraft server",
    description: "Plain-English guides for running a Minecraft server: first setup, choosing server software, RAM by player count, server networks and the configs we ship.",
    url: "/guides",
    type: "website",
  }),
};

export default function GuidesIndex() {
  const items = listDocs("guides").map(d => ({ href: `/guides/${d.slug}`, title: d.title, description: d.description }));
  return (
    <>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(collectionJsonLd({
        path: "/guides",
        name: "Guides",
        description: "Guides for running a Minecraft server.",
        items,
      })) }} />
      <DocIndex
        title="Guides"
        sub="Plain-English guides for running a Minecraft server."
        items={items}
        intro={
          <>
            <p>
              Start with <a href="/guides/how-to-make-a-minecraft-server">how to make a Minecraft
              server</a> if you have not run one before — it covers the choice between hosting it on
              your own PC and paying someone else to, which server software to pick, and how much
              RAM a given player count actually needs. The rest of the guides go deeper on things
              that bite people later: linking several servers into one network behind a proxy, and
              the config changes we apply to every new server.
            </p>
            <p>
              Every guide here is written against servers we actually run, so the commands, file
              paths and error messages are the ones you will really see. Where a step only applies
              to certain server software or certain Minecraft versions, the guide says which —
              tick metrics, for one, do not exist on Vanilla and Fabric below Minecraft 1.20.3, and
              a guide that pretended otherwise would waste your evening.
            </p>
          </>
        }
        related={[
          { href: "/minecraft-server-hosting/paper", label: "Paper server hosting" },
          { href: "/compare", label: "Compare hosts" },
          { href: "/modpacks", label: "Modpack hosting" },
          { href: "/benchmarks", label: "Benchmarks — our measurements" },
          { href: "/minecraft-server-cost", label: "Cost calculator" },
          { href: "/blog", label: "Blog" },
        ]}
      />
    </>
  );
}
