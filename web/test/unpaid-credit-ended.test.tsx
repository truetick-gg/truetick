import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { MarketingFooter } from "@/components/landing/MarketingFooter";
import { UNPAID_CREDIT_ENDED } from "@/lib/pricing";
import EarnPage from "@/app/(marketing)/earn/page";

// Only paid credit exists since 2026-11-05: the Earn program and referral
// rewards are gone from the site and the panel, and /earn says so.
describe("unpaid credit has ended", () => {
  it("is switched on", () => {
    expect(UNPAID_CREDIT_ENDED).toBe(true);
  });

  it("/earn says the program ended", () => {
    render(<EarnPage />);
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("The Earn program has ended");
    expect(document.body.textContent).toContain("credit you paid for is untouched");
  });

  it("drops the footer's Earn link", () => {
    render(<MarketingFooter />);
    expect(screen.queryByText("Earn credits")).toBeNull();
  });

  it("gates the panel's Earn entry, invite card and Earn card on the switch", () => {
    const layout = readFileSync(resolve(__dirname, "../app/dashboard/layout.tsx"), "utf8");
    expect(layout).toContain("&& !UNPAID_CREDIT_ENDED");
    const wallet = readFileSync(resolve(__dirname, "../app/dashboard/wallet/page.tsx"), "utf8");
    expect(wallet).toContain("referral.code && !UNPAID_CREDIT_ENDED");
    expect(wallet).toContain("UNPAID_CREDIT_ENDED ? null : <EarnCreditsCard />");
  });
});
