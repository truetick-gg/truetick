import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock session: owner role by default (setServerPlanAction is owner-gated).
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
}));

// Mock the api module — inline factory (no external const) avoids a TDZ
// hazard: static imports below are hoisted above any local `const`, so a
// factory closing over an outer variable would read it before init.
// getServer's returned `plan` drives the free-to-paid-conversion decision.
vi.mock("@/lib/api", () => ({
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped", plan: "free",
  })),
  setServerPlan: vi.fn(async () => ({})),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
}));

// Track trackServerEvent calls (Task A4: free-to-paid-conversion).
vi.mock("@/lib/analytics", () => ({ trackServerEvent: vi.fn() }));

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { setServerPlanAction } from "@/app/actions";
import { getServer, setServerPlan } from "@/lib/api";
import { trackServerEvent } from "@/lib/analytics";

describe("setServerPlanAction — free-to-paid-conversion tracking (Task A4)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("tracks free-to-paid-conversion when switching a free server to metered", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped", plan: "free",
    });
    const r = await setServerPlanAction("s1", "metered");
    expect(r.error).toBeUndefined();
    expect(trackServerEvent).toHaveBeenCalledWith("free-to-paid-conversion", expect.any(String));
  });

  it("tracks free-to-paid-conversion when switching a free server to flat", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped", plan: "free",
    });
    const r = await setServerPlanAction("s1", "flat");
    expect(r.error).toBeUndefined();
    expect(trackServerEvent).toHaveBeenCalledWith("free-to-paid-conversion", expect.any(String));
  });

  it("does NOT track free-to-paid-conversion switching between metered and flat (never free)", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped", plan: "metered",
    });
    const r = await setServerPlanAction("s1", "flat");
    expect(r.error).toBeUndefined();
    expect(trackServerEvent).not.toHaveBeenCalledWith("free-to-paid-conversion", expect.any(String));
  });

  it("does NOT track free-to-paid-conversion when the API call fails", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped", plan: "free",
    });
    (setServerPlan as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("boom"));
    const r = await setServerPlanAction("s1", "metered");
    expect(r.error).toBeTruthy();
    expect(trackServerEvent).not.toHaveBeenCalledWith("free-to-paid-conversion", expect.any(String));
  });

  it("does NOT track when the caller does not own the server", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc2", hostname: "h", container: "c", addr: "", state: "stopped", plan: "free",
    });
    const r = await setServerPlanAction("s1", "metered");
    expect(r.error).toBeTruthy();
    expect(setServerPlan).not.toHaveBeenCalled();
    expect(trackServerEvent).not.toHaveBeenCalledWith("free-to-paid-conversion", expect.any(String));
  });
});
