import { describe, it, expect, vi, beforeEach } from "vitest";

// getPlanPriceAction prices PlanSwitch's confirm dialog: this server's
// GetResizeQuote at the size it already has. It is an id-keyed server action,
// so it carries the same gates as its siblings (resize-action.test.ts): the
// owner role, then ownership of the fetched server, and only then the quote.

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1", memberRole: "owner",
  })),
}));
vi.mock("@/lib/api", () => ({
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "hibernated", plan: "metered", ramMb: 4096,
  })),
  getResizeQuote: vi.fn(async () => ({
    ramMb: 4096, cpuCores: 1, hourlyMicros: 48000, dailyMicros: 400000, prorationMicros: 0,
    listHourlyMicros: 48000, listDailyMicros: 400000, listProrationMicros: 0, discountBps: 0,
    fits: true, allowed: false, reason: "already this size",
  })),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
}));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { getPlanPriceAction } from "@/app/actions";
import { getResizeQuote, getServer } from "@/lib/api";
import { requireSession } from "@/lib/session";
import { PLAN_PRICE_QUOTE_TIMEOUT_MS, PLAN_PRICE_WAIT_MS } from "@/lib/plan";

describe("getPlanPriceAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("an owner gets this server's price, quoted at its own size for the session's caller", async () => {
    const r = await getPlanPriceAction("s1");
    expect(r).toEqual({ price: { ramMb: 4096, hourlyMicros: 48000, dailyMicros: 400000, discountBps: 0 } });
    expect(getResizeQuote).toHaveBeenCalledTimes(1);
    expect(getResizeQuote).toHaveBeenCalledWith("s1", 4096, { account: "acc1", userId: "u1" }, PLAN_PRICE_QUOTE_TIMEOUT_MS);
  });

  // Next runs a tab's server actions one at a time, so the dialog giving up
  // client-side frees nothing: a confirmed switch queues behind this action
  // until it returns. The quote's own bound has to end the action before the
  // dialog stops waiting — the quote asks the server's node for capacity, and
  // a remote GetCapacity carries no deadline of its own.
  it("bounds the quote below the dialog's wait, so the action has returned by the time the dialog opens without it", () => {
    expect(PLAN_PRICE_QUOTE_TIMEOUT_MS).toBeGreaterThan(0);
    expect(PLAN_PRICE_QUOTE_TIMEOUT_MS).toBeLessThan(PLAN_PRICE_WAIT_MS);
  });

  it("the discounted price and its discount pass through as quoted", async () => {
    vi.mocked(getResizeQuote).mockResolvedValueOnce({
      ramMb: 4096, cpuCores: 1, hourlyMicros: 24000, dailyMicros: 200000, prorationMicros: 0,
      listHourlyMicros: 48000, listDailyMicros: 400000, listProrationMicros: 0, discountBps: 5000,
      fits: true, allowed: false, reason: "already this size",
    });
    const r = await getPlanPriceAction("s1");
    expect(r).toEqual({ price: { ramMb: 4096, hourlyMicros: 24000, dailyMicros: 200000, discountBps: 5000 } });
  });

  it("a member who isn't the owner gets an error and no API call is made", async () => {
    vi.mocked(requireSession).mockResolvedValueOnce({
      accountId: "acc1", email: "m@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u2", memberRole: "member",
    });
    const r = await getPlanPriceAction("s1");
    expect(r.error).toBeTruthy();
    expect(r.price).toBeUndefined();
    expect(getServer).not.toHaveBeenCalled();
    expect(getResizeQuote).not.toHaveBeenCalled();
  });

  it("a server on another account is refused and never quoted", async () => {
    vi.mocked(requireSession).mockResolvedValueOnce({
      accountId: "acc2", email: "b@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u9", memberRole: "owner",
    });
    const r = await getPlanPriceAction("s1");
    expect(r).toEqual({ error: "Not your server" });
    expect(getResizeQuote).not.toHaveBeenCalled();
  });

  it("a server without a known size is not quoted — no size, no number", async () => {
    vi.mocked(getServer).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "hibernated", plan: "metered",
    } as Awaited<ReturnType<typeof getServer>>);
    const r = await getPlanPriceAction("s1");
    expect(r.error).toBeTruthy();
    expect(r.price).toBeUndefined();
    expect(getResizeQuote).not.toHaveBeenCalled();
  });

  it("a quote that fails or times out comes back as an error, not a price", async () => {
    vi.mocked(getResizeQuote).mockRejectedValueOnce(new Error("Request timed out — the operation may still be running"));
    const r = await getPlanPriceAction("s1");
    expect(r.error).toBeTruthy();
    expect(r.price).toBeUndefined();
  });
});
