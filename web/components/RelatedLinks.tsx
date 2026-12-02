import Link from "next/link";
import { getDoc, type Collection } from "@/lib/content";

const LABEL: Record<Collection, string> = { blog: "Blog", compare: "Compare", guides: "Guide", help: "Help" };

// Resolve each related slug across collections; renders nothing without valid targets.
export function RelatedLinks({ slugs }: { slugs?: string[] }) {
  if (!slugs?.length) return null;
  const cols: Collection[] = ["blog", "compare", "guides", "help"];
  const items = slugs
    .map(s => {
      for (const c of cols) { const d = getDoc(c, s); if (d) return { href: `/${c}/${d.slug}`, title: d.title, label: LABEL[c] }; }
      return null;
    })
    .filter(Boolean) as { href: string; title: string; label: string }[];
  if (!items.length) return null;
  return (
    <nav className="doc-related" aria-label="Related">
      <h2>Keep reading</h2>
      <ul>
        {items.map(it => (
          <li key={it.href}>
            <Link href={it.href}><span className="col">{it.label}</span>{it.title} →</Link>
          </li>
        ))}
      </ul>
    </nav>
  );
}
