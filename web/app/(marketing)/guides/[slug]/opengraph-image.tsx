import { listDocs, getDoc } from "@/lib/content";
import { renderDocCard, OG_SIZE, OG_CONTENT_TYPE } from "@/lib/og-card";

export const alt = "TrueTick guide";
export const size = OG_SIZE;
export const contentType = OG_CONTENT_TYPE;

export function generateStaticParams() {
  return listDocs("guides").map(d => ({ slug: d.slug }));
}

export default async function Image({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const doc = getDoc("guides", slug);
  return renderDocCard({
    eyebrow: "guide",
    title: doc?.title ?? "Run a Minecraft server",
    footer: "step by step · truetick.gg",
  });
}
