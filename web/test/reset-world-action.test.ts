import { describe, it, expect, vi, beforeEach } from "vitest";

// `@/app/actions` imports `@/lib/api` which starts with `import "server-only"` —
// stub that guard so the module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock the session module.
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1",
  })),
}));

// Mock the api module — track resetServerWorld call delegation.
// adminListServers is used in the admin-fallback path of getServerForSession.
const api = {
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
  })),
  resetServerWorld: vi.fn(async () => ({ id: "s1", accountId: "acc1", state: "stopped" })),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
};
vi.mock("@/lib/api", () => api);

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { requireSession } from "@/lib/session";

describe("resetServerWorldAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to resetServerWorld for the owner, carrying the acting user", async () => {
    const { resetServerWorldAction } = await import("@/app/actions");
    const r = await resetServerWorldAction("s1");
    expect(r.error).toBeUndefined();
    expect(api.resetServerWorld).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call resetServerWorld", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true, userId: "u2",
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { resetServerWorldAction } = await import("@/app/actions");
    const r = await resetServerWorldAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.resetServerWorld).not.toHaveBeenCalled();
  });

  // R-N4 B7: the reset snapshots the server's files first; on a large world
  // it outlives the request and the API answers 504 — started, not failed.
  it("reports a reset that outlives the request as started, not as an error", async () => {
    api.resetServerWorld.mockRejectedValueOnce(new api.ApiError(504, JSON.stringify({ message: "world reset still running; the server will be usable once it finishes" })));
    const { resetServerWorldAction } = await import("@/app/actions");
    const r = await resetServerWorldAction("s1");
    expect(r).toEqual({ pending: true });
  });

  it("does not call a reset the panel stopped waiting for a failure", async () => {
    api.resetServerWorld.mockRejectedValueOnce(new api.ApiError(408, "Request timed out — the operation may still be running"));
    const { resetServerWorldAction } = await import("@/app/actions");
    const r = await resetServerWorldAction("s1");
    expect(r.error).toMatch(/may still be running; the Audit tab shows how it ended/);
  });

  it("maps a 412 'stop the server' refusal to a friendly message", async () => {
    api.resetServerWorld.mockRejectedValueOnce(new api.ApiError(412, JSON.stringify({ message: "stop the server before resetting its world" })));
    const { resetServerWorldAction } = await import("@/app/actions");
    const r = await resetServerWorldAction("s1");
    expect(r.error).toBe("stop the server before resetting its world");
  });

  // This is the bug this fix-round closed: a member reaches the API (they
  // legitimately belong to the account, ownsOrAdmin passes) and the backend's
  // requireMemberOf(ctx, caller, "owner") refuses with a real 403 — before this
  // fix, the catch only recognized 400/412 and every other status collapsed to
  // "Could not reset world", losing the API's own "owner only" reason.
  it("surfaces the backend's owner-only refusal on 403 instead of the generic fallback", async () => {
    api.resetServerWorld.mockRejectedValueOnce(new api.ApiError(403, JSON.stringify({ message: "owner only" })));
    const { resetServerWorldAction } = await import("@/app/actions");
    const r = await resetServerWorldAction("s1");
    expect(r.error).toBe("owner only");
  });

  it("falls back to a generic message when the error body isn't the expected JSON shape", async () => {
    api.resetServerWorld.mockRejectedValueOnce(new Error("boom"));
    const { resetServerWorldAction } = await import("@/app/actions");
    const r = await resetServerWorldAction("s1");
    expect(r.error).toBe("Could not reset world");
  });
});
