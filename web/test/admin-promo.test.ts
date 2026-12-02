import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock session — starts as non-admin "user"; individual tests override via mockResolvedValueOnce.
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({ accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "member" })),
}));

// Mock the api module — factory form (no external variable) so hoisting works.
// ApiError is used by adminCreatePromoAction's 409 branch.
vi.mock("@/lib/api", () => ({
  adminCreatePromo: vi.fn(),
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

import { adminCreatePromoAction } from "@/app/actions";
import { adminCreatePromo, ApiError } from "@/lib/api";
import { requireSession } from "@/lib/session";

describe("adminCreatePromoAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("rejects non-admin", async () => {
    // Default session mock already returns role: "user"
    const r = await adminCreatePromoAction("x", "5", "reddit", 10, 0);
    expect(r.error).toBe("Not allowed");
    expect(adminCreatePromo).not.toHaveBeenCalled();
  });

  it("admin + valid input calls adminCreatePromo with uppercased code and correct micros", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "admin-acc", email: "admin@test.com", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-admin", memberRole: "member",
    });
    (adminCreatePromo as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await adminCreatePromoAction("summer24", "5.00", "reddit", 100, 0);
    expect(r.error).toBeUndefined();
    expect(adminCreatePromo).toHaveBeenCalledWith(
      "SUMMER24",    // uppercased + trimmed
      5_000_000,     // $5.00 * 1_000_000 micros
      "reddit",
      100,
      0,
      { account: "admin-acc", userId: "u-admin" },   // admin's caller
    );
  });

  it("rejects invalid amount (zero)", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "admin-acc", email: "admin@test.com", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-admin", memberRole: "member",
    });
    const r = await adminCreatePromoAction("CODE", "0", "src", 1, 0);
    expect(r.error).toMatch(/positive dollar/i);
    expect(adminCreatePromo).not.toHaveBeenCalled();
  });

  it("rejects empty code", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "admin-acc", email: "admin@test.com", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-admin", memberRole: "member",
    });
    const r = await adminCreatePromoAction("", "5", "src", 1, 0);
    expect(r.error).toMatch(/required/i);
    expect(adminCreatePromo).not.toHaveBeenCalled();
  });

  it("maps 409 to Code already exists", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "admin-acc", email: "admin@test.com", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-admin", memberRole: "member",
    });
    (adminCreatePromo as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(409, "conflict"));
    const r = await adminCreatePromoAction("DUP", "5", "src", 1, 0);
    expect(r.error).toBe("Code already exists");
  });
});
