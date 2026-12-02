import { describe, it, expect } from "vitest";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { PAY_METHODS_SHORT, PAY_METHODS_LONG } from "@/lib/payment-methods";

// Paddle Checkout settings (checked 2026-09-22) have PayPal, Google Pay and
// Apple Pay switched on, and two of seven real payers paid with PayPal — yet
// the panel told buyers "Visa / Mastercard" only. These files are where that
// card-only claim lived; a reappearing phrase is a regression, not a style nit.
const FILES = [
  "app/dashboard/wallet/page.tsx",
  "components/PaddleCheckout.tsx",
  "components/CreateServerForm.tsx",
  // The create-page caption moved here with the Guided/Classic split.
  "components/createServer/CreateFooter.tsx",
  "components/landing/CtaBand.tsx",
  "components/landing/MarketingFooter.tsx",
  "components/profile/ProfileRail.tsx",
  "lib/faq-data.ts",
  "lib/ledger.ts",
  "content/help/wallet-billing.md",
];
const CARD_ONLY = [/Visa \/ Mastercard/, /by card\b/i, /Card top-up/, /\(card, via Paddle\)/];

describe("payment-method copy", () => {
  it("names PayPal alongside card in both forms", () => {
    expect(PAY_METHODS_SHORT).toMatch(/card/i);
    expect(PAY_METHODS_SHORT).toMatch(/PayPal/);
    expect(PAY_METHODS_LONG).toMatch(/PayPal/);
    // Paddle decides per country, currency and device which methods to show,
    // so the long form must not promise every method to everyone.
    expect(PAY_METHODS_LONG).toMatch(/available/i);
  });

  it.each(FILES)("%s makes no card-only claim", (f) => {
    const src = readFileSync(join(__dirname, "..", f), "utf8");
    for (const re of CARD_ONLY) expect(src, `${f} matches ${re}`).not.toMatch(re);
  });
});
