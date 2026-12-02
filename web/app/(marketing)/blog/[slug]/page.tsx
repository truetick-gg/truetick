import Link from "next/link";
import { notFound } from "next/navigation";
import { listPosts, getPost } from "@/lib/blog";
import { blogPostJsonLd, ldJson } from "@/lib/jsonld";
import { DocArticle } from "@/components/marketing/DocArticle";

export function generateStaticParams() {
  return listPosts().map(p => ({ slug: p.slug }));
}

export async function generateMetadata({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const post = getPost(slug);
  if (!post) return {};
  // Short SERP title (see compare/[slug] and guides/[slug]); post.title stays the
  // on-page H1 and the BlogPosting headline.
  const seoTitle = post.metaTitle ?? post.title;
  return {
    title: seoTitle,
    description: post.description,
    alternates: { canonical: `/blog/${post.slug}` },
    openGraph: { title: seoTitle, description: post.description, type: "article", url: `/blog/${post.slug}`, publishedTime: post.date, modifiedTime: post.updated ?? post.date },
  };
}

export default async function BlogPost({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const post = getPost(slug);
  if (!post) notFound();
  return (
    <>
      {/* SEO: BlogPosting (Article) + BreadcrumbList structured data */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(blogPostJsonLd(post)) }} />
      <DocArticle
        breadcrumb={<><Link href="/blog">← Blog</Link> · {post.date.slice(0, 10)}</>}
        title={post.title}
        html={post.html}
        toc={post.toc}
        related={post.related}
        cta={
          <p style={{ margin: 0 }}>
            TrueTick is metered Minecraft hosting with guaranteed, never-oversold CPU and live TPS on screen.{" "}
            <Link href="/minecraft-server-cost" style={{ color: "var(--grass-bright)" }}>See what your server would cost</Link> or{" "}
            <Link href="/signup" style={{ color: "var(--grass-bright)" }}>create one</Link>.
          </p>
        }
      />
    </>
  );
}
