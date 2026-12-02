import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import HelpArticle, { generateMetadata } from "@/app/(marketing)/help/[slug]/page";
import { listDocs } from "@/lib/content";

describe("/help/[slug]", () => {
  it("renders every help doc with its panel path", async () => {
    for (const d of listDocs("help")) {
      const ui = await HelpArticle({ params: Promise.resolve({ slug: d.slug }) });
      const { unmount } = render(ui);
      expect(screen.getByRole("heading", { level: 1, name: d.title })).toBeInTheDocument();
      expect(screen.getByText(d.panelPath!)).toBeInTheDocument();
      unmount();
    }
  });

  it("sets a canonical url per article", async () => {
    const d = listDocs("help")[0];
    const meta = await generateMetadata({ params: Promise.resolve({ slug: d.slug }) });
    expect(meta.alternates?.canonical).toBe(`/help/${d.slug}`);
  });
});
