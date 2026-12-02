import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { DocIndex } from "@/components/marketing/DocIndex";

const items = [
  { href: "/blog/a", title: "Post A", date: "2026-06-07", description: "About A" },
  { href: "/blog/b", title: "Post B", description: "About B" },
];

describe("DocIndex", () => {
  it("renders heading, sub and card links", () => {
    render(<DocIndex title="Blog" sub="Honest notes." items={items} />);
    expect(screen.getByRole("heading", { level: 1, name: "Blog" })).toBeInTheDocument();
    expect(screen.getByText("Post A").closest("a")).toHaveAttribute("href", "/blog/a");
    expect(screen.getByText("About B")).toBeInTheDocument();
  });
  it("shows the date only when provided", () => {
    render(<DocIndex title="Blog" sub="s" items={items} />);
    expect(screen.getByText("2026-06-07")).toBeInTheDocument();
    expect(screen.getAllByText(/Read →/)).toHaveLength(2);
  });
});
