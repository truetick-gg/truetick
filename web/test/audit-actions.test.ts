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

const stubEntry = {
  accountId: "acc1", userId: "u1", action: "power.start", detail: "", createdAt: "2026-06-25T10:00:00Z",
};

// Mock the api module.
// adminListServers is used in the admin-fallback path of getServerForSession.
const api = {
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
  })),
  listServerAudit: vi.fn(async () => [stubEntry]),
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
// listServerAuditAction
// ──────────────────────────────────────────────────────────────────────────────
describe("listServerAuditAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to listServerAudit for the owner with the server's accountId", async () => {
    const { listServerAuditAction } = await import("@/app/actions");
    const r = await listServerAuditAction("s1");
    expect(r.entries).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.listServerAudit).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" }, undefined);
  });

  it("passes limit param when provided", async () => {
    const { listServerAuditAction } = await import("@/app/actions");
    const r = await listServerAuditAction("s1", 50);
    expect(r.entries).toBeDefined();
    expect(api.listServerAudit).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" }, 50);
  });

  it("rejects non-owners and does not call listServerAudit", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { listServerAuditAction } = await import("@/app/actions");
    const r = await listServerAuditAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.listServerAudit).not.toHaveBeenCalled();
  });
});
