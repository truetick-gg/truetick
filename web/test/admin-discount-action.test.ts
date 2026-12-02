import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock session to resolve with a session carrying accountId "acc1", owner role by
// default. Individual tests override via mockResolvedValueOnce for the member case.
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({ accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "owner" })),
}));

// Mock the api module — factory form (no external variable) so hoisting works.
vi.mock("@/lib/api", () => ({
  adminSetAccountDiscount: vi.fn(),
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

import { adminSetAccountDiscountAction } from "@/app/actions";
import { adminSetAccountDiscount } from "@/lib/api";
import { requireSession } from "@/lib/session";

describe("adminSetAccountDiscountAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("refuses non-admins before touching the API", async () => {
    const r = await adminSetAccountDiscountAction("acc-p", "50", "2026-12-02", "partner");
    expect(r).toEqual({ error: "Not allowed" });
    expect(adminSetAccountDiscount).not.toHaveBeenCalled();
  });

  it("admin: converts percent to bps, date to end-of-day UTC, passes the note", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ accountId: "adm", email: "admin@truetick.gg", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-adm", memberRole: "owner" });
    (adminSetAccountDiscount as ReturnType<typeof vi.fn>).mockResolvedValue({ discountBps: 5000, discountUntil: "2026-12-02T23:59:59Z", discountNote: "by admin@truetick.gg 2026-09-02: partner" });
    const r = await adminSetAccountDiscountAction("acc-p", "50", "2026-12-02", "partner");
    expect(adminSetAccountDiscount).toHaveBeenCalledWith("acc-p", 5000, "2026-12-02T23:59:59Z", "partner", { account: "adm", userId: "u-adm" });
    expect(r).toEqual({ discountBps: 5000, discountUntil: "2026-12-02T23:59:59Z" });
  });

  it("admin: percent 0 clears without a date", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ accountId: "adm", email: "admin@truetick.gg", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-adm", memberRole: "owner" });
    (adminSetAccountDiscount as ReturnType<typeof vi.fn>).mockResolvedValue({ discountBps: 0 });
    const r = await adminSetAccountDiscountAction("acc-p", "0", "", "");
    expect(adminSetAccountDiscount).toHaveBeenCalledWith("acc-p", 0, undefined, "", { account: "adm", userId: "u-adm" });
    expect(r).toEqual({ discountBps: 0, discountUntil: undefined });
  });

  it("admin: a discount needs an end date", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ accountId: "adm", email: "admin@truetick.gg", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-adm", memberRole: "owner" });
    const r = await adminSetAccountDiscountAction("acc-p", "50", "", "partner");
    expect(r.error).toMatch(/end date/i);
    expect(adminSetAccountDiscount).not.toHaveBeenCalled();
  });
});
