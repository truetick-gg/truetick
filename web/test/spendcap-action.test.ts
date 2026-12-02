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
  setSpendCap: vi.fn(),
  getSpendCap: vi.fn(),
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

import { setSpendCapAction } from "@/app/actions";
import { setSpendCap } from "@/lib/api";
import { requireSession } from "@/lib/session";
import { revalidatePath } from "next/cache";

describe("setSpendCapAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("owner happy-path: converts USD to micros and saves", async () => {
    (setSpendCap as ReturnType<typeof vi.fn>).mockResolvedValue({ capMicros: 20_000_000, monthSpendMicros: 4_000_000 });
    const result = await setSpendCapAction({ enabled: true, capUsd: 20 });
    expect(result).toEqual({});
    expect(setSpendCap).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, 20_000_000);
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard/wallet");
  });

  it("disabling sends 0 regardless of the last-picked amount", async () => {
    (setSpendCap as ReturnType<typeof vi.fn>).mockResolvedValue({ capMicros: 0, monthSpendMicros: 4_000_000 });
    const result = await setSpendCapAction({ enabled: false, capUsd: 20 });
    expect(result).toEqual({});
    expect(setSpendCap).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, 0);
  });

  it("rejects non-owners before calling the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "member",
    });
    const result = await setSpendCapAction({ enabled: true, capUsd: 20 });
    expect(result).toEqual({ error: "Owner only" });
    expect(setSpendCap).not.toHaveBeenCalled();
  });

  it("rejects an amount below $1 when enabled", async () => {
    const result = await setSpendCapAction({ enabled: true, capUsd: 0.5 });
    expect(result.error).toBeTruthy();
    expect(setSpendCap).not.toHaveBeenCalled();
  });

  it("rejects an amount above $1000 when enabled", async () => {
    const result = await setSpendCapAction({ enabled: true, capUsd: 1001 });
    expect(result.error).toBeTruthy();
    expect(setSpendCap).not.toHaveBeenCalled();
  });

  it("accepts the exact $1 and $1000 boundaries", async () => {
    (setSpendCap as ReturnType<typeof vi.fn>).mockResolvedValue({ capMicros: 1_000_000, monthSpendMicros: 0 });
    let result = await setSpendCapAction({ enabled: true, capUsd: 1 });
    expect(result).toEqual({});
    (setSpendCap as ReturnType<typeof vi.fn>).mockResolvedValue({ capMicros: 1_000_000_000, monthSpendMicros: 0 });
    result = await setSpendCapAction({ enabled: true, capUsd: 1000 });
    expect(result).toEqual({});
  });
});
