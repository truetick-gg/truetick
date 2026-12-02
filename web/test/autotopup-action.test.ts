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
  setAutoTopUp: vi.fn(),
  getAutoTopUp: vi.fn(),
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

import { setAutoTopUpAction } from "@/app/actions";
import { setAutoTopUp } from "@/lib/api";
import { requireSession } from "@/lib/session";
import { revalidatePath } from "next/cache";

describe("setAutoTopUpAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("owner happy-path: converts USD to micros and saves", async () => {
    (setAutoTopUp as ReturnType<typeof vi.fn>).mockResolvedValue({
      enabled: true, thresholdMicros: 1_000_000, amountMicros: 10_000_000, monthlyCapMicros: 20_000_000,
    });
    const result = await setAutoTopUpAction({ enabled: true, thresholdUsd: 1, amountUsd: 10, capUsd: 20 });
    expect(result).toEqual({});
    expect(setAutoTopUp).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, {
      enabled: true, thresholdMicros: 1_000_000, amountMicros: 10_000_000, monthlyCapMicros: 20_000_000,
    });
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard/wallet");
  });

  it("rejects non-owners before calling the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "member",
    });
    const result = await setAutoTopUpAction({ enabled: true, thresholdUsd: 1, amountUsd: 10, capUsd: 20 });
    expect(result).toEqual({ error: "Owner only" });
    expect(setAutoTopUp).not.toHaveBeenCalled();
  });

  it("rejects an amount that isn't one of the allowed top-up packages", async () => {
    const result = await setAutoTopUpAction({ enabled: true, thresholdUsd: 1, amountUsd: 7, capUsd: 20 });
    expect(result.error).toBeTruthy();
    expect(setAutoTopUp).not.toHaveBeenCalled();
  });

  it("rejects a monthly cap below the top-up amount", async () => {
    const result = await setAutoTopUpAction({ enabled: true, thresholdUsd: 1, amountUsd: 10, capUsd: 5 });
    expect(result.error).toBeTruthy();
    expect(setAutoTopUp).not.toHaveBeenCalled();
  });
});
