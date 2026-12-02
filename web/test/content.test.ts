import { describe, it, expect } from "vitest";
import { listDocs, getDoc } from "@/lib/content";
import { listPosts, getPost } from "@/lib/blog";

describe("content loader", () => {
  it("lists the blog collection newest-first with frontmatter", () => {
    const docs = listDocs("blog");
    expect(docs.length).toBeGreaterThanOrEqual(3);
    expect(docs.every(d => d.slug && d.title && d.description)).toBe(true);
    const dates = docs.map(d => d.date);
    expect([...dates].sort().reverse()).toEqual(dates);
  });

  it("renders a blog doc to html and returns null for unknown slug", () => {
    const d = getDoc("blog", listDocs("blog")[0].slug)!;
    expect(d.html).toContain("<p>");
    expect(getDoc("blog", "does-not-exist")).toBeNull();
  });

  it("keeps lib/blog back-compat", () => {
    expect(listPosts().map(p => p.slug)).toEqual(listDocs("blog").map(d => d.slug));
    expect(getPost("does-not-exist")).toBeNull();
  });
});
