import Link from "next/link";
import type { Metadata } from "next";
import { listModpacks, LOADER_LABEL, runnableLoaders } from "@/lib/modpacks";
import { collectionJsonLd, ldJson } from "@/lib/jsonld";
import { og } from "@/lib/og";

export const metadata: Metadata = {
  title: "Minecraft Modpack Server Hosting from Modrinth",
  description: "Run popular Modrinth modpacks on TrueTick: automatic install, metered scale-to-zero or flat billing, live TPS. Pick a pack:",
  alternates: { canonical: "/modpacks" },
  openGraph: og({ title: "Minecraft modpack server hosting", description: "Auto-install popular Modrinth modpacks. Metered scale-to-zero or flat billing, live TPS.", url: "/modpacks", type: "website" }),
};

// Compact, honestly-rounded downloads figure for the index grid (the per-pack
// page shows the exact Intl.NumberFormat count — this is just a glanceable label).
function formatDownloadsShort(n: number): string {
  const short = n >= 1_000_000 ? `${(n / 1_000_000).toFixed(1)}M` : `${Math.round(n / 1000)}K`;
  return `~${short} downloads on Modrinth`;
}

export default function ModpacksIndex() {
  const packs = listModpacks();
  return (
    <main>
      {/* ldJson (not JSON.stringify) matters most here: these titles come from
          Modrinth, i.e. from outside this repo. */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(collectionJsonLd({
        path: "/modpacks",
        name: "Modpacks",
        description: "Modrinth modpacks that install automatically on a TrueTick server.",
        items: packs.map(p => ({ href: `/modpacks/${p.slug}`, title: p.title })),
      })) }} />
      <section className="sec page-hero"><div className="wrap"><div className="sec-head">
        <span className="eyebrow">Modpacks</span>
        <h1 className="section-title">Minecraft modpack server hosting</h1>
        <p className="section-sub">
          Every pack below installs automatically from its Modrinth manifest when you create the server,
          so there is nothing to upload by hand. Billing is metered ($0.012 per active GB-hour, scale-to-zero) or flat
          ($3/GB-month).
        </p>
        <p className="section-sub" style={{ marginTop: 12 }}>
          Modpacks are the heaviest thing you can put on a Minecraft server: they add entities,
          chunk generation and mod logic to the same single thread that runs the world, so the
          question that decides whether a pack plays well is how much uncontended CPU your server
          gets. That is measurable, and we{" "}
          <Link href="/benchmarks/cpu-oversell" className="link">published the measurement</Link>.
          To estimate what a pack costs to run for the hours your server is awake, use the{" "}
          <Link href="/minecraft-server-cost" className="link">cost calculator</Link>; if you have
          not run a server before, start with{" "}
          <Link href="/guides/how-to-make-a-minecraft-server" className="link">how to make a Minecraft server</Link>.
        </p>
      </div></div></section>
      <section className="sec"><div className="wrap">
        <div className="pack-grid">
          {packs.map(p => (
            <Link key={p.slug} href={`/modpacks/${p.slug}`} className="pack-card">
              {/* eslint-disable-next-line @next/next/no-img-element */}
              <img src={p.iconUrl} alt={p.title} loading="lazy" className="pack-card-icon" />
              <span className="pack-card-title">{p.title}</span>
              <span className="pack-card-badges">
                {runnableLoaders(p.loaders).map(l => <span key={l} className="chip">{LOADER_LABEL[l]}</span>)}
              </span>
              <span className="pack-card-dl mono">{formatDownloadsShort(p.downloads)}</span>
            </Link>
          ))}
        </div>
      </div></section>
    </main>
  );
}
