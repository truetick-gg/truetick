import Link from "next/link";

export type DocIndexItem = { href: string; title: string; date?: string; description: string };

// Shared index template for the three content collections. Copy comes in via props.
//
// `intro` and `related` were added 2026-08-12: the hubs measured 186–385 words of
// visible text and were pure link lists, so they had nothing to rank for on their
// own category term and nowhere to send a reader who landed on the wrong hub.
export function DocIndex({
  title,
  sub,
  items,
  intro,
  related,
}: {
  title: string;
  sub: string;
  items: DocIndexItem[];
  intro?: React.ReactNode;
  related?: { href: string; label: string }[];
}) {
  return (
    <main className="wrap doc-wrap">
      <h1 className="section-title">{title}</h1>
      <p className="doc-sub">{sub}</p>
      {intro && <div className="doc-intro">{intro}</div>}
      <div className="doc-cards">
        {items.map(it => (
          <Link key={it.href} href={it.href} className="doc-card">
            {it.date && <span className="doc-card-date">{it.date}</span>}
            <h2 className="doc-card-title">{it.title}</h2>
            <span className="doc-card-desc">{it.description}</span>
            <span className="doc-card-more">Read →</span>
          </Link>
        ))}
      </div>
      {related && related.length > 0 && (
        <nav className="doc-related" aria-label="Related sections">
          <h2>Keep going</h2>
          <ul>
            {related.map(r => (
              <li key={r.href}><Link href={r.href}>{r.label}</Link></li>
            ))}
          </ul>
        </nav>
      )}
    </main>
  );
}
