import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import { MarketingFooter } from "@/components/landing/MarketingFooter";
import { SupportWidget } from "@/components/SupportWidget";

vi.mock("next/navigation", () => ({ usePathname: () => "/dashboard" }));

describe("help entry points", () => {
  it("footer links to the help hub", () => {
    render(<MarketingFooter />);
    const hrefs = screen.getAllByRole("link").map(a => a.getAttribute("href"));
    expect(hrefs).toContain("/help");
  });

  it("support widget offers common questions before the form", async () => {
    render(<SupportWidget action={async () => ({ ok: true })} />);
    screen.getByRole("button", { name: /support/i }).click();
    const links = await screen.findAllByRole("link");
    const helpHrefs = links.map(a => a.getAttribute("href")).filter(h => h?.startsWith("/help/"));
    expect(helpHrefs.length).toBe(5);
  });
});
