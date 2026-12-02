import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";

// The Free card's live regions are an async server component reading the
// control plane — stubbed here, covered in free-regions.test.tsx.
vi.mock("@/components/landing/FreeRegions", () => ({ FreeRegions: () => null }));

import Pricing, { metadata } from "@/app/(marketing)/pricing/page";
import { pricingJsonLd } from "@/lib/jsonld";

// The free plan ended on 2026-11-05 (lib/pricing FREE_PLAN_ENDED). These tests
// cover the free plan's code path, which stays in place: run it with the
// switch off. The ended state is test/free-plan-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), FREE_PLAN_ENDED: false }));

describe("/pricing", () => {
  it("has canonical metadata", () => {
    expect(metadata.alternates?.canonical).toBe("/pricing");
  });
  it("renders plans plus a per-GB tier table (unique content vs the landing)", () => {
    render(<Pricing />);
    // Targets the PLAN heading specifically (PricingSection renders plan names as
    // h2 when noHead). A bare getByText("Metered") went ambiguous once the page
    // gained explanatory prose that also names the plan — tightened rather than
    // loosened, so this still fails if the plan card itself disappears.
    expect(screen.getByRole("heading", { name: "Metered", level: 2 })).toBeInTheDocument();
    expect(screen.getAllByText(/per active GB-hour/i).length).toBeGreaterThan(0);
    expect(screen.getByText("2 GB")).toBeInTheDocument(); // tier table (exact: PricingSection's own copy "Tiers from 2 GB to 16 GB" and the table's "32 GB" row both substring-match a bare /2 GB/ regex)
  });
  it("pricingJsonLd has three USD offers (metered, flat, free) and no ratings", () => {
    const ld = pricingJsonLd();
    const svc: any = ld["@graph"].find((n: any) => n["@type"] === "Service");
    expect(svc.offers).toHaveLength(3);
    expect(svc.offers.every((o: any) => o.priceCurrency === "USD")).toBe(true);
    expect(JSON.stringify(ld)).not.toContain("aggregateRating");
  });
});
