import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, it, expect } from "vitest";
import HelpIndex, { metadata } from "@/app/(marketing)/help/page";
import { listDocs } from "@/lib/content";

describe("/help index", () => {
  it("has canonical metadata", () => {
    expect(metadata.alternates?.canonical).toBe("/help");
  });

  it("links to every help doc", () => {
    render(<HelpIndex />);
    const hrefs = screen.getAllByRole("link").map(a => a.getAttribute("href"));
    for (const d of listDocs("help")) {
      expect(hrefs).toContain(`/help/${d.slug}`);
    }
  });

  it("groups by the panel's own group names", () => {
    render(<HelpIndex />);
    for (const cat of new Set(listDocs("help").map(d => d.category))) {
      expect(screen.getByRole("heading", { name: cat as string })).toBeInTheDocument();
    }
  });

  it("filters the list as you type", async () => {
    render(<HelpIndex />);
    await userEvent.type(screen.getByRole("searchbox"), "zzzznomatch");
    expect(screen.getByText(/no articles match/i)).toBeInTheDocument();
  });
});
