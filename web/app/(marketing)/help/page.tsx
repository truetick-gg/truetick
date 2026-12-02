import { listDocs } from "@/lib/content";
import { HelpIndex as HelpIndexList, type HelpIndexItem } from "@/components/marketing/HelpIndex";
import { collectionJsonLd, ldJson } from "@/lib/jsonld";
import { og } from "@/lib/og";

const DESC = "How to use the TrueTick panel: where each control lives and how to do the common jobs — import a world, install plugins, change settings, restore a backup.";

export const metadata = {
  title: "Help",
  description: DESC,
  alternates: { canonical: "/help" },
  openGraph: og({ title: "TrueTick help — using the panel", description: DESC, url: "/help", type: "website" }),
};

// Category order mirrors the rail on the server page (Operate → Backups & data
// → Configure), then account-level pages. Alphabetical would put "Account"
// first and stop matching what the reader is looking at.
const ORDER = ["Getting started", "Operate", "Backups & data", "Configure", "Account"];

export default function HelpPage() {
  const docs = listDocs("help");
  const items: HelpIndexItem[] = docs
    .map(d => ({ href: `/help/${d.slug}`, title: d.title, description: d.description, category: d.category ?? "Other" }))
    .sort((a, b) => ORDER.indexOf(a.category) - ORDER.indexOf(b.category));
  return (
    <>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(collectionJsonLd({
        path: "/help", name: "Help", description: "Using the TrueTick panel.", items,
      })) }} />
      <main className="wrap doc-wrap">
        <h1 className="section-title">Help</h1>
        <p className="doc-sub">Where things are in the panel, and how to do the common jobs.</p>
        <HelpIndexList items={items} />
      </main>
    </>
  );
}
