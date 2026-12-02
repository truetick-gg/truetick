import { describe, it, expect, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";

// A compare page's breadcrumb says "checked <date>". That date must be the day
// somebody re-opened the competitor's sources (frontmatter `checked`), not the
// day the copy was last edited (`updated`) — a typo fix must not re-date claims
// nobody looked at. The doc is mocked so the two dates can differ.
vi.mock("@/lib/content", () => ({
  listDocs: () => [],
  getDoc: () => ({
    slug: "example",
    title: "TrueTick vs Example",
    description: "d",
    date: "2026-07-01",
    updated: "2026-09-01",
    checked: "2026-08-15",
    competitor: "Example",
    html: "<p>body</p>",
    toc: [],
  }),
}));

import ComparePage from "@/app/(marketing)/compare/[slug]/page";

describe("/compare/[slug] breadcrumb", () => {
  it("prints the day the sources were checked, not the day the copy was edited", async () => {
    const html = renderToStaticMarkup(await ComparePage({ params: Promise.resolve({ slug: "example" }) }));
    expect(html).toContain("checked 2026-08-15");
    expect(html).not.toContain("checked 2026-09-01");
  });
});
