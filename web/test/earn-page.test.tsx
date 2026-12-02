import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

// Same convention as test/admin-server-page.test.tsx: mock the server-only
// boundary and the data layer, then render the actual async server component
// with `render(await Page())`. This is what earnUtils.test-level coverage
// alone cannot catch: if a future edit swaps `capRemainingLine(status)` for
// inline arithmetic like `microsToUsd(status.accountCapMicros -
// status.accountUsedMicros)`, every unit test in earn.test.ts stays green
// (earnUtils itself is untouched) while the page starts printing a negative
// dollar figure. This test renders the real page component, so it would fail.
vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
  forceLogout: vi.fn(),
}));
vi.mock("@/lib/api", () => ({
  getEarnStatus: vi.fn(),
  listContributions: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
}));
// SubmitForm imports submitContributionAction from here — stub the whole
// module so the real actions.ts (and its next/headers etc. imports) never
// loads in this render-only test.
vi.mock("@/app/actions", () => ({ submitContributionAction: vi.fn() }));

import EarnPage from "@/app/dashboard/earn/page";
import { getEarnStatus } from "@/lib/api";
import { requireSession } from "@/lib/session";

// Earn and referral rewards ended on 2026-11-05 (lib/pricing UNPAID_CREDIT_ENDED).
// These tests cover those paths, which stay in place: run them with the switch
// off. The ended state is test/unpaid-credit-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), UNPAID_CREDIT_ENDED: false }));

const baseStatus = {
  postMicros: 5_000_000, videoMicros: 20_000_000, modpackMicros: 10_000_000,
  accountCapMicros: 300_000_000, accountUsedMicros: 250_000_000,
  programPaused: false, monthlySubmissionsLeft: 3,
};

describe("Earn page — account cap sentinel rendering", () => {
  it("shows the real remaining-cap figure when accountCapMicros >= 0", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockResolvedValue(baseStatus);
    const { container } = render(await EarnPage());
    expect(screen.getByText(/\$50\.00 left of your \$300\.00 monthly cap/)).toBeTruthy();
    expect(container.textContent).not.toMatch(/-\$/);
  });

  it("never prints a negative dollar figure, and never contradicts the closed-program banner, when accountCapMicros < 0 (submissions closed, not \"no cap\")", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockResolvedValue({
      ...baseStatus, accountCapMicros: -1, accountUsedMicros: 0,
    });
    const { container } = render(await EarnPage());
    // Guards the exact regression named in fix round 1/5: naive
    // `microsToUsd(cap - used)` would print "-$0.000001 left" here, and the
    // page's earlier wording ("Your monthly cap isn't set.") claimed the
    // opposite of what the banner below asserts.
    expect(container.textContent).not.toMatch(/-\$/);
    expect(container.textContent).not.toMatch(/isn.t set/i);
    // Appears twice by design: the page-level banner and SubmitForm's own
    // inline disabled-reason both surface the same submissionClosedReason —
    // that's fine, so assert presence via textContent rather than a
    // single-match query.
    expect(container.textContent).toMatch(/Submissions are closed for this account\./);
  });

  it("never prints a negative dollar figure when the account cap is already exceeded", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockResolvedValue({
      ...baseStatus, accountCapMicros: 300_000_000, accountUsedMicros: 310_000_000,
    });
    const { container } = render(await EarnPage());
    expect(container.textContent).not.toMatch(/-\$/);
    expect(screen.getByText(/\$0\.00 left of your \$300\.00 monthly cap/)).toBeTruthy();
  });
});

// SubmitContribution gates on s.auth.EmailVerified unconditionally
// (internal/api/contribution_rpc.go — NOT under emailVerifyRequired, which is
// false in every config in this repo), but nothing on this page told an
// unverified visitor before they filled out the form and got refused. The
// public /earn page's CTA sends a brand-new signup straight here, and a fresh
// account is unverified by construction — that's the exact path that used to
// fail on the very first submit with no warning at all.
describe("Earn page — email verification gate", () => {
  it("warns before the form, without hiding it, when the session's email isn't verified", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockResolvedValue(baseStatus);
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc1", email: "a@b.c", role: "user", emailVerified: false,
      sessionEpoch: 0, userId: "u1", memberRole: "owner",
    });
    const { container } = render(await EarnPage());
    expect(container.textContent).toMatch(/verified email/i);
    // A warning, not a lock: the form itself must still render and be usable.
    expect(screen.getByRole("button", { name: /submit for review/i })).toBeTruthy();
  });

  it("says nothing about verification when the session's email is already verified", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockResolvedValue(baseStatus);
    const { container } = render(await EarnPage());
    expect(container.textContent).not.toMatch(/verified email/i);
  });
});

// Live QA on the local stand (2026-09-02): the submit form capped itself at
// 480px inside a 672px-wide card, so every field stopped two thirds of the
// way across; "Your submissions" was a bare heading on the body grid under
// two cards. Same rule as the rest of the panel now: fields fill the card,
// every section sits on a SectionCard.
describe("Earn page — layout", () => {
  it("lets the submit form fill its card (no inline max-width)", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockResolvedValue(baseStatus);
    const { container } = render(await EarnPage());
    const form = container.querySelector("form") as HTMLFormElement;
    expect(form).not.toBeNull();
    expect(form.style.maxWidth).toBe("");
    expect(form.closest("section.section-card.block")).not.toBeNull();
  });

  it("puts Your submissions on a section card, empty state included", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockResolvedValue(baseStatus);
    render(await EarnPage());
    const h = screen.getByRole("heading", { level: 2, name: "Your submissions" });
    expect(h).toHaveClass("card-h");
    const card = h.closest("section.section-card.block");
    expect(card).not.toBeNull();
    const empty = screen.getByText(/No submissions yet/);
    expect(empty.closest("section.section-card.block")).toBe(card);
    // A plain line, not the dashed .empty box nested inside a solid card.
    expect(empty.closest(".empty")).toBeNull();
  });

  it("lists submissions inside that same card", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockResolvedValue(baseStatus);
    const api = await import("@/lib/api");
    vi.mocked(api.listContributions as any).mockResolvedValueOnce([
      { id: "c1", kind: "post", url: "https://example.com/p", note: "", status: "pending", rewardMicros: 5_000_000, rejectReason: "", createdAtUnix: 1756700000 },
    ]);
    render(await EarnPage());
    const card = screen.getByRole("heading", { level: 2, name: "Your submissions" }).closest("section.section-card.block");
    expect(card).not.toBeNull();
    expect(screen.getByText("https://example.com/p").closest("section.section-card.block")).toBe(card);
  });
});
