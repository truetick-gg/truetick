import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import CompareIndex, { metadata } from "@/app/(marketing)/compare/page";
import { listDocs } from "@/lib/content";

describe("/compare index", () => {
  it("has canonical metadata", () => {
    expect(metadata.alternates?.canonical).toBe("/compare");
  });
  it("links to every compare doc", () => {
    render(<CompareIndex />);
    const hrefs = screen.getAllByRole("link").map(a => a.getAttribute("href"));
    for (const d of listDocs("compare")) {
      expect(hrefs).toContain(`/compare/${d.slug}`);
    }
    expect(screen.getByText(listDocs("compare")[0].title)).toBeInTheDocument();
  });
});
