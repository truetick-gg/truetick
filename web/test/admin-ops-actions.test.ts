import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock session — starts as non-admin "user"; individual tests override via mockResolvedValueOnce.
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({ accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "member" })),
}));

// Mock the api module — factory form (no external variable) so hoisting works.
vi.mock("@/lib/api", () => ({
  adminResizeServerRam: vi.fn(),
  adminServerPower: vi.fn(),
  adminSetServerPlan: vi.fn(),
  adminSetServerVersion: vi.fn(),
  adminSetAccountFrozen: vi.fn(),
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

import {
  adminResizeRamAction,
  adminPowerAction,
  adminSetPlanAction,
  adminSetVersionAction,
  adminSetFrozenAction,
} from "@/app/actions";
import {
  adminResizeServerRam,
  adminServerPower,
  adminSetServerPlan,
  adminSetServerVersion,
  adminSetAccountFrozen,
  ApiError,
} from "@/lib/api";
import { requireSession } from "@/lib/session";

const asAdmin = () => (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
  accountId: "admin-acc", email: "admin@test.com", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-admin", memberRole: "member",
});

describe("admin ops actions", () => {
  beforeEach(() => vi.clearAllMocks());

  describe("adminResizeRamAction", () => {
    it("rejects non-admin", async () => {
      const r = await adminResizeRamAction("srv1", 4096);
      expect(r).toEqual({ error: "Not allowed" });
      expect(adminResizeServerRam).not.toHaveBeenCalled();
    });
    it("admin resizes and scopes to the admin's own session account", async () => {
      asAdmin();
      (adminResizeServerRam as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "srv1", ramMb: 4096 });
      const r = await adminResizeRamAction("srv1", 4096);
      expect(r).toEqual({});
      expect(adminResizeServerRam).toHaveBeenCalledWith("srv1", 4096, { account: "admin-acc", userId: "u-admin" });
    });
    it("surfaces the backend's honest FailedPrecondition message verbatim", async () => {
      asAdmin();
      (adminResizeServerRam as ReturnType<typeof vi.fn>).mockRejectedValue(
        new ApiError(400, '{"code":9,"message":"does not fit on node na-1: 2048 MB / 1.0 cores free (need 4096 MB / 2.0 cores)"}'),
      );
      const r = await adminResizeRamAction("srv1", 4096);
      expect(r.error).toBe("does not fit on node na-1: 2048 MB / 1.0 cores free (need 4096 MB / 2.0 cores)");
    });
  });

  describe("adminPowerAction", () => {
    it("rejects non-admin", async () => {
      const r = await adminPowerAction("srv1", "start");
      expect(r).toEqual({ error: "Not allowed" });
      expect(adminServerPower).not.toHaveBeenCalled();
    });
    it("admin changes power state scoped to the admin's own session account", async () => {
      asAdmin();
      (adminServerPower as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "srv1", state: "starting" });
      const r = await adminPowerAction("srv1", "start");
      expect(r).toEqual({});
      expect(adminServerPower).toHaveBeenCalledWith("srv1", "start", { account: "admin-acc", userId: "u-admin" });
    });
    it("surfaces the backend's frozen-account message verbatim", async () => {
      asAdmin();
      (adminServerPower as ReturnType<typeof vi.fn>).mockRejectedValue(
        new ApiError(400, '{"code":9,"message":"account is frozen — unfreeze first"}'),
      );
      const r = await adminPowerAction("srv1", "start");
      expect(r.error).toBe("account is frozen — unfreeze first");
    });
    it("falls back to a generic message when the error body isn't the expected JSON shape", async () => {
      asAdmin();
      (adminServerPower as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("boom"));
      const r = await adminPowerAction("srv1", "start");
      expect(r).toEqual({ error: "Could not change power state" });
    });
  });

  describe("adminSetPlanAction", () => {
    it("rejects non-admin", async () => {
      const r = await adminSetPlanAction("srv1", "flat");
      expect(r).toEqual({ error: "Not allowed" });
      expect(adminSetServerPlan).not.toHaveBeenCalled();
    });
    it("admin sets plan scoped to the admin's own session account", async () => {
      asAdmin();
      (adminSetServerPlan as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "srv1", plan: "flat" });
      const r = await adminSetPlanAction("srv1", "flat");
      expect(r).toEqual({});
      expect(adminSetServerPlan).toHaveBeenCalledWith("srv1", "flat", { account: "admin-acc", userId: "u-admin" });
    });
    it("surfaces the backend's message verbatim on failure", async () => {
      asAdmin();
      (adminSetServerPlan as ReturnType<typeof vi.fn>).mockRejectedValue(
        new ApiError(400, '{"code":9,"message":"cannot switch a running server to flat mid-cycle"}'),
      );
      const r = await adminSetPlanAction("srv1", "flat");
      expect(r.error).toBe("cannot switch a running server to flat mid-cycle");
    });
  });

  describe("adminSetVersionAction", () => {
    it("rejects non-admin", async () => {
      const r = await adminSetVersionAction("srv1", "PAPER", "1.21.1");
      expect(r).toEqual({ error: "Not allowed" });
      expect(adminSetServerVersion).not.toHaveBeenCalled();
    });
    it("admin sets version scoped to the admin's own session account", async () => {
      asAdmin();
      (adminSetServerVersion as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "srv1", type: "PAPER", version: "1.21.1" });
      const r = await adminSetVersionAction("srv1", "PAPER", "1.21.1");
      expect(r).toEqual({});
      expect(adminSetServerVersion).toHaveBeenCalledWith("srv1", "PAPER", "1.21.1", { account: "admin-acc", userId: "u-admin" });
    });
    it("surfaces the backend's message verbatim on failure", async () => {
      asAdmin();
      (adminSetServerVersion as ReturnType<typeof vi.fn>).mockRejectedValue(
        new ApiError(400, '{"code":9,"message":"modded servers need at least 4096 MB RAM"}'),
      );
      const r = await adminSetVersionAction("srv1", "FORGE", "1.20.1");
      expect(r.error).toBe("modded servers need at least 4096 MB RAM");
    });
  });

  describe("adminSetFrozenAction", () => {
    it("rejects non-admin", async () => {
      const r = await adminSetFrozenAction("acc1", true, "chargeback");
      expect(r).toEqual({ error: "Not allowed" });
      expect(adminSetAccountFrozen).not.toHaveBeenCalled();
    });
    it("admin freezes and passes through the response scoped to the admin's own session account", async () => {
      asAdmin();
      (adminSetAccountFrozen as ReturnType<typeof vi.fn>).mockResolvedValue({ frozen: true, serversStopped: 2 });
      const r = await adminSetFrozenAction("acc1", true, "chargeback");
      expect(r).toEqual({ frozen: true, serversStopped: 2 });
      expect(adminSetAccountFrozen).toHaveBeenCalledWith("acc1", true, "chargeback", { account: "admin-acc", userId: "u-admin" });
    });
    it("surfaces the backend's message verbatim on failure (e.g. reason required)", async () => {
      asAdmin();
      (adminSetAccountFrozen as ReturnType<typeof vi.fn>).mockRejectedValue(
        new ApiError(400, '{"code":3,"message":"reason is required when freezing"}'),
      );
      const r = await adminSetFrozenAction("acc1", true, "");
      expect(r.error).toBe("reason is required when freezing");
    });
  });
});
