import Link from "next/link";
import type { Metadata } from "next";
import { notFound, permanentRedirect } from "next/navigation";
import { listModpacks, getModpack, isRetiredModpack, modpacksFetchedAt, LOADER_LABEL, SUPPORTED_LOADERS, runnableLoaders, packMetaDescription, relatedModpacks } from "@/lib/modpacks";
import { modpackJsonLd, ldJson } from "@/lib/jsonld";
import { computeBill, RATE_PER_GB_HR, FLAT_PER_GB_MO } from "@/lib/pricing";

// The gate in scripts/gen-modpack-data.mjs only admits packs whose loaders
// intersect SUPPORTED_LOADERS (what we actually run), so this always finds a
// match — no fallback label needed.

export function generateStaticParams() {
  return listModpacks().map(p => ({ slug: p.slug }));
}

export async function generateMetadata({ params }: { params: Promise<{ slug: string }> }): Promise<Metadata> {
  const { slug } = await params;
  const pack = getModpack(slug);
  if (!pack) return {};
  // Title template appends "— TrueTick"; keep the brand out of the page title
  // itself so it isn't doubled ("… on TrueTick — TrueTick").
  //
  // The "— auto-install from Modrinth" suffix used to live here and cost 39
  // characters on all 30 pages, pushing measured titles to 59/75/98 (min/median/
  // max) so the SERP cut the pack NAME — the one term people actually search.
  // It survives in the H1 and body, where there is room for it.
  const title = `${pack.title} Server Hosting`;
  const description = packMetaDescription(pack);
  return {
    title,
    description,
    alternates: { canonical: `/modpacks/${pack.slug}` },
    // No `images` key here on purpose: the sibling opengraph-image.tsx supplies a
    // per-pack titled card, and declaring images would discard it (see lib/og.ts).
    openGraph: { title, description, url: `/modpacks/${pack.slug}`, type: "website" },
  };
}

export default async function PackPage({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const pack = getModpack(slug);
  if (!pack) {
    // An indexed pack URL that fell out of the dataset: send it to the hub, not a 404.
    if (isRetiredModpack(slug)) permanentRedirect("/modpacks");
    notFound();
  }
  const createHref = `/dashboard/servers/new?modpack=${pack.slug}&platform=modrinth`;

  const primaryLoader = pack.loaders.find(l => SUPPORTED_LOADERS.includes(l)) ?? pack.loaders[0];
  const loaderLabel = LOADER_LABEL[primaryLoader] ?? primaryLoader;
  const downloads = new Intl.NumberFormat("en").format(pack.downloads);
  const checked = modpacksFetchedAt().slice(0, 10);
  const related = relatedModpacks(pack);

  const steps = [
    { n: "1", h: "Create a server", p: "Pick at least 4 GB RAM. Modded needs more headroom than vanilla." },
    { n: "2", h: "Choose Modpack mode", p: "In the create form, switch from Vanilla/Paper to Modpack." },
    { n: "3", h: `Search "${pack.title}"`, p: "Find it in the modpack picker and select it." },
    { n: "4", h: "Automatic install", p: `TrueTick installs ${pack.title}'s ${loaderLabel} loader and mod files from its Modrinth manifest automatically. Pre-install runs in setup mode and is not metered.` },
  ];

  return (
    <main className="wrap doc-wrap">
      {/* SEO: WebPage + BreadcrumbList structured data */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(modpackJsonLd(pack)) }} />

      <p className="mono doc-breadcrumb">
        <Link href="/modpacks">← Modpacks</Link> · Data from{" "}
        <a href={pack.modrinthUrl} target="_blank" rel="noopener noreferrer">Modrinth</a>, checked {checked}
      </p>
      <h1 className="section-title doc-title">{pack.title} Server Hosting</h1>

      <table className="doc-table">
        <tbody>
          <tr><th>Loaders</th><td>{runnableLoaders(pack.loaders).map(l => LOADER_LABEL[l]).join(", ")}</td></tr>
          <tr><th>Game versions</th><td>{pack.gameVersions.join(", ")}</td></tr>
          <tr><th>Downloads</th><td>{downloads} on Modrinth</td></tr>
          <tr><th>Updated</th><td>{pack.updated.slice(0, 10)}</td></tr>
          <tr><th>Categories</th><td>{pack.categories.length ? pack.categories.join(", ") : "—"}</td></tr>
          <tr><th>Modrinth page</th><td><a href={pack.modrinthUrl} target="_blank" rel="noopener noreferrer">{pack.modrinthUrl} ↗</a></td></tr>
        </tbody>
      </table>

      <div className="block-2" style={{ padding: 20, margin: "26px 0" }}>
        <p style={{ margin: 0 }}>{pack.bodyExcerpt}</p>
      </div>

      <h2 className="section-title" style={{ fontSize: 30, margin: "36px 0 18px" }}>Run {pack.title} on TrueTick</h2>
      <div className="mig-steps">
        {steps.map(s => (
          <div className="mig-step" key={s.n}>
            <span className="n">{s.n}</span>
            <div>
              <h3>{s.h}</h3>
              <p>{s.p}</p>
            </div>
          </div>
        ))}
      </div>

      <p className="section-sub" style={{ marginTop: 32 }}>
        Modded servers on TrueTick start at 4 GB RAM. Heavier kitchen-sink packs typically run best at 8–16 GB.
        There&apos;s no exact number we can promise for every world, so start where your budget fits and watch the tick. TPS and MSPT are live in the dashboard on Forge and NeoForge packs, and on Fabric packs from Minecraft 1.20.3. On Fabric packs we count the world&apos;s own tick counter, so the rate you see is the one the world delivered. Older Fabric packs have no tick command at all, and the panel says so. You can resize from the panel yourself (up to 16 GB; 24 or 32 GB on request).
        Metered billing means a test run costs cents: $0.012 per active GB-hour, and a sleeping server costs nothing.
      </p>
      {/* What a pack actually costs here, computed from the same rates the
          calculator and the billing copy use (lib/pricing.ts) — never typed in.
          This is the one thing on the page a Modrinth listing cannot tell you,
          and it was the missing "why read this instead of Modrinth". The RAM
          column is NOT a per-pack recommendation: we have not measured this pack,
          and inventing "8 GB recommended" for 30 packs would be exactly the kind
          of plausible number this project refuses to print. */}
      <h2 className="section-title" style={{ fontSize: 30, margin: "36px 0 8px" }}>What it costs to run</h2>
      <p className="doc-sub" style={{ margin: "0 0 14px" }}>
        Metered is ${RATE_PER_GB_HR.toFixed(3)} per active GB-hour; flat is ${FLAT_PER_GB_MO.toFixed(2)} per GB
        per month. Pick the row matching the RAM you plan to give it and how many hours a day it&apos;s awake.
      </p>
      <table className="doc-table">
        <thead>
          <tr><th>RAM</th><th>Hours/day</th><th>Metered</th><th>Flat 24/7</th></tr>
        </thead>
        <tbody>
          {[4, 8].flatMap(ram => [2, 4, 8].map(hrs => {
            const b = computeBill(ram, hrs);
            return (
              <tr key={`${ram}-${hrs}`}>
                <td>{ram} GB</td>
                <td>{hrs} h</td>
                <td>${b.metered.toFixed(2)}/mo</td>
                <td>${b.flat.toFixed(2)}/mo</td>
              </tr>
            );
          }))}
        </tbody>
      </table>
      <p style={{ marginTop: 10 }}>
        <Link href="/minecraft-server-cost" className="link">Run your own numbers in the calculator →</Link>
        {" · "}
        <Link href="/pricing" className="link">Full pricing →</Link>
      </p>

      {related.length > 0 && (
        <>
          <h2 className="section-title" style={{ fontSize: 30, margin: "36px 0 8px" }}>Similar packs</h2>
          {/* Do NOT claim an ordering here. This said "most-downloaded first",
              which was true of the first draft and became false the moment
              relatedModpacks switched to a rotation so the tail stops starving —
              a false statement about our own behaviour, caught by opening the
              page on DEV rather than by reading the diff. */}
          <p className="doc-sub" style={{ margin: "0 0 14px" }}>
            Other packs in the same categories on Modrinth.
          </p>
          <ul className="pack-related">
            {related.map(r => (
              <li key={r.slug}>
                <Link href={`/modpacks/${r.slug}`}>{r.title}</Link>{" "}
                <span className="mono">{runnableLoaders(r.loaders).map(l => LOADER_LABEL[l]).join("/")}</span>
              </li>
            ))}
          </ul>
        </>
      )}

      <p style={{ marginTop: 24 }}>
        New to this? <Link href="/guides/how-to-make-a-minecraft-server" className="link">How to make a Minecraft server</Link>{" "}
        covers the choices before the pack, and the guide to{" "}
        <Link href="/guides/pre-tuned-server-configs" className="link">the configs we ship on every server</Link>{" "}
        explains what is already tuned for you.
      </p>

      <div className="hero-cta" style={{ marginTop: 28 }}>
        {/* nofollow: the target lives under /dashboard/, which robots.ts disallows. The link is
            for humans; following it only buys Googlebot one blocked URL per pack. */}
        <Link href={createHref} rel="nofollow" className="btn btn-primary btn-lg">
          Create a server with {pack.title}
        </Link>
        {/* Carries the pack through signup — it used to land on /dashboard. */}
        <Link href={`/signup?next=${encodeURIComponent(createHref)}`} rel="nofollow" className="btn btn-lg">Sign up</Link>
      </div>
    </main>
  );
}
