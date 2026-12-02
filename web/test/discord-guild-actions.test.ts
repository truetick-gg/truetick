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

// Mock the api module — track guild-binding call delegation. getServer/adminListServers
// back the ownedServer() ownership gate (same convention as database-actions.test.ts).
const api = {
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
  })),
  createGuildLinkCode: vi.fn(async () => ({ code: "AB12-CD34", expiresInSeconds: 600 })),
  unbindGuildServer: vi.fn(async () => undefined),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
};
vi.mock("@/lib/api", () => api);

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { requireSession } from "@/lib/session";

// ──────────────────────────────────────────────────────────────────────────────
// createGuildLinkCodeAction
// ──────────────────────────────────────────────────────────────────────────────
describe("createGuildLinkCodeAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("mints a code for the owner, scoped to the server's account + server id", async () => {
    const { createGuildLinkCodeAction } = await import("@/app/actions");
    const r = await createGuildLinkCodeAction("s1");
    expect(r.code).toBe("AB12-CD34");
    expect(r.expiresInSeconds).toBe(600);
    expect(r.error).toBeUndefined();
    expect(api.createGuildLinkCode).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "s1");
  });

  it("rejects non-owners and does not call the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { createGuildLinkCodeAction } = await import("@/app/actions");
    const r = await createGuildLinkCodeAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.createGuildLinkCode).not.toHaveBeenCalled();
  });

  it("returns a friendly error when minting fails", async () => {
    api.createGuildLinkCode.mockRejectedValueOnce(new Error("boom"));
    const { createGuildLinkCodeAction } = await import("@/app/actions");
    const r = await createGuildLinkCodeAction("s1");
    expect(r.error).toMatch(/could not create/i);
    expect(r.code).toBeUndefined();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// unbindGuildServerAction
// ──────────────────────────────────────────────────────────────────────────────
describe("unbindGuildServerAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("unbinds for the owner, scoped to the server's account + server id, and revalidates", async () => {
    const cache = await import("next/cache");
    const { unbindGuildServerAction } = await import("@/app/actions");
    const r = await unbindGuildServerAction("s1");
    expect(r.error).toBeUndefined();
    expect(api.unbindGuildServer).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "s1");
    expect(cache.revalidatePath).toHaveBeenCalledWith("/dashboard/servers/s1");
  });

  it("rejects non-owners and does not call the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { unbindGuildServerAction } = await import("@/app/actions");
    const r = await unbindGuildServerAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.unbindGuildServer).not.toHaveBeenCalled();
  });

  it("returns a friendly error when unbind fails", async () => {
    api.unbindGuildServer.mockRejectedValueOnce(new Error("boom"));
    const { unbindGuildServerAction } = await import("@/app/actions");
    const r = await unbindGuildServerAction("s1");
    expect(r.error).toMatch(/could not unbind/i);
  });
});
