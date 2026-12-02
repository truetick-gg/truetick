import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import GuidesIndex, { metadata } from "@/app/(marketing)/guides/page";
import { listDocs } from "@/lib/content";

describe("/guides index", () => {
  it("has canonical metadata", () => {
    expect(metadata.alternates?.canonical).toBe("/guides");
  });
  it("links to every guide doc", () => {
    render(<GuidesIndex />);
    const hrefs = screen.getAllByRole("link").map(a => a.getAttribute("href"));
    for (const d of listDocs("guides")) {
      expect(hrefs).toContain(`/guides/${d.slug}`);
    }
    expect(screen.getByText(listDocs("guides")[0].title)).toBeInTheDocument();
  });
});
