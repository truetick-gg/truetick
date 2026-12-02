import Link from "next/link";
import type { Metadata } from "next";
import { notFound } from "next/navigation";
import { listDocs, getDoc } from "@/lib/content";
import { guideJsonLd, ldJson } from "@/lib/jsonld";
import { DocArticle } from "@/components/marketing/DocArticle";

export function generateStaticParams() {
  return listDocs("guides").map(d => ({ slug: d.slug }));
}

export async function generateMetadata({ params }: { params: Promise<{ slug: string }> }): Promise<Metadata> {
  const { slug } = await params;
  const doc = getDoc("guides", slug);
  if (!doc) return {};
  // Short SERP title, same mechanism compare/[slug] already uses: guide H1s are
  // descriptive sentences the SERP cuts (measured 2026-08-12 at 67–83 chars
  // including the "— TrueTick" template). doc.title stays the on-page H1 and the
  // HowTo headline; only the <title> shortens.
  const seoTitle = doc.metaTitle ?? doc.title;
  return {
    title: seoTitle,
    description: doc.description,
    alternates: { canonical: `/guides/${doc.slug}` },
    openGraph: { title: seoTitle, description: doc.description, type: "article", url: `/guides/${doc.slug}`, publishedTime: doc.date, modifiedTime: doc.updated ?? doc.date },
  };
}

export default async function GuidePage({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const doc = getDoc("guides", slug);
  if (!doc) notFound();
  return (
    <>
      {/* SEO: HowTo + BreadcrumbList structured data, built from the doc's steps frontmatter */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(guideJsonLd(doc)) }} />
      <DocArticle
        breadcrumb={<><Link href="/guides">← Guides</Link> · updated {(doc.updated ?? doc.date).slice(0, 10)}</>}
        title={doc.title}
        html={doc.html}
        toc={doc.toc}
        related={doc.related}
        cta={
          <p style={{ margin: 0 }}>Skip the setup: <Link href="/signup" style={{ color: "var(--grass-bright)" }}>spin up a server</Link> with guaranteed CPU and live TPS — see <Link href="/pricing" style={{ color: "var(--grass-bright)" }}>pricing</Link>.</p>
        }
      />
    </>
  );
}
