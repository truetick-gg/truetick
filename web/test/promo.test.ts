import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock session to resolve with a session carrying accountId "acc1".
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({ accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "owner" })),
}));

// Mock the api module — factory form (no external variable) so hoisting works.
vi.mock("@/lib/api", () => ({
  redeemPromo: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
}));

// Stub Next.js server primitives imported transitively by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn(), delete: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
  peekRateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));
vi.mock("@/lib/analytics", () => ({ trackServerEvent: vi.fn() }));
vi.mock("@/lib/paddle", () => ({ isPaddleConfigured: vi.fn(() => false) }));
vi.mock("@/lib/motd", () => ({ validateMotd: vi.fn(() => null) }));
vi.mock("@/lib/hostname", () => ({ parseLabel: vi.fn((s: string) => s), serverHostname: vi.fn((l: string) => l) }));

import { redeemPromoAction } from "@/app/actions";
import { redeemPromo, ApiError } from "@/lib/api";

describe("redeemPromoAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("returns credited message on success", async () => {
    (redeemPromo as ReturnType<typeof vi.fn>).mockResolvedValue({ creditedMicros: 5_000_000 });
    const fd = new FormData(); fd.set("code", "PROMO5");
    const msg = await redeemPromoAction("", fd);
    expect(msg).toMatch(/^\+\$5\.00/);
    expect(msg).toMatch(/credited/i);
    expect(redeemPromo).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "PROMO5");
  });

  it("returns empty-code message when no code is provided", async () => {
    const fd = new FormData();
    const msg = await redeemPromoAction("", fd);
    expect(msg).toMatch(/enter a code/i);
    expect(redeemPromo).not.toHaveBeenCalled();
  });

  it("maps 404 to invalid/expired", async () => {
    (redeemPromo as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(404, "not found"));
    const fd = new FormData(); fd.set("code", "X");
    expect(await redeemPromoAction("", fd)).toMatch(/invalid|expired/i);
  });

  it("maps 409 to already used", async () => {
    (redeemPromo as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(409, "already used"));
    const fd = new FormData(); fd.set("code", "X");
    expect(await redeemPromoAction("", fd)).toMatch(/already used/i);
  });

  it("maps 400 to no longer available", async () => {
    (redeemPromo as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(400, "expired"));
    const fd = new FormData(); fd.set("code", "X");
    expect(await redeemPromoAction("", fd)).toMatch(/no longer available/i);
  });

  it("throttles when the per-IP rate limit is exceeded (L-9)", async () => {
    const { rateLimit } = await import("@/lib/ratelimit");
    (rateLimit as ReturnType<typeof vi.fn>).mockReturnValueOnce({ ok: false, retryAfterMs: 1000 });
    const fd = new FormData();
    fd.set("code", "X");
    expect(await redeemPromoAction("", fd)).toMatch(/too many attempts/i);
    expect(redeemPromo).not.toHaveBeenCalled();
  });

  it("returns generic error on unexpected failure", async () => {
    (redeemPromo as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("network error"));
    const fd = new FormData(); fd.set("code", "X");
    expect(await redeemPromoAction("", fd)).toMatch(/could not redeem/i);
  });
});
