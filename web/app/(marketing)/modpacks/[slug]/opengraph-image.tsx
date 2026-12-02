import { notFound } from "next/navigation";
import { listModpacks, getModpack } from "@/lib/modpacks";
import { renderDocCard, OG_SIZE, OG_CONTENT_TYPE } from "@/lib/og-card";

export const alt = "Modpack server hosting on TrueTick";
export const size = OG_SIZE;
export const contentType = OG_CONTENT_TYPE;

export function generateStaticParams() {
  return listModpacks().map(p => ({ slug: p.slug }));
}

export default async function Image({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const pack = getModpack(slug);
  // Unknown and retired slugs used to get a generic 200 card — a crawlable image for a
  // page that no longer exists.
  if (!pack) notFound();
  return renderDocCard({
    eyebrow: "modpack",
    title: `${pack.title} server hosting`,
    footer: "auto-install · live TPS · truetick.gg",
  });
}
