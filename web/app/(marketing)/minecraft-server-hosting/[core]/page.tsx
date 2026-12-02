import type { Metadata } from "next";
import Link from "next/link";
import { notFound } from "next/navigation";
import { listCorePages, getCorePage } from "@/lib/cores";
import { corePageJsonLd, faqJsonLd, ldJson } from "@/lib/jsonld";
import { Faq } from "@/components/landing/Faq";
import { og } from "@/lib/og";
import { FREE_PLAN_ENDED } from "@/lib/pricing";

export function generateStaticParams() {
  return listCorePages().map(c => ({ core: c.slug }));
}

export async function generateMetadata({ params }: { params: Promise<{ core: string }> }): Promise<Metadata> {
  const { core } = await params;
  const page = getCorePage(core);
  if (!page) return {};
  return {
    title: page.metaTitle,
    description: page.description,
    alternates: { canonical: `/minecraft-server-hosting/${page.slug}` },
    openGraph: og({
      title: page.metaTitle,
      description: page.description,
      url: `/minecraft-server-hosting/${page.slug}`,
      type: "article",
      modifiedTime: page.updated,
    }),
  };
}

/**
 * /minecraft-server-hosting/<core> — phase-0 demand probe for the "<core> server
 * hosting" query class (2026-08-12 review: the site had no page for it at all).
 *
 * Only Paper ships today, on purpose — see the comment in lib/cores.ts. The route
 * exists rather than a one-off static page so the cluster can grow without a URL
 * migration if GSC says the class is worth writing.
 */
export default async function CorePage({ params }: { params: Promise<{ core: string }> }) {
  const { core } = await params;
  const page = getCorePage(core);
  if (!page) notFound();

  return (
    <main className="wrap doc-wrap">
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(corePageJsonLd(page)) }} />
      {/* FAQPage from the SAME list the accordion renders — cannot drift. */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(faqJsonLd(page.faq)) }} />

      <p className="mono doc-breadcrumb">
        <Link href="/guides">← Guides</Link> · Updated {page.updated}
      </p>
      <h1 className="section-title doc-title">{page.name} server hosting</h1>
      <p className="doc-sub">{page.tagline}</p>

      <div className="blog-prose">
        {page.sections.map(s => (
          <section key={s.h}>
            <h2>{s.h}</h2>
            {s.body.map((p, i) => <p key={i}>{p}</p>)}
          </section>
        ))}

        <h2>Where the claims on this page come from</h2>
        <p>
          The tuning is listed file by file in{" "}
          <Link href="/guides/pre-tuned-server-configs">what we change on every server and why</Link>.
          The heap-versus-container problem, and the exit code it produces, is written up in{" "}
          <Link href="/guides/minecraft-server-out-of-memory">why a Minecraft server runs out of memory</Link>.
          The oversell comparison is a published run with its raw data:{" "}
          <Link href="/benchmarks/cpu-oversell">what a 3:1 CPU oversell costs a Minecraft server</Link>.
          The fleet&apos;s current state is on <Link href="/status">the live status page</Link>.
        </p>
      </div>

      <h2 className="section-title" style={{ fontSize: 30, margin: "36px 0 18px" }}>Questions</h2>
      <Faq items={page.faq} />

      <div className="doc-related">
        <h2>Keep going</h2>
        <ul>
          <li><Link href="/pricing">What it costs</Link></li>
          <li><Link href="/minecraft-server-cost">Price your own hours</Link></li>
          <li><Link href="/guides/how-to-make-a-minecraft-server">How to make a Minecraft server</Link></li>
          <li><Link href="/compare">How we compare to other hosts</Link></li>
          <li><Link href="/modpacks">Running a modpack instead</Link></li>
        </ul>
      </div>

      <div className="hero-cta" style={{ marginTop: 28 }}>
        <Link href="/signup" className="btn btn-primary btn-lg">Create a {page.name} server</Link>
        {FREE_PLAN_ENDED ? <Link href="/pricing" className="btn btn-lg">See the prices</Link> : <Link href="/free" className="btn btn-lg">Try the free tier</Link>}
      </div>
    </main>
  );
}
