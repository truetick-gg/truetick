import { describe, it, expect, vi, beforeEach } from "vitest";

// `@/app/actions` imports `@/lib/api` which starts with `import "server-only"` —
// stub that guard so the module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock the session module (pattern mirrors public-status-action.test.ts).
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1",
  })),
}));

// Mock the api module: control getServer so ownsOrAdmin resolves correctly,
// and track setWakeOnJoin calls. adminListServers is used in the admin-fallback
// path of getServerForSession — mock it to return empty so it doesn't throw.
vi.mock("@/lib/api", () => ({
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
  })),
  setWakeOnJoin: vi.fn(async () => ({})),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
}));

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { setWakeOnJoinAction } from "@/app/actions";
import { setWakeOnJoin, getServer } from "@/lib/api";
import { requireSession } from "@/lib/session";

describe("setWakeOnJoinAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("rejects when caller does not own the server", async () => {
    // Session belongs to acc2, server belongs to acc1 → ownsOrAdmin = false.
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc2", email: "b@b.c", role: "user", emailVerified: true,
    });
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const r = await setWakeOnJoinAction("s1", false);
    expect(r.error).toBeTruthy();
    expect(setWakeOnJoin).not.toHaveBeenCalled();
  });

  it("calls the API for an owner", async () => {
    // Default session: accountId acc1, same as server.accountId acc1 → ownsOrAdmin = true.
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const r = await setWakeOnJoinAction("s1", false);
    expect(r.error).toBeUndefined();
    expect(setWakeOnJoin).toHaveBeenCalledWith("s1", false, { account: "acc1", userId: "u1" });
  });

  it("returns a friendly error when the API call fails", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    (setWakeOnJoin as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("network error"));
    const r = await setWakeOnJoinAction("s1", true);
    expect(r.error).toBeTruthy();
  });
});
