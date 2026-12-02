import Link from "next/link";
import type { Metadata } from "next";
import { notFound } from "next/navigation";
import { listDocs, getDoc } from "@/lib/content";
import { comparePageJsonLd, ldJson } from "@/lib/jsonld";
import { DocArticle } from "@/components/marketing/DocArticle";

export function generateStaticParams() {
  return listDocs("compare").map(d => ({ slug: d.slug }));
}

export async function generateMetadata({ params }: { params: Promise<{ slug: string }> }): Promise<Metadata> {
  const { slug } = await params;
  const doc = getDoc("compare", slug);
  if (!doc) return {};
  // Short SERP title (compare H1s are long descriptive strings that truncate in
  // search results); the descriptive doc.title stays the on-page H1 + JSON-LD headline.
  const seoTitle = doc.metaTitle ?? doc.title;
  return {
    title: seoTitle,
    description: doc.description,
    alternates: { canonical: `/compare/${doc.slug}` },
    openGraph: { title: seoTitle, description: doc.description, type: "article", url: `/compare/${doc.slug}`, publishedTime: doc.date, modifiedTime: doc.updated ?? doc.date },
  };
}

export default async function ComparePage({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const doc = getDoc("compare", slug);
  if (!doc) notFound();
  return (
    <>
      {/* SEO: Article + BreadcrumbList structured data */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(comparePageJsonLd(doc)) }} />
      <DocArticle
        breadcrumb={<><Link href="/compare">← Compare</Link> · checked {(doc.checked ?? doc.updated ?? doc.date).slice(0, 10)}</>}
        title={doc.title}
        html={doc.html}
        toc={doc.toc}
        compareTable
        related={doc.related}
        cta={
          <p style={{ margin: 0 }}>
            See the live numbers yourself: <Link href="/status" style={{ color: "var(--grass-bright)" }}>fleet status</Link>,{" "}
            <Link href="/pricing" style={{ color: "var(--grass-bright)" }}>pricing</Link>, or{" "}
            <Link href="/signup" style={{ color: "var(--grass-bright)" }}>create a server</Link>.
          </p>
        }
      />
      {(() => {
        const others = listDocs("compare").filter(d => d.slug !== slug);
        return others.length > 0 ? (
          <nav className="doc-related" aria-label="Compare other hosts">
            <div className="wrap">
              <h2>Compare TrueTick with other hosts</h2>
              <ul>
                {others.map(d => (
                  <li key={d.slug}>
                    <Link href={`/compare/${d.slug}`}><span className="col">Compare</span>{d.title} →</Link>
                  </li>
                ))}
              </ul>
            </div>
          </nav>
        ) : null;
      })()}
    </>
  );
}
