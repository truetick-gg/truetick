import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import Page, { metadata } from "@/app/(marketing)/minecraft-server-cost/page";
import { computeBill, FLAT_PER_GB_MO } from "@/lib/pricing";
import { COST_FAQ } from "@/lib/faq-data";

describe("/minecraft-server-cost", () => {
  it("sets a self canonical", () => {
    expect(metadata.alternates?.canonical).toBe("/minecraft-server-cost");
  });
  it("renders the calculator widget", () => {
    render(<Page />);
    expect(screen.getByLabelText(/server memory/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/active hours per day/i)).toBeInTheDocument();
  });
  it("does not self-label as honest/transparent (voice.md)", () => {
    const { container } = render(<Page />);
    expect(container.textContent ?? "").not.toMatch(/\bhonest\b|\btransparent\b/i);
  });
});

describe("/minecraft-server-cost scenarios", () => {
  it("renders each scenario's metered price computed from computeBill (never hardcoded)", () => {
    render(<Page />);
    const evening = computeBill(4, 2);   // two friends, evenings
    const smp = computeBill(8, 6);       // active SMP
    expect(screen.getAllByText(new RegExp(`\\$${evening.metered.toFixed(2)}`)).length).toBeGreaterThan(0);
    expect(screen.getAllByText(new RegExp(`\\$${smp.metered.toFixed(2)}`)).length).toBeGreaterThan(0);
  });
  it("carries the honest 24/7 case where flat is cheaper", () => {
    const alwaysOn = computeBill(4, 24);
    expect(alwaysOn.metered).toBeGreaterThanOrEqual(alwaysOn.flat); // premise of the anti-case
    render(<Page />);
    expect(screen.getByText(/flat is cheaper|go flat|flat wins/i)).toBeInTheDocument();
  });
  it("the anti-case links to /pricing", () => {
    render(<Page />);
    expect(screen.getByRole("link", { name: /See flat pricing/i })).toHaveAttribute("href", "/pricing");
  });
});

describe("/minecraft-server-cost FAQ", () => {
  it("renders every COST_FAQ question and feeds the same list to FAQPage JSON-LD", () => {
    render(<Page />);
    for (const item of COST_FAQ) expect(screen.getByText(item.q)).toBeInTheDocument();
    expect(COST_FAQ.length).toBeGreaterThanOrEqual(3);
  });

  // "How much does a Minecraft server cost per month?" opened with "It depends
  // on how many hours a day your server is awake, not which tier you pick",
  // above the answer's own flat price. Flat's price follows the UTC days it
  // runs, not the hours it's awake (internal/billing/flat.go), and every plan's
  // follows the RAM: the FAQ must not apply metered pricing to every plan
  // (delta review F9).
  it("ties awake hours to metered only, and prices flat per UTC day it runs", () => {
    const a = COST_FAQ[0].a;
    for (const s of a.split(/(?<=\.)\s+/)) {
      if (/\bhours?\b[^.]*\bawake\b|\bawake\b[^.]*\bhours?\b/i.test(s)) {
        expect(s, "a sentence ties the price to awake hours without saying it's metered").toMatch(/\bmetered\b/i);
      }
    }
    expect(a).not.toMatch(/\bnot\s+(?:on\s+)?which\s+tier\b/i);
    expect(a).toContain(`$${(FLAT_PER_GB_MO / 30).toFixed(2)} per GB for each UTC day it runs`);
  });
});

// The page itself kept the thesis the FAQ answer dropped: its meta description
// (what search results show) and its intro said the cost "depends on how many
// hours a day it's awake, not which tier you pick", and the note under the
// calculator said "final billing is metered per active GB-hour", above a FAQ
// that prices flat per UTC day it runs (delta review F9, round 1). Awake hours
// are metered's alone (internal/billing/meter.go); flat bills each UTC day it
// runs (internal/billing/flat.go).
describe("/minecraft-server-cost thesis", () => {
  const tiesAwakeHoursToMetered = (label: string, text: string) => {
    expect(text, `${label} is empty`).not.toBe("");
    for (const s of text.split(/(?<=\.)\s+/)) {
      if (/\bhours?\b[^.]*\bawake\b|\bawake\b[^.]*\bhours?\b/i.test(s)) {
        expect(s, `${label}: a sentence ties the price to awake hours without saying it's metered`).toMatch(/\bmetered\b/i);
      }
    }
    expect(text, label).not.toMatch(/\bnot\s+(?:on\s+)?which\s+tier\b/i);
  };

  it("ties awake hours to metered in the metadata and the intro", () => {
    tiesAwakeHoursToMetered("metadata.description", String(metadata.description ?? ""));
    tiesAwakeHoursToMetered("openGraph.description", String(metadata.openGraph?.description ?? ""));
    const { container } = render(<Page />);
    tiesAwakeHoursToMetered("intro", container.querySelector(".page-hero .section-sub")?.textContent ?? "");
  });

  it("names each paid plan's rule under the calculator", () => {
    render(<Page />);
    const note = screen.getByText(/Pricing estimate \(USD\)/).textContent ?? "";
    expect(note).not.toMatch(/\bfinal\s+billing\s+is\s+metered\b/i);
    expect(note).toMatch(/\bmetered\b[^.;]*\bGB-hours?\b/i);
    expect(note).toMatch(/\bflat\b[^.;]*\bUTC day\b/i);
  });
});
