import { describe, it, expect, vi, beforeEach } from "vitest";

// ADR-0084: app sign-in consent + connected-apps actions are SESSION-only,
// unlike the CLI's approveDeviceCodeAction (owner-gated) — any signed-in
// member consents for themself. Default session below is a non-owner
// "member" specifically to prove none of these three actions role-gates.

vi.mock("server-only", () => ({}));

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "member",
  })),
}));

vi.mock("@/lib/api", () => ({
  approveAppDeviceCode: vi.fn(),
  denyDeviceCode: vi.fn(),
  revokeAppToken: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
}));

vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn(), delete: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
  peekRateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));

import {
  approveAppDeviceAction,
  denyAppDeviceAction,
  revokeAppTokenAction,
} from "@/app/actions";
import { approveAppDeviceCode, denyDeviceCode, revokeAppToken } from "@/lib/api";
import { revalidatePath } from "next/cache";
import { requireSession } from "@/lib/session";

describe("approveAppDeviceAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("a non-owner member is NOT refused (per-user consent, not owner-gated)", async () => {
    const r = await approveAppDeviceAction("ABCD-1234");
    expect(r.error).toBeUndefined();
    expect(approveAppDeviceCode).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "ABCD-1234");
  });

  it("empty code -> error, API NOT called", async () => {
    const r = await approveAppDeviceAction("   ");
    expect(r.error).toMatch(/code/i);
    expect(approveAppDeviceCode).not.toHaveBeenCalled();
  });

  it("trims the code before forwarding", async () => {
    await approveAppDeviceAction("  ABCD-1234  ");
    expect(approveAppDeviceCode).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "ABCD-1234");
  });

  // Fix round 1 item 2: full normalization, not just trim.
  it("normalizes a scruffy code (lowercase, no hyphen) before forwarding", async () => {
    await approveAppDeviceAction("abcd1234");
    expect(approveAppDeviceCode).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "ABCD-1234");
  });

  it("a code that fails normalization -> honest error, API NOT called", async () => {
    const r = await approveAppDeviceAction("!!!!");
    expect(r.error).toBe("That code doesn't look right");
    expect(approveAppDeviceCode).not.toHaveBeenCalled();
  });

  // Fix round 1 item 4: this mints a durable app token, so a stale/stolen
  // cookie (e.g. after a password change) must be rejected the same way
  // other sensitive ops are — requireSession({ revalidate: true }), not the
  // cheap read-only form.
  it("revalidates the session before minting a token", async () => {
    await approveAppDeviceAction("ABCD-1234");
    expect(requireSession).toHaveBeenCalledWith({ revalidate: true });
  });

  it("API error -> surfaces a friendly message", async () => {
    (approveAppDeviceCode as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("not found"));
    const r = await approveAppDeviceAction("ABCD-1234");
    expect(r.error).toBeDefined();
  });

  it("rate-limited (over budget) -> rejected, API NOT called", async () => {
    const rl = await import("@/lib/ratelimit");
    (rl.rateLimit as ReturnType<typeof vi.fn>).mockReturnValueOnce({ ok: false, retryAfterMs: 1000 });
    const r = await approveAppDeviceAction("ABCD-1234");
    expect(r.error).toMatch(/too many/i);
    expect(approveAppDeviceCode).not.toHaveBeenCalled();
  });

  it("keys the rate limiter on the USER id, not the account id", async () => {
    const rl = await import("@/lib/ratelimit");
    await approveAppDeviceAction("ABCD-1234");
    expect(rl.rateLimit).toHaveBeenCalledWith("appgrant:u1", 20, 10 * 60 * 1000);
  });
});

describe("denyAppDeviceAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("a non-owner member is NOT refused", async () => {
    const r = await denyAppDeviceAction("ABCD-1234");
    expect(r.error).toBeUndefined();
    expect(denyDeviceCode).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "ABCD-1234");
  });

  it("empty code -> error, API NOT called", async () => {
    const r = await denyAppDeviceAction("");
    expect(r.error).toMatch(/code/i);
    expect(denyDeviceCode).not.toHaveBeenCalled();
  });

  it("normalizes a scruffy code (lowercase, no hyphen) before forwarding", async () => {
    await denyAppDeviceAction("abcd1234");
    expect(denyDeviceCode).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "ABCD-1234");
  });

  it("a code that fails normalization -> honest error, API NOT called", async () => {
    const r = await denyAppDeviceAction("!!!!");
    expect(r.error).toBe("That code doesn't look right");
    expect(denyDeviceCode).not.toHaveBeenCalled();
  });

  it("shares the approve/deny rate budget (same key prefix)", async () => {
    const rl = await import("@/lib/ratelimit");
    await denyAppDeviceAction("ABCD-1234");
    expect(rl.rateLimit).toHaveBeenCalledWith("appgrant:u1", 20, 10 * 60 * 1000);
  });

  it("API error -> surfaces a friendly message", async () => {
    (denyDeviceCode as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("gone"));
    const r = await denyAppDeviceAction("ABCD-1234");
    expect(r.error).toBeDefined();
  });
});

describe("revokeAppTokenAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("revokes and refreshes the profile page", async () => {
    const r = await revokeAppTokenAction("tok_1");
    expect(r.error).toBeUndefined();
    expect(revokeAppToken).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "tok_1");
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard/profile");
  });

  it("a non-owner member is NOT refused (own token, not account-gated)", async () => {
    const r = await revokeAppTokenAction("tok_1");
    expect(r.error).toBeUndefined();
  });

  it("API error (e.g. foreign/missing id -> 404) -> surfaces a friendly message, no revalidate", async () => {
    (revokeAppToken as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("not found"));
    const r = await revokeAppTokenAction("tok_other");
    expect(r.error).toBeDefined();
    expect(revalidatePath).not.toHaveBeenCalled();
  });

  it("rate-limited (over budget) -> rejected, API NOT called", async () => {
    const rl = await import("@/lib/ratelimit");
    (rl.rateLimit as ReturnType<typeof vi.fn>).mockReturnValueOnce({ ok: false, retryAfterMs: 1000 });
    const r = await revokeAppTokenAction("tok_1");
    expect(r.error).toMatch(/too many/i);
    expect(revokeAppToken).not.toHaveBeenCalled();
  });

  it("keys the rate limiter on the USER id, budget 30/10min", async () => {
    const rl = await import("@/lib/ratelimit");
    await revokeAppTokenAction("tok_1");
    expect(rl.rateLimit).toHaveBeenCalledWith("apptoken:u1", 30, 10 * 60 * 1000);
  });
});

// Sanity: requireSession is imported so the "non-owner" framing above is
// meaningful — this default mock never has memberRole "owner".
describe("default test session", () => {
  it("is a non-owner member", async () => {
    const s = await requireSession();
    expect(s.memberRole).toBe("member");
  });
});
