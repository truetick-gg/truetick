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

// Minimal PlayerLists stub for API mock returns.
const stubLists = {
  whitelist: [], ops: [], banned: [], bannedIps: [], online: [],
  whitelistEnforced: false, running: true,
};

// Mock the api module: control getServer so ownsOrAdmin resolves correctly,
// track mutation calls. adminListServers is used in the admin-fallback
// path of getServerForSession — mock it to return empty so it doesn't throw.
const api = {
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
  })),
  getServerPlayers: vi.fn(async () => stubLists),
  setWhitelistEntry: vi.fn(async () => stubLists),
  setOpEntry: vi.fn(async () => stubLists),
  setBanEntry: vi.fn(async () => stubLists),
  setIpBanEntry: vi.fn(async () => stubLists),
  setWhitelistEnforced: vi.fn(async () => stubLists),
  kickPlayer: vi.fn(async () => stubLists),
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
// getServerPlayersAction
// ──────────────────────────────────────────────────────────────────────────────
describe("getServerPlayersAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to getServerPlayers for the owner with the server's accountId", async () => {
    const { getServerPlayersAction } = await import("@/app/actions");
    const r = await getServerPlayersAction("s1");
    expect(r.lists).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.getServerPlayers).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call getServerPlayers", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { getServerPlayersAction } = await import("@/app/actions");
    const r = await getServerPlayersAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.getServerPlayers).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// setWhitelistEntryAction
// ──────────────────────────────────────────────────────────────────────────────
describe("setWhitelistEntryAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("(a) delegates to setWhitelistEntry for the owner with the server's accountId", async () => {
    const { setWhitelistEntryAction } = await import("@/app/actions");
    const r = await setWhitelistEntryAction("s1", "Steve", true);
    expect(r.lists).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.setWhitelistEntry).toHaveBeenCalledWith("s1", "Steve", true, { account: "acc1", userId: "u1" });
  });

  it("(b) rejects non-owners and does not call setWhitelistEntry", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { setWhitelistEntryAction } = await import("@/app/actions");
    const r = await setWhitelistEntryAction("s1", "Steve", true);
    expect(r.error).toBeTruthy();
    expect(api.setWhitelistEntry).not.toHaveBeenCalled();
  });

  it("(c) maps api error to a friendly error string", async () => {
    api.setWhitelistEntry.mockRejectedValueOnce(new Error("unknown Minecraft account"));
    const { setWhitelistEntryAction } = await import("@/app/actions");
    const r = await setWhitelistEntryAction("s1", "FakePlayer99", true);
    expect(r.error).toBeTruthy();
    expect(r.lists).toBeUndefined();
  });

  it("surfaces 'unknown Minecraft account' in error message when api says so", async () => {
    api.setWhitelistEntry.mockRejectedValueOnce(new Error("unknown Minecraft account"));
    const { setWhitelistEntryAction } = await import("@/app/actions");
    const r = await setWhitelistEntryAction("s1", "FakePlayer99", true);
    expect(r.error).toMatch(/unknown minecraft account/i);
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// setOpEntryAction
// ──────────────────────────────────────────────────────────────────────────────
describe("setOpEntryAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to setOpEntry for the owner with the server's accountId", async () => {
    const { setOpEntryAction } = await import("@/app/actions");
    const r = await setOpEntryAction("s1", "Steve", true);
    expect(r.lists).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.setOpEntry).toHaveBeenCalledWith("s1", "Steve", true, { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call setOpEntry", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { setOpEntryAction } = await import("@/app/actions");
    const r = await setOpEntryAction("s1", "Steve", true);
    expect(r.error).toBeTruthy();
    expect(api.setOpEntry).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// kickPlayerAction
// ──────────────────────────────────────────────────────────────────────────────
describe("kickPlayerAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to kickPlayer for the owner with the server's accountId", async () => {
    const { kickPlayerAction } = await import("@/app/actions");
    const r = await kickPlayerAction("s1", "Steve", "You have been kicked");
    expect(r.lists).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.kickPlayer).toHaveBeenCalledWith("s1", "Steve", "You have been kicked", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call kickPlayer", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { kickPlayerAction } = await import("@/app/actions");
    const r = await kickPlayerAction("s1", "Steve", "reason");
    expect(r.error).toBeTruthy();
    expect(api.kickPlayer).not.toHaveBeenCalled();
  });

  it("surfaces 'start the server first' when api says server is not running", async () => {
    api.kickPlayer.mockRejectedValueOnce(new Error("start the server first"));
    const { kickPlayerAction } = await import("@/app/actions");
    const r = await kickPlayerAction("s1", "Steve", "");
    expect(r.error).toMatch(/start the server first/i);
  });

  it("maps generic api error to friendly message", async () => {
    api.kickPlayer.mockRejectedValueOnce(new Error("something broke"));
    const { kickPlayerAction } = await import("@/app/actions");
    const r = await kickPlayerAction("s1", "Steve", "");
    expect(r.error).toBeTruthy();
    expect(r.lists).toBeUndefined();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// setBanEntryAction
// ──────────────────────────────────────────────────────────────────────────────
describe("setBanEntryAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to setBanEntry for the owner", async () => {
    const { setBanEntryAction } = await import("@/app/actions");
    const r = await setBanEntryAction("s1", "Griefer", true, "Griefing");
    expect(r.lists).toBeDefined();
    expect(api.setBanEntry).toHaveBeenCalledWith("s1", "Griefer", true, "Griefing", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { setBanEntryAction } = await import("@/app/actions");
    const r = await setBanEntryAction("s1", "Griefer", true, "");
    expect(r.error).toBeTruthy();
    expect(api.setBanEntry).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// setIpBanEntryAction
// ──────────────────────────────────────────────────────────────────────────────
describe("setIpBanEntryAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to setIpBanEntry for the owner", async () => {
    const { setIpBanEntryAction } = await import("@/app/actions");
    const r = await setIpBanEntryAction("s1", "1.2.3.4", true, "Spam");
    expect(r.lists).toBeDefined();
    expect(api.setIpBanEntry).toHaveBeenCalledWith("s1", "1.2.3.4", true, "Spam", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { setIpBanEntryAction } = await import("@/app/actions");
    const r = await setIpBanEntryAction("s1", "1.2.3.4", true, "");
    expect(r.error).toBeTruthy();
    expect(api.setIpBanEntry).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// setWhitelistEnforcedAction
// ──────────────────────────────────────────────────────────────────────────────
describe("setWhitelistEnforcedAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to setWhitelistEnforced for the owner", async () => {
    const { setWhitelistEnforcedAction } = await import("@/app/actions");
    const r = await setWhitelistEnforcedAction("s1", true);
    expect(r.lists).toBeDefined();
    expect(api.setWhitelistEnforced).toHaveBeenCalledWith("s1", true, { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { setWhitelistEnforcedAction } = await import("@/app/actions");
    const r = await setWhitelistEnforcedAction("s1", true);
    expect(r.error).toBeTruthy();
    expect(api.setWhitelistEnforced).not.toHaveBeenCalled();
  });
});
