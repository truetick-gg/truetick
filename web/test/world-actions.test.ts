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

// Stub worlds for API mock returns.
const stubWorld1 = { name: "world", active: true };
const stubWorld2 = { name: "world_nether", active: false };
const stubWorldList = { worlds: [stubWorld1, stubWorld2], activeName: "world", activeMissing: false };

const stubServer = {
  id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
};

// Mock the api module — track world call delegation.
// adminListServers is used in the admin-fallback path of getServerForSession.
const api = {
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
  })),
  listServerWorlds: vi.fn(async () => stubWorldList),
  setActiveWorld: vi.fn(async () => stubServer),
  deleteServerWorld: vi.fn(async () => stubWorldList),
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
// listServerWorldsAction
// ──────────────────────────────────────────────────────────────────────────────
describe("listServerWorldsAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to listServerWorlds for the owner with the server's accountId", async () => {
    const { listServerWorldsAction } = await import("@/app/actions");
    const r = await listServerWorldsAction("s1");
    expect(r.list).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.listServerWorlds).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call listServerWorlds", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { listServerWorldsAction } = await import("@/app/actions");
    const r = await listServerWorldsAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.listServerWorlds).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// setActiveWorldAction
// ──────────────────────────────────────────────────────────────────────────────
describe("setActiveWorldAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("(a) delegates to setActiveWorld for the owner with the server's accountId", async () => {
    const { setActiveWorldAction } = await import("@/app/actions");
    const r = await setActiveWorldAction("s1", "world_nether");
    expect(r.server).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.setActiveWorld).toHaveBeenCalledWith("s1", "world_nether", { account: "acc1", userId: "u1" });
  });

  it("(b) rejects non-owners and does not call setActiveWorld", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { setActiveWorldAction } = await import("@/app/actions");
    const r = await setActiveWorldAction("s1", "world_nether");
    expect(r.error).toBeTruthy();
    expect(api.setActiveWorld).not.toHaveBeenCalled();
  });

  it("(c) maps 'no such world' api error to a friendly error string", async () => {
    api.setActiveWorld.mockRejectedValueOnce(new Error("no such world"));
    const { setActiveWorldAction } = await import("@/app/actions");
    const r = await setActiveWorldAction("s1", "nonexistent");
    expect(r.error).toMatch(/world not found/i);
    expect(r.server).toBeUndefined();
  });

  it("(d) maps 'stop the server' api error to a friendly error string", async () => {
    api.setActiveWorld.mockRejectedValueOnce(new Error("stop the server first"));
    const { setActiveWorldAction } = await import("@/app/actions");
    const r = await setActiveWorldAction("s1", "world");
    expect(r.error).toMatch(/stop the server/i);
    expect(r.server).toBeUndefined();
  });

  it("(e) maps generic api error to a friendly error string", async () => {
    api.setActiveWorld.mockRejectedValueOnce(new Error("something broke"));
    const { setActiveWorldAction } = await import("@/app/actions");
    const r = await setActiveWorldAction("s1", "world");
    expect(r.error).toBeTruthy();
    expect(r.server).toBeUndefined();
  });

  it("(f) surfaces the backend's owner-only refusal on 403 instead of the generic fallback", async () => {
    api.setActiveWorld.mockRejectedValueOnce(new api.ApiError(403, JSON.stringify({ message: "owner only" })));
    const { setActiveWorldAction } = await import("@/app/actions");
    const r = await setActiveWorldAction("s1", "world");
    expect(r.error).toBe("owner only");
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// deleteServerWorldAction
// ──────────────────────────────────────────────────────────────────────────────
describe("deleteServerWorldAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("(a) delegates to deleteServerWorld for the owner with the server's accountId", async () => {
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.list).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.deleteServerWorld).toHaveBeenCalledWith("s1", "world_nether", { account: "acc1", userId: "u1" });
  });

  it("(b) rejects non-owners and does not call deleteServerWorld", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.error).toBeTruthy();
    expect(api.deleteServerWorld).not.toHaveBeenCalled();
  });

  // R-N4 B7: a deletion snapshotted first can outlive the request — 504,
  // started, no list and no error.
  it("reports a deletion that outlives the request as started, with no list", async () => {
    api.deleteServerWorld.mockRejectedValueOnce(new api.ApiError(504, JSON.stringify({ message: "world deletion still running" })));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r).toEqual({ pending: true });
  });

  it("says a deletion finished when only the list after it failed", async () => {
    api.deleteServerWorld.mockRejectedValueOnce(new api.ApiError(503, JSON.stringify({ code: 14, message: "the world was deleted, but the list could not be loaded — reload the page" })));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.error).toBe("the world was deleted, but the list could not be loaded — reload the page");
  });

  it("does not call a deletion the panel stopped waiting for a failure", async () => {
    api.deleteServerWorld.mockRejectedValueOnce(new api.ApiError(408, "Request timed out — the operation may still be running"));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.error).toMatch(/may still be running; the Audit tab shows how it ended/);
  });

  it("(c) maps 'cannot delete the active world' api error to a friendly error string", async () => {
    api.deleteServerWorld.mockRejectedValueOnce(new Error("cannot delete the active world"));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world");
    expect(r.error).toMatch(/cannot delete the active world/i);
    expect(r.list).toBeUndefined();
  });

  it("(d) maps 'no such world' api error to a friendly error string", async () => {
    api.deleteServerWorld.mockRejectedValueOnce(new Error("no such world"));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "nonexistent");
    expect(r.error).toMatch(/world not found/i);
    expect(r.list).toBeUndefined();
  });

  it("(e) maps 'stop the server' api error to a friendly error string", async () => {
    api.deleteServerWorld.mockRejectedValueOnce(new Error("stop the server first"));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.error).toMatch(/stop the server/i);
    expect(r.list).toBeUndefined();
  });

  it("(f) maps generic api error to a friendly error string", async () => {
    api.deleteServerWorld.mockRejectedValueOnce(new Error("something broke"));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.error).toBeTruthy();
    expect(r.list).toBeUndefined();
  });

  it("(g) surfaces the backend's owner-only refusal on 403 instead of the generic fallback", async () => {
    api.deleteServerWorld.mockRejectedValueOnce(new api.ApiError(403, JSON.stringify({ message: "owner only" })));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.error).toBe("owner only");
  });

  // R-N4 B2: a delete refused because a backup, restore or another world change
  // holds the server says so — "Could not update world" gave no reason, while
  // the help promises the reason shows next to the world.
  it("(h) shows the op-guard's busy answer, not the generic fallback", async () => {
    const busy = "a backup, restore, rename or world change is already running for this server — try again when it finishes";
    api.deleteServerWorld.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 9, message: busy })));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.error).toBe(busy);
    expect(r.list).toBeUndefined();
  });

  // Matched by the gRPC code, not the wording: the busy text changed three times
  // while B2 was built, and a reworded refusal must still reach the owner.
  it("(i) shows any FailedPrecondition refusal in the API's words", async () => {
    const reworded = "another operation is using this server right now";
    api.deleteServerWorld.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 9, message: reworded })));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.error).toBe(reworded);
  });

  it("(j) keeps the generic fallback for other 400s", async () => {
    api.deleteServerWorld.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 3, message: "invalid world name" })));
    const { deleteServerWorldAction } = await import("@/app/actions");
    const r = await deleteServerWorldAction("s1", "world_nether");
    expect(r.error).toBe("Could not update world");
  });
});
