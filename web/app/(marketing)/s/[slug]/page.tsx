import { notFound } from "next/navigation";
import type { Metadata } from "next";
import { getPublicServerStatus, ApiError } from "@/lib/api";
import { PublicStatus } from "@/components/PublicStatus";

export const revalidate = 15;

export async function generateMetadata({ params }: { params: Promise<{ slug: string }> }): Promise<Metadata> {
  const { slug } = await params;
  return {
    title: `${slug} — live status`,
    description: "Live TPS, MSPT and uptime for this Minecraft server. Real numbers, served fresh.",
    alternates: { canonical: `/s/${slug}` },
    twitter: { card: "summary_large_image" },
  };
}

export default async function PublicStatusPage({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  let s: Awaited<ReturnType<typeof getPublicServerStatus>>;
  try {
    s = await getPublicServerStatus(slug);
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) notFound();
    // Control-plane unreachable → fail soft, never 500.
    return (
      <main className="wrap pub-wrap">
        <header className="pub-head">
          <h1 className="section-title">Live status</h1>
        </header>
        <div className="block pub-card pub-empty">
          <p className="mono">Stats are temporarily unavailable — reload in a minute.</p>
        </div>
      </main>
    );
  }
  return <PublicStatus slug={slug} s={s} />;
}
