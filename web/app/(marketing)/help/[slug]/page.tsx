import Link from "next/link";
import type { Metadata } from "next";
import { notFound } from "next/navigation";
import { listDocs, getDoc } from "@/lib/content";
import { helpArticleJsonLd, ldJson } from "@/lib/jsonld";
import { DocArticle } from "@/components/marketing/DocArticle";

export function generateStaticParams() {
  return listDocs("help").map(d => ({ slug: d.slug }));
}

export async function generateMetadata({ params }: { params: Promise<{ slug: string }> }): Promise<Metadata> {
  const { slug } = await params;
  const doc = getDoc("help", slug);
  if (!doc) return {};
  const seoTitle = doc.metaTitle ?? doc.title;
  return {
    title: seoTitle,
    description: doc.description,
    alternates: { canonical: `/help/${doc.slug}` },
    openGraph: { title: seoTitle, description: doc.description, type: "article", url: `/help/${doc.slug}`, publishedTime: doc.date, modifiedTime: doc.updated ?? doc.date },
  };
}

export default async function HelpArticle({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const doc = getDoc("help", slug);
  if (!doc) notFound();
  return (
    <>
      {/* SEO: Article + BreadcrumbList structured data, matching the other three collections */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(helpArticleJsonLd(doc)) }} />
      <DocArticle
        breadcrumb={<><Link href="/help">← Help</Link> · updated {(doc.updated ?? doc.date).slice(0, 10)}</>}
        title={doc.title}
        html={doc.html}
        toc={doc.toc}
        related={doc.related}
        cta={
          // The panel path is the durable instruction — screenshots rot, this does not.
          // Wrapped in its own element so the path text isn't merged with the
          // "In the panel:" prefix into one text node (getByText matches per-node).
          <p style={{ margin: 0 }} className="mono">In the panel: <strong>{doc.panelPath}</strong></p>
        }
      />
    </>
  );
}
