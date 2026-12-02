import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";

vi.mock("next/navigation", () => ({ usePathname: () => "/blog" }));

import { MarketingNav } from "@/components/landing/MarketingNav";
import { MarketingFooter } from "@/components/landing/MarketingFooter";

// The free plan ended on 2026-11-05 (lib/pricing FREE_PLAN_ENDED). These tests
// cover the free plan's code path, which stays in place: run it with the
// switch off. The ended state is test/free-plan-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), FREE_PLAN_ENDED: false }));

describe("MarketingNav", () => {
  it("renders brand and absolute section links", () => {
    render(<MarketingNav />);
    expect(screen.getByText("TrueTick")).toHaveAttribute("href", "/");
    expect(screen.getByText("Features")).toHaveAttribute("href", "/#panel");
    expect(screen.getByText("Pricing")).toHaveAttribute("href", "/pricing");
    expect(screen.getByText("Free")).toHaveAttribute("href", "/free");
    expect(screen.getByText("Blog")).toHaveAttribute("href", "/blog");
  });
  it("marks the current page with aria-current", () => {
    render(<MarketingNav />);
    expect(screen.getByText("Blog")).toHaveAttribute("aria-current", "page");
  });
});

describe("MarketingFooter", () => {
  it("renders columns with absolute anchors and legal links", () => {
    render(<MarketingFooter />);
    expect(screen.getByText("Why others lag")).toHaveAttribute("href", "/#honesty");
    expect(screen.getByText("Free tier")).toHaveAttribute("href", "/free");
    expect(screen.getByText("Terms")).toHaveAttribute("href", "/terms");
    expect(screen.getByText("Paddle")).toBeInTheDocument();
    // Pricing wins the page: exactly one "Pricing" in the footer, on the page.
    const pricingLinks = screen.getAllByRole("link", { name: "Pricing" });
    expect(pricingLinks).toHaveLength(1);
    expect(pricingLinks[0]).toHaveAttribute("href", "/pricing");
    // Features stays as the ONE anchor jump-link (Product column); the Learn
    // column's duplicate to the (now-deleted) /features page is gone. It now
    // points at #panel (PanelTour), the honest successor to both the old
    // #features and #showcase sections Task 7 replaced.
    const featuresLinks = screen.getAllByRole("link", { name: "Features" });
    expect(featuresLinks).toHaveLength(1);
    expect(featuresLinks[0]).toHaveAttribute("href", "/#panel");
  });
  it("footer Calculator link points at the cost page", () => {
    render(<MarketingFooter />);
    expect(screen.getByRole("link", { name: "Calculator" })).toHaveAttribute("href", "/minecraft-server-cost");
  });
  it("links the platform uptime page next to fleet-stats Status", () => {
    render(<MarketingFooter />);
    expect(screen.getByRole("link", { name: "Uptime" })).toHaveAttribute("href", "https://status.truetick.gg");
    expect(screen.getByRole("link", { name: "Status" })).toHaveAttribute("href", "/status");
  });
});
