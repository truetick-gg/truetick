import { describe, it, expect } from "vitest";
import { getPost } from "@/lib/blog";
import sitemap from "@/app/sitemap";

describe("dev-loop blog post", () => {
  const slug = "live-dev-loop-for-minecraft-plugins";
  it("exists with frontmatter and renders", () => {
    const post = getPost(slug)!;
    expect(post).toBeTruthy();
    expect(post.title).toBeTruthy();
    expect(post.html).toMatch(/truetick dev/);
    // honesty guard: must not reference the unimplemented version command
    expect(post.html).not.toMatch(/truetick --version/);
  });
  it("is in the sitemap", () => {
    expect(sitemap().map(e => e.url)).toContain(`https://truetick.gg/blog/${slug}`);
  });
});
