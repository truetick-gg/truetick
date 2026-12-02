import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { PricingSection } from "@/components/landing/PricingSection";
import { MarketingFooter } from "@/components/landing/MarketingFooter";
import { landingJsonLd, pricingJsonLd } from "@/lib/jsonld";
import { FREE_PLAN_ENDED } from "@/lib/pricing";
import FreePage from "@/app/(marketing)/free/page";

// /free imports the server-only API client; the ended page never calls it.
vi.mock("@/lib/api", () => ({ getFreeAvailability: vi.fn(async () => ({ regions: [] })) }));

// The free plan ended on 2026-11-05 (founder): the site stops offering it
// everywhere it used to, and /free says so plainly.
describe("the free plan has ended", () => {
  it("is switched off", () => {
    expect(FREE_PLAN_ENDED).toBe(true);
  });

  it("shows no Free card on the price grid", () => {
    const { container } = render(<PricingSection />);
    expect(container.textContent).not.toMatch(/\bFree\b.*\$0/);
    expect(container.querySelector('a[href="/free"]')).toBeNull();
  });

  it("offers nothing at $0 in the JSON-LD", () => {
    const blob = JSON.stringify([landingJsonLd(), pricingJsonLd()]);
    expect(blob).not.toContain('"price":"0.00"');
    expect(blob).toContain('"price":"0.012"');
    expect(blob).toContain('"price":"3.00"');
  });

  it("drops the footer's Free tier link", () => {
    render(<MarketingFooter />);
    expect(screen.queryByText("Free tier")).toBeNull();
  });

  it("/free says the plan ended and what a former free user can still do", async () => {
    render(await FreePage());
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("The free plan has ended");
    expect(document.body.textContent).toContain("most recent backup until December 7, 2026");
    expect(document.body.textContent).toContain("support@truetick.gg");
  });
});

describe("the mobile menu without the free plan", () => {
  it("has no Free entry", async () => {
    const { MobileNav } = await import("@/components/landing/MobileNav");
    const { fireEvent } = await import("@testing-library/react");
    render(<MobileNav />);
    fireEvent.click(screen.getByRole("button"));
    expect(document.querySelector('a[href="/free"]')).toBeNull();
    expect(document.querySelector('a[href="/pricing"]')).not.toBeNull();
  });
});
