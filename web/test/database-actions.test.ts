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

// Stub ServerDatabase for API mock returns.
const stubDatabase = {
  serverId: "s1", dbName: "mcdb_s1", dbUser: "mcuser_s1",
  dbPassword: "secret123", host: "127.0.0.1", port: 3306, present: true,
};

// Mock the api module — track database call delegation.
// adminListServers is used in the admin-fallback path of getServerForSession.
const api = {
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
  })),
  getServerDatabase: vi.fn(async () => stubDatabase),
  createServerDatabase: vi.fn(async () => stubDatabase),
  rotateServerDatabasePassword: vi.fn(async () => stubDatabase),
  dropServerDatabase: vi.fn(async () => ({ ...stubDatabase, present: false, dbName: "", dbUser: "", dbPassword: "" })),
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
// getServerDatabaseAction
// ──────────────────────────────────────────────────────────────────────────────
describe("getServerDatabaseAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to getServerDatabase for the owner with the server's accountId", async () => {
    const { getServerDatabaseAction } = await import("@/app/actions");
    const r = await getServerDatabaseAction("s1");
    expect(r.database).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.getServerDatabase).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call getServerDatabase", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { getServerDatabaseAction } = await import("@/app/actions");
    const r = await getServerDatabaseAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.getServerDatabase).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// createServerDatabaseAction
// ──────────────────────────────────────────────────────────────────────────────
describe("createServerDatabaseAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("(a) delegates to createServerDatabase for the owner with the server's accountId", async () => {
    const { createServerDatabaseAction } = await import("@/app/actions");
    const r = await createServerDatabaseAction("s1");
    expect(r.database).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.createServerDatabase).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("(b) rejects non-owners and does not call createServerDatabase", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { createServerDatabaseAction } = await import("@/app/actions");
    const r = await createServerDatabaseAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.createServerDatabase).not.toHaveBeenCalled();
  });

  it("(c) maps 'already exists' api error to a friendly message", async () => {
    api.createServerDatabase.mockRejectedValueOnce(new Error("database already exists for this server"));
    const { createServerDatabaseAction } = await import("@/app/actions");
    const r = await createServerDatabaseAction("s1");
    expect(r.error).toMatch(/already exists/i);
    expect(r.database).toBeUndefined();
  });

  it("(d) maps generic api error to a friendly error string", async () => {
    api.createServerDatabase.mockRejectedValueOnce(new Error("connection refused"));
    const { createServerDatabaseAction } = await import("@/app/actions");
    const r = await createServerDatabaseAction("s1");
    expect(r.error).toBeTruthy();
    expect(r.database).toBeUndefined();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// rotateServerDatabasePasswordAction
// ──────────────────────────────────────────────────────────────────────────────
describe("rotateServerDatabasePasswordAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to rotateServerDatabasePassword for the owner with the server's accountId", async () => {
    const { rotateServerDatabasePasswordAction } = await import("@/app/actions");
    const r = await rotateServerDatabasePasswordAction("s1");
    expect(r.database).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.rotateServerDatabasePassword).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call rotateServerDatabasePassword", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { rotateServerDatabasePasswordAction } = await import("@/app/actions");
    const r = await rotateServerDatabasePasswordAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.rotateServerDatabasePassword).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// dropServerDatabaseAction
// ──────────────────────────────────────────────────────────────────────────────
describe("dropServerDatabaseAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("(a) delegates to dropServerDatabase for the owner with the server's accountId", async () => {
    const { dropServerDatabaseAction } = await import("@/app/actions");
    const r = await dropServerDatabaseAction("s1");
    expect(r.database).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.dropServerDatabase).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("(b) rejects non-owners and does not call dropServerDatabase", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { dropServerDatabaseAction } = await import("@/app/actions");
    const r = await dropServerDatabaseAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.dropServerDatabase).not.toHaveBeenCalled();
  });

  it("(c) maps generic api error to a friendly error string", async () => {
    api.dropServerDatabase.mockRejectedValueOnce(new Error("database not found"));
    const { dropServerDatabaseAction } = await import("@/app/actions");
    const r = await dropServerDatabaseAction("s1");
    expect(r.error).toBeTruthy();
    expect(r.database).toBeUndefined();
  });
});
