import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import Terms, { metadata as termsMeta } from "@/app/(marketing)/terms/page";
import Privacy, { metadata as privacyMeta } from "@/app/(marketing)/privacy/page";
import Refunds, { metadata as refundsMeta } from "@/app/(marketing)/refunds/page";

// Paddle's domain approval requires these pages to exist and to disclose the
// merchant-of-record relationship; the copy must also stay honest (no uptime
// promises we don't keep).
describe("legal pages", () => {
  it("terms disclose Paddle as merchant of record and promise no fake SLA", () => {
    render(<Terms />);
    expect(screen.getByRole("heading", { level: 1, name: /terms of service/i })).toBeInTheDocument();
    expect(screen.getByText(/merchant of record/i)).toBeInTheDocument();
    expect(screen.getByText(/do not promise a specific uptime percentage/i)).toBeInTheDocument();
    expect(termsMeta.alternates?.canonical).toBe("/terms");
  });

  it("privacy lists processors and the cookieless-analytics claim", () => {
    render(<Privacy />);
    expect(screen.getByRole("heading", { level: 1, name: /privacy policy/i })).toBeInTheDocument();
    expect(screen.getAllByText(/Paddle/).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/cookieless/i).length).toBeGreaterThan(0);
    expect(privacyMeta.alternates?.canonical).toBe("/privacy");
  });

  // Fix round 1, Task 16 review: the Anthropic processor disclosure, the
  // assistant purpose clause, and the assistant-retention sentence had no
  // test coverage — a later edit to this page could silently drop the
  // launch-blocking disclosure with nothing to catch it.
  it("discloses Anthropic as a processor, the assistant purpose, and assistant retention", () => {
    const { container } = render(<Privacy />);
    expect(container.textContent).toMatch(/Anthropic/);
    expect(container.textContent).toMatch(/answering your questions in the server assistant/i);
    expect(container.textContent).toMatch(/30 days after their last message/i);
  });

  // Fix round 1, Task 16 review, ruling: Anthropic's no-training-by-default
  // policy must be stated on the page (sourced from
  // privacy.claude.com/.../is-my-data-used-for-model-training), not just
  // known to whoever wrote the copy.
  it("states Anthropic's no-training-by-default policy", () => {
    const { container } = render(<Privacy />);
    expect(container.textContent).toMatch(/does not use API inputs or outputs to train/i);
  });

  // Final review F1: the 30-day deletion alone overstated Anthropic's policy.
  // Its retention article (privacy.claude.com/.../7996866, opened
  // 2026-09-23) makes exceptions for legal requirements and Usage Policy
  // enforcement, and keeps inputs and outputs flagged by its automated
  // trust-and-safety systems for up to 2 years. The exception must stand
  // next to the 30 days, not be dropped.
  it("states the exceptions to Anthropic's 30-day deletion", () => {
    const { container } = render(<Privacy />);
    const text = container.textContent ?? "";
    expect(text).toMatch(/within 30 days of receipt or generation, except/i);
    expect(text).toMatch(/comply with the law/i);
    expect(text).toMatch(/enforce its Usage Policy/i);
    expect(text).toMatch(/flag as violating that policy are kept for up to 2 years/i);
  });

  it("refunds promise unused-credit refunds and name the 14-day window", () => {
    render(<Refunds />);
    expect(screen.getByRole("heading", { level: 1, name: /refund policy/i })).toBeInTheDocument();
    expect(screen.getByText(/14 days/)).toBeInTheDocument();
    expect(screen.getByText(/merchant of record/i)).toBeInTheDocument();
    expect(refundsMeta.alternates?.canonical).toBe("/refunds");
  });

  // Fix round 1, Task 10 review: /earn told submitters earned credit never
  // cashes out; this page's own summary line ("credit you haven't spent is
  // refundable") said the opposite about the same wallet balance without
  // scoping which credit it means. CreditWallet backs both a Paddle top-up
  // and an approved contribution, differing only by ledger kind, so the
  // policy has to say which one it is talking about.
  it("scopes the refund promise to purchased credit, not contribution-program credit", () => {
    render(<Refunds />);
    expect(screen.getByText(/never purchased/i)).toBeInTheDocument();
    expect(screen.getByText(/Earn program/i)).toBeInTheDocument();
  });

  // Fix round 2, Task 10 review: naming only the Earn program invited reading
  // "so signup/promo credit refunds" — CreditWallet also backs a signup bonus
  // (kind signup_credit, internal/store/users.go) and a redeemed promo code
  // (kind topup via creditTopUpTx, internal/store/promo.go), neither of which
  // was paid for either. Also states the mixed-balance draw-down rule a
  // closing account needs: a refund never exceeds what was actually paid.
  it("generalizes past one credit source and caps a refund at what was actually paid", () => {
    render(<Refunds />);
    expect(screen.getByText(/signup bonus/i)).toBeInTheDocument();
    expect(screen.getByText(/promo code/i)).toBeInTheDocument();
    expect(screen.getByText(/never more/i)).toBeInTheDocument();
  });

  // Whole-branch review: the scoping lived only in section 1 while the BOLD
  // LEAD — the line most readers stop at — still said "credit you haven't
  // spent is refundable" flat. That is the same overclaim the metadata
  // description was narrowed for, on a more-read surface.
  it("scopes the bold lead itself, not only section 1", () => {
    const { container } = render(<Refunds />);
    expect(container.textContent).toMatch(/credit you paid for and haven/i);
    expect(container.textContent).toMatch(/never a purchase to refund/i);
  });

  // Fix round 2: this line surfaces verbatim in Google results and link
  // previews — the most visible surface of all — so it can't overclaim
  // "unused wallet credit is refundable" without the same scoping the page
  // body carries.
  it("scopes the metadata description too, not just the page body", () => {
    expect(refundsMeta.description).toMatch(/you paid for/i);
    expect(refundsMeta.openGraph?.description).toMatch(/you paid for/i);
  });
});
