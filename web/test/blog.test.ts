import { describe, it, expect } from "vitest";
import { listPosts, getPost } from "@/lib/blog";

describe("blog", () => {
  it("lists posts newest-first with frontmatter", () => {
    const posts = listPosts();
    expect(posts.length).toBeGreaterThanOrEqual(3);
    for (const p of posts) {
      expect(p.slug).toBeTruthy();
      expect(p.title).toBeTruthy();
      expect(p.description).toBeTruthy();
      expect(p.date).toMatch(/^\d{4}-\d{2}-\d{2}/);
    }
    const dates = posts.map(p => p.date);
    expect([...dates].sort().reverse()).toEqual(dates);
  });
  it("renders a post to html", () => {
    const post = getPost(listPosts()[0].slug)!;
    expect(post.html).toContain("<p>");
    expect(getPost("nope")).toBeNull();
  });
});
