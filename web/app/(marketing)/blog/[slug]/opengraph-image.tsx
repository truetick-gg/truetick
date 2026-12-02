import { listPosts, getPost } from "@/lib/blog";
import { renderDocCard, OG_SIZE, OG_CONTENT_TYPE } from "@/lib/og-card";

export const alt = "TrueTick blog post";
export const size = OG_SIZE;
export const contentType = OG_CONTENT_TYPE;

export function generateStaticParams() {
  return listPosts().map(p => ({ slug: p.slug }));
}

export default async function Image({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const post = getPost(slug);
  return renderDocCard({
    eyebrow: "blog",
    title: post?.title ?? "TrueTick blog",
    footer: "truetick.gg/blog",
  });
}
