import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock session — starts as non-owner "member"; individual tests override via mockResolvedValueOnce.
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "member",
  })),
}));

// Mock the api module — factory form (no external variable) so hoisting works.
vi.mock("@/lib/api", () => ({
  approveDeviceCode: vi.fn(),
  createApiKey: vi.fn(),
  revokeApiKey: vi.fn(),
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

import { approveDeviceCodeAction } from "@/app/actions";
import { approveDeviceCode } from "@/lib/api";
import { requireSession } from "@/lib/session";

const ownerSession = {
  accountId: "acc-owner", email: "owner@test.com", role: "user", emailVerified: true,
  sessionEpoch: 0, userId: "u-owner", memberRole: "owner",
};

describe("approveDeviceCodeAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("non-owner → {error: 'Owner only'} and approveDeviceCode NOT called", async () => {
    // Default session is memberRole: "member"
    const r = await approveDeviceCodeAction("ABCD-1234");
    expect(r.error).toBe("Owner only");
    expect(approveDeviceCode).not.toHaveBeenCalled();
  });

  it("owner + empty code → error, approveDeviceCode NOT called", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    const r = await approveDeviceCodeAction("   ");
    expect(r.error).toMatch(/code/i);
    expect(approveDeviceCode).not.toHaveBeenCalled();
  });

  it("owner + valid code → calls approveDeviceCode(accountId, userCode) and returns {}", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    (approveDeviceCode as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await approveDeviceCodeAction("ABCD-1234");
    expect(r.error).toBeUndefined();
    expect(approveDeviceCode).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-owner" }, "ABCD-1234");
  });

  it("owner + valid code trimmed → calls approveDeviceCode with trimmed code", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    (approveDeviceCode as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await approveDeviceCodeAction("  ABCD-1234  ");
    expect(r.error).toBeUndefined();
    expect(approveDeviceCode).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-owner" }, "ABCD-1234");
  });

  it("owner + API error → surfaces error message", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    (approveDeviceCode as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("not found"));
    const r = await approveDeviceCodeAction("ABCD-1234");
    expect(r.error).toBeDefined();
    expect(typeof r.error).toBe("string");
    expect(approveDeviceCode).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-owner" }, "ABCD-1234");
  });

  it("rate-limits approvals per-account (over budget → rejected, no mint)", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    const rl = await import("@/lib/ratelimit");
    // Simulate the 21st call in the window: the per-account limiter is over budget.
    (rl.rateLimit as ReturnType<typeof vi.fn>).mockReturnValueOnce({ ok: false, retryAfterMs: 1000 });
    const r = await approveDeviceCodeAction("ABCD-1234");
    expect(r.error).toMatch(/too many/i);
    expect(approveDeviceCode).not.toHaveBeenCalled();
  });
});
