import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import fs from "node:fs";
import path from "node:path";
import { PanelTour } from "@/components/landing/PanelTour";

describe("PanelTour", () => {
  // Two screenshot rows since the landing compression (2026-11-09): the
  // console row became part of the "Also in the panel" sentences.
  it("renders two screenshot rows, each with alt text", () => {
    render(<PanelTour />);
    const imgs = screen.getAllByRole("img");
    expect(imgs).toHaveLength(2);
    for (const img of imgs) expect(img.getAttribute("alt")).toBeTruthy();
  });

  it("ships the screenshot files it references", () => {
    for (const f of ["tour-tick.png", "tour-plugins.png"]) {
      expect(fs.existsSync(path.join(process.cwd(), "public", "landing", f)), f).toBe(true);
    }
  });

  it("names the tick-capable cores correctly — not just Paper/Purpur", () => {
    const { container } = render(<PanelTour />);
    expect(container.textContent).toMatch(/Forge/);
    expect(container.textContent).toMatch(/1\.20\.3/);
  });

  it("sells the assistant with a link to the help article that backs every claim", () => {
    const { container } = render(<PanelTour />);
    const link = container.querySelector('a[href="/help/server-assistant"]');
    expect(link).toBeTruthy();
    expect(fs.existsSync(path.join(process.cwd(), "content", "help", "server-assistant.md"))).toBe(true);
    // The quote is a real customer's; the caption must not dress it up as more.
    expect(container.querySelector(".tour-quote figcaption")?.textContent).toMatch(/Discord/);
  });

  it("keeps what the capability cards said: Bedrock on flat only, and the developer links", () => {
    const { container } = render(<PanelTour />);
    const more = container.querySelector(".tour-more")?.textContent ?? "";
    expect(more).toMatch(/Bedrock crossplay for Paper and Purpur on the flat plan/);
    expect(more).toMatch(/MySQL-compatible database per server/);
    const hrefs = [...container.querySelectorAll(".tour-more a")].map(a => a.getAttribute("href"));
    expect(hrefs).toContain("/developers");
  });
});
