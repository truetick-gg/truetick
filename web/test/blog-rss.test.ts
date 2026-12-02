import { describe, it, expect } from "vitest";
import { GET } from "@/app/(marketing)/blog/rss.xml/route";
import { listPosts } from "@/lib/blog";

describe("blog RSS feed", () => {
  it("returns valid RSS 2.0 with one item per post", async () => {
    const res = GET();
    expect(res.headers.get("Content-Type")).toContain("application/rss+xml");
    const xml = await res.text();
    expect(xml).toContain('<rss version="2.0">');
    expect(xml).toContain("<title>TrueTick Blog</title>");
    const itemCount = (xml.match(/<item>/g) ?? []).length;
    expect(itemCount).toBe(listPosts().length);
    // every post links under the canonical blog path
    for (const p of listPosts()) {
      expect(xml).toContain(`https://truetick.gg/blog/${p.slug}`);
    }
  });
});
