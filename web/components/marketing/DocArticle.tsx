import type { ReactNode } from "react";
import type { TocEntry } from "@/lib/toc";
import { RelatedLinks } from "@/components/RelatedLinks";

// Shared article shell for blog/guides/compare. JSON-LD, metadata and all copy
// stay in the route files and arrive via props untouched.
export function DocArticle({ breadcrumb, title, html, toc, compareTable, cta, related }: {
  breadcrumb: ReactNode;
  title: string;
  html: string;
  toc?: TocEntry[];
  compareTable?: boolean;
  cta: ReactNode;
  related?: string[];
}) {
  return (
    <main className="wrap doc-wrap">
      <p className="mono doc-breadcrumb">{breadcrumb}</p>
      <h1 className="section-title doc-title">{title}</h1>
      {toc && toc.length >= 4 && (
        <nav className="doc-toc" aria-label="On this page">
          <span className="doc-toc-title">On this page</span>
          <ul>{toc.map(t => <li key={t.id}><a href={`#${t.id}`}>{t.text}</a></li>)}</ul>
        </nav>
      )}
      {/* Static markdown authored in-repo (web/content) — not user input. */}
      <div className={"blog-prose" + (compareTable ? " prose-compare" : "")} dangerouslySetInnerHTML={{ __html: html }} />
      <div className="doc-cta block-2">
        <span className="grass-cube" style={{ ["--s" as never]: "28px" }} />
        <div>{cta}</div>
      </div>
      <RelatedLinks slugs={related} />
    </main>
  );
}
