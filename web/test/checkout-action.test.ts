import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({ accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "owner" })),
}));
vi.mock("@/lib/api", () => ({
  createCheckoutLink: vi.fn(),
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
vi.mock("@/lib/analytics", () => ({ trackServerEvent: vi.fn() }));
vi.mock("@/lib/paddle", () => ({ isPaddleConfigured: vi.fn(() => true) }));
vi.mock("@/lib/motd", () => ({ validateMotd: vi.fn(() => null) }));
vi.mock("@/lib/hostname", () => ({ parseLabel: vi.fn((s: string) => s), serverHostname: vi.fn((l: string) => l) }));

import { createCheckoutAction } from "@/app/actions";
import { createCheckoutLink, ApiError } from "@/lib/api";
import { requireSession } from "@/lib/session";
import { rateLimit } from "@/lib/ratelimit";

describe("createCheckoutAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("rejects non-owner members before calling the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "member",
    });
    const r = await createCheckoutAction(10);
    expect(r).toEqual({ error: "Owner only" });
    expect(createCheckoutLink).not.toHaveBeenCalled();
  });

  it("happy path: session account + amount, returns transactionId", async () => {
    (createCheckoutLink as ReturnType<typeof vi.fn>).mockResolvedValue({ checkoutUrl: "https://x", transactionId: "txn_1" });
    const r = await createCheckoutAction(37);
    expect(r).toEqual({ transactionId: "txn_1" });
    expect(createCheckoutLink).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, 37);
  });

  it.each([[4], [101], [0], [-5], [10.5], [NaN]])("rejects %s before calling the api", async (usd) => {
    const r = await createCheckoutAction(usd as number);
    expect(r.error).toBeTruthy();
    expect(createCheckoutLink).not.toHaveBeenCalled();
  });

  it("accepts boundary amounts 5 and 100", async () => {
    (createCheckoutLink as ReturnType<typeof vi.fn>).mockResolvedValue({ checkoutUrl: "https://x", transactionId: "txn_b" });
    for (const usd of [5, 100]) {
      const r = await createCheckoutAction(usd);
      expect(r.transactionId).toBe("txn_b");
    }
  });

  it("returns a friendly error when the api call fails", async () => {
    (createCheckoutLink as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("boom"));
    const r = await createCheckoutAction(10);
    expect(r.error).toBeTruthy();
    expect(r.transactionId).toBeUndefined();
  });

  it("surfaces the control-plane's own error message on ApiError", async () => {
    // grpc-gateway error bodies are JSON {"code":N,"message":"..."} — the action
    // must surface the backend's actionable wording, not the generic fallback.
    const backendMsg = "top-up is temporarily unavailable; try again later or contact support";
    (createCheckoutLink as ReturnType<typeof vi.fn>).mockRejectedValue(
      new (ApiError as unknown as new (status: number, m: string) => Error)(412, JSON.stringify({ code: 9, message: backendMsg })),
    );
    const r = await createCheckoutAction(10);
    expect(r.error).toBe(backendMsg);
    expect(r.transactionId).toBeUndefined();
  });

  it("returns an error when rate-limited", async () => {
    (rateLimit as ReturnType<typeof vi.fn>).mockReturnValueOnce({ ok: false, retryAfterMs: 60000 });
    const r = await createCheckoutAction(10);
    expect(r.error).toBeTruthy();
    expect(createCheckoutLink).not.toHaveBeenCalled();
  });
});
