import { describe, it, expect, vi } from "vitest";
import { render } from "@testing-library/react";
import fs from "node:fs";
import path from "node:path";

vi.mock("@/lib/links", async (orig) => ({
  ...(await orig<typeof import("@/lib/links")>()),
  DOCS_URL: "https://docs.truetick.gg",
}));

import { DEFAULT_FAQ } from "@/lib/faq-data";
import { PanelTour } from "@/components/landing/PanelTour";
import { PricingSection } from "@/components/landing/PricingSection";
import { MarketingFooter } from "@/components/landing/MarketingFooter";

// Landing compression (2026-11-09) moved copy out of ObjectionsRow and
// CapabilityStrip. The facts those components' tests pinned are pinned here,
// on the copy's new homes, so retiring the old tests retired no guard.

const faq = (re: RegExp) => {
  const item = DEFAULT_FAQ.find((f) => re.test(f.q));
  expect(item, `no FAQ item matching ${re}`).toBeTruthy();
  return item!.a;
};

describe("migration and support answers (were ObjectionsRow)", () => {
  it("keeps the 512 MB import cap and names SFTP beside it", () => {
    const a = faq(/migrate/i);
    expect(a).toContain("512 MB");
    expect(a).toMatch(/SFTP/);
  });

  it("does not promise that a backup takes everything with you (the managed database isn't in it)", () => {
    expect(faq(/migrate/i)).not.toMatch(/\btake\s+everything\b|\beverything\s+with\s+you\b/i);
  });

  it("promises no reply time: there is no SLA", () => {
    const a = faq(/support/i);
    expect(a).toMatch(/don't promise a reply time/);
    expect(a).not.toMatch(/\bwithin\s+\d|\b\d+\s*(?:h|hours?|minutes?|min)\b/i);
  });
});

describe("the panel sentences (were CapabilityStrip)", () => {
  it("promises no click count for a restore: it needs a stopped server and a typed confirmation", () => {
    const { container } = render(<PanelTour />);
    expect(container.textContent).not.toMatch(/one-click (?:rollback|restore)/i);
  });

  it("scopes Bedrock to Paper/Purpur on flat", () => {
    const { container } = render(<PanelTour />);
    expect(container.querySelector(".tour-more")?.textContent).toMatch(/Bedrock crossplay for Paper and Purpur on the flat plan/);
  });

  it("links the developer page and the docs", () => {
    const { container } = render(<PanelTour />);
    const hrefs = [...container.querySelectorAll(".tour-more a")].map((a) => a.getAttribute("href"));
    expect(hrefs).toContain("/developers");
    expect(hrefs).toContain("https://docs.truetick.gg");
  });

  it("names every loader the catalog installs", () => {
    const { container } = render(<PanelTour />);
    for (const w of ["Fabric", "Forge", "NeoForge", "Modrinth"]) {
      expect(container.textContent).toMatch(new RegExp(`\\b${w}\\b`));
    }
  });

  it("keeps the assistant's allowance next to 'doesn't charge your wallet'", () => {
    const { container } = render(<PanelTour />);
    expect(container.textContent).toMatch(/charge your wallet; each account gets a monthly allowance/);
  });
});

describe("pricing on the home page", () => {
  it("hides Event and links the calculator", () => {
    const { container } = render(<PricingSection home />);
    expect(container.textContent).not.toContain("Event");
    expect([...container.querySelectorAll("a")].some((a) => a.getAttribute("href") === "/minecraft-server-cost")).toBe(true);
  });

  it("keeps Event on /pricing", () => {
    const { container } = render(<PricingSection />);
    expect(container.textContent).toContain("Event");
  });
});

describe("Migration links point at the help article, not a removed anchor", () => {
  it("footer", () => {
    const { getByText } = render(<MarketingFooter />);
    expect(getByText("Migration")).toHaveAttribute("href", "/help/import-world");
  });

  it("mobile nav", () => {
    const src = fs.readFileSync(path.join(process.cwd(), "components", "landing", "MobileNav.tsx"), "utf8");
    expect(src).toContain('["/help/import-world", "Migration"]');
    expect(src).not.toContain("/#objections");
  });
});
