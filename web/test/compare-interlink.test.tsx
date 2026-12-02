import { describe, it, expect } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import ComparePage from "@/app/(marketing)/compare/[slug]/page";
import { listDocs } from "@/lib/content";

// Every compare page must link every OTHER compare page (and not itself), so
// internal weight flows across the whole cluster instead of pooling on one page.
describe("/compare/[slug] interlink", () => {
  const slugs = listDocs("compare").map(d => d.slug);

  it("has a cluster to link", () => {
    expect(slugs.length).toBeGreaterThanOrEqual(4);
  });

  for (const slug of slugs) {
    it(`${slug} links every other compare page and not itself`, async () => {
      const html = renderToStaticMarkup(await ComparePage({ params: Promise.resolve({ slug }) }));
      for (const other of slugs) {
        const href = `/compare/${other}`;
        if (other === slug) {
          // must not link itself in the interlink block; the self-link would be
          // the canonical page. (Breadcrumb "← Compare" points at /compare, not self.)
          expect(html).not.toContain(`href="${href}"`);
        } else {
          expect(html).toContain(`href="${href}"`);
        }
      }
    });
  }
});
