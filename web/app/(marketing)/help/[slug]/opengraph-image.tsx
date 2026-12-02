import { listDocs, getDoc } from "@/lib/content";
import { renderDocCard, OG_SIZE, OG_CONTENT_TYPE } from "@/lib/og-card";

export const alt = "TrueTick help";
export const size = OG_SIZE;
export const contentType = OG_CONTENT_TYPE;

export function generateStaticParams() {
  return listDocs("help").map(d => ({ slug: d.slug }));
}

export default async function Image({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const doc = getDoc("help", slug);
  return renderDocCard({
    eyebrow: "help",
    title: doc?.title ?? "Using the panel",
    footer: "truetick.gg/help",
  });
}
