import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

// Page-level render of the real wallet page (test/earn-page.test.tsx
// convention). What only the page can show: the wallet mixed surfaces — the
// balance, auto top-up, spend cap and invite blocks were cards while "Promo
// code" and "Ledger" sat straight on the body grid between them, and the
// Paddle footnote floated between Promo and Invite, reading as part of the
// promo form (live prod screenshot, 2026-09-01).
vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({
  notFound: vi.fn(() => { throw new Error("notFound"); }),
  useRouter: () => ({ refresh: vi.fn(), push: vi.fn() }),
}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "owner@x.y", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
  forceLogout: vi.fn(),
}));
vi.mock("@/lib/paddle", () => ({
  isPaddleConfigured: () => false,
  paddleConfig: () => ({ token: "", priceId: "", env: "sandbox" }),
}));
vi.mock("@/app/actions", () => ({
  createCheckoutAction: vi.fn(), devTopUpDirectAction: vi.fn(), redeemPromoAction: vi.fn(async () => ""),
  setAutoTopUpAction: vi.fn(), setSpendCapAction: vi.fn(),
}));
vi.mock("@/lib/api", () => ({
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
  getWallet: vi.fn(async () => ({ balanceMicros: 12_340_000 })),
  listLedger: vi.fn(async () => [
    { id: "l1", ts: "2026-09-01T16:17:00Z", kind: "topup", amountMicros: 5_000_000, note: "" },
    { id: "l2", ts: "2026-09-01T00:11:00Z", kind: "flat", amountMicros: -400_000, note: "demo" },
  ]),
  getReferralInfo: vi.fn(async () => ({ code: "REF1", invitedCount: 0, earnedMicros: 0 })),
  getAutoTopUp: vi.fn(async () => ({ enabled: false, thresholdMicros: 5_000_000, amountMicros: 10_000_000, monthlyCapMicros: 50_000_000 })),
  getSpendForecast: vi.fn(async () => null),
  getFreeUsage: vi.fn(async () => null),
  getSpendCap: vi.fn(async () => ({ capMicros: 0, monthSpendMicros: 0 })),
  // Default: an ordinary account with no partner discount, so the banner
  // renders nothing and the layout assertions below stay about the sections.
  getAccountLimits: vi.fn(async () => ({ maxRamMb: 16384, maxServers: 0, discountBps: 0 })),
  // The page reads the account's servers to say how ITS plans bill.
  listServers: vi.fn(async () => []),
}));

import WalletPage from "@/app/dashboard/wallet/page";
import { getAccountLimits, getFreeUsage, getWallet, listLedger, listServers, type Server } from "@/lib/api";

// Earn and referral rewards ended on 2026-11-05 (lib/pricing UNPAID_CREDIT_ENDED).
// These tests cover those paths, which stay in place: run them with the switch
// off. The ended state is test/unpaid-credit-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), UNPAID_CREDIT_ENDED: false }));

const sp = Promise.resolve({} as Record<string, string | string[] | undefined>);

describe("Wallet page — one surface for every section", () => {
  it("puts Promo code and Ledger on .section-card blocks", async () => {
    render(await WalletPage({ searchParams: sp }));
    const promo = screen.getByRole("heading", { level: 2, name: "Promo code" });
    expect(promo).toHaveClass("card-h");
    expect(promo.closest("section.section-card.block")).not.toBeNull();
    const ledger = screen.getByRole("heading", { level: 2, name: "Ledger" });
    expect(ledger).toHaveClass("card-h");
    const ledgerCard = ledger.closest("section.section-card.block");
    expect(ledgerCard).not.toBeNull();
    // The table is inside the Ledger card, not next to it.
    expect(ledgerCard!.querySelector("table.ledger-table")).not.toBeNull();
  });

  it("keeps the top-up footnote with the balance card, not between promo and invite", async () => {
    render(await WalletPage({ searchParams: sp }));
    const note = screen.getByText(/Paddle not configured/);
    const balanceCard = screen.getByText("Balance").closest(".block");
    expect(balanceCard).not.toBeNull();
    expect(note.closest(".block")).toBe(balanceCard);
  });

  it("styles the promo input as a .field like every other input on the page", async () => {
    render(await WalletPage({ searchParams: sp }));
    expect(screen.getByPlaceholderText("Promo code")).toHaveClass("field");
  });

  it("keeps the Earn credits teaser at the same heading level as its neighbours", async () => {
    render(await WalletPage({ searchParams: sp }));
    const h = screen.getByRole("heading", { level: 2, name: "Earn credits" });
    expect(h).toHaveClass("card-h");
    expect(h.closest("section.section-card.block")).not.toBeNull();
  });

  // ADR-0076: the partner-discount banner is the FIRST item inside the
  // section stack, so it sits on the same .block surface as every other
  // section and is spaced by the stack — not floating above the page grid
  // with a margin of its own.
  it("puts the partner discount banner on a block inside the stack", async () => {
    vi.mocked(getAccountLimits).mockResolvedValueOnce({
      maxRamMb: 16384, maxServers: 0, discountBps: 5000, discountUntil: "2026-12-02T00:00:00Z",
    });
    const { container } = render(await WalletPage({ searchParams: sp }));
    const banner = screen.getByText("Partner discount").closest(".block");
    expect(banner).not.toBeNull();
    const stack = container.querySelector(".section-stack") as HTMLElement;
    expect(stack.firstElementChild).toBe(banner);
  });

  it("leaves no bare heading or table between the cards", async () => {
    const { container } = render(await WalletPage({ searchParams: sp }));
    const main = container.querySelector("main") as HTMLElement;
    expect(main.querySelector(":scope > h2, :scope > table, :scope > form")).toBeNull();
  });

  // The empty wallet explains the plans this account actually runs
  // (lib/plan.ts walletEmptyBody): a flat-only account used to read "You're
  // billed metered for active GB-hours … you only spend while people play".
  it("an empty wallet explains the account's own plans, not metered by default", async () => {
    vi.mocked(getWallet).mockResolvedValueOnce({ accountId: "acc1", balanceMicros: 0 });
    vi.mocked(listLedger).mockResolvedValueOnce([]);
    vi.mocked(listServers).mockResolvedValueOnce([{ id: "s1", plan: "flat" } as Server]);
    render(await WalletPage({ searchParams: sp }));
    expect(screen.getByText(/Flat servers bill per UTC day they run/)).toBeInTheDocument();
    expect(screen.queryByText(/GB-hour|while people play/)).toBeNull();
  });

  // A Free-plan server never draws from the wallet, yet admit's balance gate
  // (BalanceOK -> WalletPositive, no plan check) refuses it at $0 like any
  // other — the same account's server page says "Top up to start". The empty
  // wallet used to tell a Free-only account its funds were for "a metered or
  // flat server".
  it("an empty wallet on a Free-only account still says funds are needed to start", async () => {
    vi.mocked(getWallet).mockResolvedValueOnce({ accountId: "acc1", balanceMicros: 0 });
    vi.mocked(listLedger).mockResolvedValueOnce([]);
    vi.mocked(listServers).mockResolvedValueOnce([{ id: "s1", plan: "free" } as Server]);
    render(await WalletPage({ searchParams: sp }));
    expect(screen.getByText(/to start\. At a \$0 balance no server can start or wake, Free-plan ones included\./)).toBeInTheDocument();
    expect(screen.getByText(/Free-plan servers never draw from the wallet/)).toBeInTheDocument();
    expect(screen.queryByText(/when you want a metered or flat server/)).toBeNull();
  });

  // The page reads the account's servers anyway (for the billing note), so the
  // Free hours tile no longer waits for the month's first awake second: owning
  // a Free-plan server is enough. Hours already used this month still show
  // after that server is gone — the grant is the account's, not the server's.
  it("shows the Free hours tile for a Free-plan server that hasn't run this month", async () => {
    vi.mocked(getFreeUsage).mockResolvedValueOnce({ usedSeconds: 0, grantSeconds: 72_000 });
    vi.mocked(listServers).mockResolvedValueOnce([{ id: "s1", plan: "free" } as Server]);
    render(await WalletPage({ searchParams: sp }));
    expect(screen.getByText("Free hours")).toBeInTheDocument();
    expect(screen.getByText("20 of 20 free hours left this month")).toBeInTheDocument();
  });

  it("keeps the tile for free hours used this month, and shows none with neither", async () => {
    vi.mocked(getFreeUsage).mockResolvedValueOnce({ usedSeconds: 3_600, grantSeconds: 72_000 });
    vi.mocked(listServers).mockResolvedValueOnce([]);
    const { unmount } = render(await WalletPage({ searchParams: sp }));
    expect(screen.getByText("19 of 20 free hours left this month")).toBeInTheDocument();
    unmount();

    vi.mocked(getFreeUsage).mockResolvedValueOnce({ usedSeconds: 0, grantSeconds: 72_000 });
    vi.mocked(listServers).mockResolvedValueOnce([{ id: "s1", plan: "metered" } as Server]);
    render(await WalletPage({ searchParams: sp }));
    expect(screen.queryByText("Free hours")).toBeNull();
  });
});
