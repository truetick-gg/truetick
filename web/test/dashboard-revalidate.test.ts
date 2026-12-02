import { describe, it, expect, vi, beforeEach } from "vitest";

// Item 1 of the member-gate final fix wave — FOLLOW-UP (2026-08-21).
//
// The original fix used requireSession({ revalidate: true }) on these two
// pages. That was wrong in MECHANISM even though it got the outcome right:
// both pages render <LivePoller> (8s / 10s), which calls router.refresh()
// on every tick — re-executing the whole server component. revalidate:true
// would call getUserSecurity on EVERY tick, for every open tab, forever.
// Worse, revalidate() (web/lib/session.ts) then failed CLOSED on ANY error — a
// transient timeout or a deploy window would force-log-out someone merely
// idling on the dashboard. (Since pnl-02 an unreadable probe throws
// SessionCheckUnavailable and keeps the cookie — which would still fail the
// render on every blip.)
//
// Reverted to plain requireSession() + handling the SPECIFIC error the
// account-scoped call returns, matching the existing precedent in
// servers/[id]/page.tsx (grep "e2.status === 404" there): listServers and
// getWallet are both gated by requireMemberOf, which returns NotFound (404)
// when the caller's membership is gone, and (for getWallet's owner-only
// gate) PermissionDenied (403) when the caller is a member but not an
// owner. Only those specific statuses change the session; a timeout/500
// rethrows and is NOT read as a membership signal.
//
// The BEHAVIOUR these tests assert is unchanged from the original item-1
// tests: a removed member ends on /login with the cookie cleared; a demoted
// owner ends on the wallet page's own notFound().

vi.mock("server-only", () => ({}));

const cookieStore = { get: vi.fn(), delete: vi.fn(), set: vi.fn() };
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => cookieStore) }));

const RedirectError = class extends Error {};
const NotFoundError = class extends Error {};
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => {
    throw new RedirectError(`redirect:${to}`);
  }),
  notFound: vi.fn(() => {
    throw new NotFoundError("notFound");
  }),
}));

class ApiError extends Error {
  constructor(public status: number, msg: string) {
    super(msg);
  }
}

const api = {
  ApiError,
  listServers: vi.fn(async () => []),
  getWallet: vi.fn(async () => ({ accountId: "acc1", balanceMicros: 5_000_000 })),
  listLedger: vi.fn(async () => []),
  getReferralInfo: vi.fn(async () => ({ code: "", invitedCount: 0, earnedMicros: 0 })),
  getAutoTopUp: vi.fn(async () => null),
  getSpendForecast: vi.fn(async () => null),
  getFreeUsage: vi.fn(async () => null),
  getSpendCap: vi.fn(async () => null),
  getAccountLimits: vi.fn(async () => ({ maxRamMb: 16384, maxServers: 0, discountBps: 0 })),
  listMyAccounts: vi.fn(async () => []),
};
vi.mock("@/lib/api", () => api);
vi.mock("@/lib/paddle", () => ({ isPaddleConfigured: () => false }));

// A REAL cookie, minted via the real createSession, so requireSession()
// (plain, no revalidate) runs its actual HMAC-verify path — no session
// mocking, only its next/headers dependency is stubbed.
async function cookieFor(memberRole: string) {
  const { createSession } = await import("@/lib/session");
  cookieStore.get.mockReturnValue({
    value: createSession("acc1", "a@x.com", "user", true, 0, "u1", memberRole),
  });
}

describe("dashboard pages handle membership errors without polling (final-fix item 1 follow-up)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("/dashboard bounces a removed member to /login on listServers' NotFound, cookie cleared", async () => {
    await cookieFor("member");
    api.listServers.mockRejectedValue(new ApiError(404, "account not found"));
    const { default: ServersPage } = await import("@/app/dashboard/page");
    await expect(ServersPage()).rejects.toThrow(/redirect:\/login/);
    expect(cookieStore.delete).toHaveBeenCalled();
  });

  it("/dashboard does NOT log out on a transient failure (timeout) — only NotFound means gone", async () => {
    await cookieFor("member");
    api.listServers.mockRejectedValue(new ApiError(408, "Request timed out"));
    const { default: ServersPage } = await import("@/app/dashboard/page");
    // The timeout error itself propagates (Next's error boundary handles it,
    // same as before this whole item-1 line of work existed) — but it must
    // NOT be the redirect-to-login path, and the cookie must survive.
    await expect(ServersPage()).rejects.toThrow(/timed out/);
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  it("/dashboard renders normally for a still-valid member (no error at all)", async () => {
    await cookieFor("member");
    api.listServers.mockResolvedValue([]);
    const { default: ServersPage } = await import("@/app/dashboard/page");
    await ServersPage();
    expect(api.listServers).toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  it("clearing the cookie happens BEFORE the redirect, so a retried request cannot loop back into /dashboard", async () => {
    await cookieFor("member");
    api.listServers.mockRejectedValue(new ApiError(404, "account not found"));
    // Model the cookie store honestly: once delete() runs, a subsequent
    // get() really does come back empty, the way a real browser's next
    // request would carry no cookie at all.
    cookieStore.delete.mockImplementation(() => cookieStore.get.mockReturnValue(undefined));
    const { default: ServersPage } = await import("@/app/dashboard/page");
    await expect(ServersPage()).rejects.toThrow(/redirect:\/login/);
    expect(cookieStore.delete).toHaveBeenCalled();
    // A follow-up render (as if the browser retried) must land on /login
    // again — not silently succeed and bounce back into /dashboard, which
    // is exactly the loop redirecting on a still-valid-looking cookie would
    // cause.
    const { requireSession } = await import("@/lib/session");
    await expect(requireSession()).rejects.toThrow(/redirect:\/login/);
  });

  it("/dashboard/wallet bounces a removed member to /login on GetWallet's NotFound, cookie cleared", async () => {
    await cookieFor("owner");
    api.getWallet.mockRejectedValue(new ApiError(404, "account not found"));
    const { default: WalletPage } = await import("@/app/dashboard/wallet/page");
    await expect(WalletPage({ searchParams: Promise.resolve({}) })).rejects.toThrow(/redirect:\/login/);
    expect(cookieStore.delete).toHaveBeenCalled();
  });

  it("/dashboard/wallet 404s a demoted owner via its OWN notFound() on GetWallet's 403 (PermissionDenied)", async () => {
    await cookieFor("owner"); // cookie still says owner — stale
    api.getWallet.mockRejectedValue(new ApiError(403, "owner only"));
    const { default: WalletPage } = await import("@/app/dashboard/wallet/page");
    await expect(WalletPage({ searchParams: Promise.resolve({}) })).rejects.toThrow(/notFound/);
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  it("/dashboard/wallet does NOT log out or 404 on a transient failure (500) — only 403/404 change the session", async () => {
    await cookieFor("owner");
    api.getWallet.mockRejectedValue(new ApiError(500, "internal error"));
    const { default: WalletPage } = await import("@/app/dashboard/wallet/page");
    await expect(WalletPage({ searchParams: Promise.resolve({}) })).rejects.toThrow(/internal error/);
    expect(cookieStore.delete).not.toHaveBeenCalled();
    const { notFound } = await import("next/navigation");
    expect(notFound).not.toHaveBeenCalled();
  });

  it("/dashboard/wallet renders normally for a still-owner (no error at all)", async () => {
    await cookieFor("owner");
    api.getWallet.mockResolvedValue({ accountId: "acc1", balanceMicros: 5_000_000 });
    const { default: WalletPage } = await import("@/app/dashboard/wallet/page");
    await WalletPage({ searchParams: Promise.resolve({}) });
    expect(api.getWallet).toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });
});
