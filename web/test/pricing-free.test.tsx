import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { PricingSection } from "@/components/landing/PricingSection";
import { FREE_GRANT_HOURS, FREE_RAM_GB } from "@/lib/pricing";
import { pricingJsonLd, landingJsonLd } from "@/lib/jsonld";
import { vi } from "vitest";

// The free plan ended on 2026-11-05 (lib/pricing FREE_PLAN_ENDED). These tests
// cover the free plan's code path, which stays in place: run it with the
// switch off. The ended state is test/free-plan-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), FREE_PLAN_ENDED: false }));

describe("PricingSection — Free row", () => {
  it("renders a bounded Free card as the first (leftmost) plan", () => {
    const { container } = render(<PricingSection />);
    const cards = container.querySelectorAll(".price");
    expect(cards.length).toBeGreaterThan(0);
    const first = cards[0] as HTMLElement;
    expect(first.textContent).toContain("Free");
    expect(first.textContent).toContain("$0");
    expect(first.textContent).toContain(`${FREE_GRANT_HOURS} active hours`);
    expect(first.textContent).toContain("Dedicated CPU");
    expect(first.textContent).toContain("Limited slots");
    expect(first.textContent).toContain(`${FREE_RAM_GB} GB`);

    const cta = first.querySelector("a")!;
    expect(cta).toBeTruthy();
    expect(cta.getAttribute("href")).toBe("/free");
    expect(cta.getAttribute("data-umami-event")).toBe("cta-plan-free");
  });

  it("never claims the free tier is unlimited", () => {
    const { container } = render(<PricingSection />);
    expect(container.textContent).not.toMatch(/unlimited/i);
  });

  it("still renders the other plans (Metered, Flat 24/7, Event)", () => {
    render(<PricingSection />);
    expect(screen.getByText("Metered")).toBeInTheDocument();
    expect(screen.getByText("Flat 24/7")).toBeInTheDocument();
    expect(screen.getByText("Event")).toBeInTheDocument();
  });
});

describe("pricing/landing JSON-LD — free Offer", () => {
  it("pricingJsonLd includes a bounded free Offer with no aggregateRating", () => {
    const ld = pricingJsonLd();
    const svc = (ld["@graph"] as Array<Record<string, any>>).find((n) => n["@type"] === "Service")!;
    const free = svc.offers.find((o: any) => o.price === "0.00");
    expect(free).toBeTruthy();
    expect(free.priceCurrency).toBe("USD");
    expect(free.description).toContain(`${FREE_GRANT_HOURS}`);
    expect(free.description).toContain(`${FREE_RAM_GB} GB`);
    expect(JSON.stringify(ld)).not.toContain("aggregateRating");
  });

  it("landingJsonLd's offer list also includes the free Offer", () => {
    const ld = landingJsonLd();
    const svc = (ld["@graph"] as Array<Record<string, any>>).find((n) => n["@type"] === "Service")!;
    expect(svc.offers.some((o: any) => o.price === "0.00")).toBe(true);
  });
});
