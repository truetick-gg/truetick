import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { DocArticle } from "@/components/marketing/DocArticle";

const toc4 = [
  { id: "a", text: "A" }, { id: "b", text: "B" }, { id: "c", text: "C" }, { id: "d", text: "D" },
];

describe("DocArticle", () => {
  it("renders title, prose html and cta", () => {
    render(<DocArticle breadcrumb="← Blog" title="T" html="<p>body</p>" cta={<p>cta-copy</p>} />);
    expect(screen.getByRole("heading", { level: 1, name: "T" })).toBeInTheDocument();
    expect(screen.getByText("body")).toBeInTheDocument();
    expect(screen.getByText("cta-copy")).toBeInTheDocument();
  });
  it("shows TOC only with 4+ h2 entries", () => {
    const { rerender } = render(<DocArticle breadcrumb="b" title="T" html="" toc={toc4.slice(0, 3)} cta={<span />} />);
    expect(screen.queryByLabelText("On this page")).toBeNull();
    rerender(<DocArticle breadcrumb="b" title="T" html="" toc={toc4} cta={<span />} />);
    expect(screen.getByLabelText("On this page")).toBeInTheDocument();
    expect(screen.getByText("A").closest("a")).toHaveAttribute("href", "#a");
  });
  it("adds prose-compare wrapper when compareTable", () => {
    const { container } = render(<DocArticle breadcrumb="b" title="T" html="" compareTable cta={<span />} />);
    expect(container.querySelector(".blog-prose.prose-compare")).not.toBeNull();
  });
});
