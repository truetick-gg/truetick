import { listDocs, getDoc } from "@/lib/content";
import { renderDocCard, OG_SIZE, OG_CONTENT_TYPE } from "@/lib/og-card";

export const alt = "TrueTick comparison";
export const size = OG_SIZE;
export const contentType = OG_CONTENT_TYPE;

export function generateStaticParams() {
  return listDocs("compare").map(d => ({ slug: d.slug }));
}

export default async function Image({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const doc = getDoc("compare", slug);
  return renderDocCard({
    eyebrow: "compare",
    title: doc?.title ?? "Compare Minecraft hosts",
    footer: "numbers you can check · truetick.gg",
  });
}
