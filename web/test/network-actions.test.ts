import { describe, it, expect, vi, beforeEach } from "vitest";

// Server-networks (phase 1d, task 2). Fix wave 1 (Important review finding,
// admin-support parity): createNetworkAction/attachServerAction/detachServerAction
// resolve the server's OWNER account via getServerForSession (same helper
// resizeServerAction/unbindGuildServerAction use) and send srv.accountId — NOT
// session.accountId — to the api client. This mirrors every other id-carrying
// owner-action in this file: requireMemberOf on the backend (internal/api/caller.go)
// has no admin bypass (caller's x-account-id must equal accountID exactly), so an
// admin helping a client on THEIR server page must have the panel send the
// CLIENT's account, not the admin's own — getServerForSession's 404-then-
// adminListServers fallback is what makes that possible.
// deleteNetworkAction has no serverId to resolve an owner through, so it stays
// self-service-only (session.accountId) — see the comment on that function.

vi.mock("server-only", () => ({}));

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
}));

// getServer/adminListServers back getServerForSession's ownership resolution
// (same convention as resize-action.test.ts / discord-guild-actions.test.ts).
// Default getServer echoes a FIXED owner ("acc1") regardless of which account
// id it's called with — so a mismatched session account trips ownsOrAdmin
// without needing per-test overrides.
vi.mock("@/lib/api", () => ({
  createNetwork: vi.fn(),
  deleteNetwork: vi.fn(),
  attachServerToNetwork: vi.fn(),
  detachServerFromNetwork: vi.fn(),
  attachProxyToNetwork: vi.fn(),
  setNetworkAuthMode: vi.fn(),
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
  })),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) { super(msg); }
  },
}));

vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn(), delete: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import {
  createNetworkAction, deleteNetworkAction, attachServerAction, detachServerAction, attachProxyAction,
  setNetworkAuthModeAction,
} from "@/app/actions";
import {
  createNetwork, deleteNetwork, attachServerToNetwork, detachServerFromNetwork, attachProxyToNetwork,
  setNetworkAuthMode, getServer, adminListServers, ApiError,
} from "@/lib/api";
import { requireSession } from "@/lib/session";
import { revalidatePath } from "next/cache";

const ADMIN_SESSION = {
  accountId: "admin-acc", email: "admin@test.com", role: "admin", emailVerified: true,
  sessionEpoch: 0, userId: "u-admin", memberRole: "member",
};

describe("createNetworkAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("without a valid session, rejects and never calls the api client", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("redirect:/login"));
    await expect(createNetworkAction("proxy1")).rejects.toThrow();
    expect(createNetwork).not.toHaveBeenCalled();
  });

  it("owner acting on their own proxy: resolves and sends the owner's accountId", async () => {
    (createNetwork as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "net1", proxyServerId: "proxy1", region: "na", createdAt: "t",
    });
    const r = await createNetworkAction("proxy1");
    expect(r.error).toBeUndefined();
    expect(r.network?.id).toBe("net1");
    expect(createNetwork).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "proxy1");
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard/servers/proxy1");
  });

  it("admin on another account's proxy (support workflow): resolves via getServerForSession's admin fallback and sends the OWNER's accountId, not the admin's", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ADMIN_SESSION);
    // First lookup is with the admin's own account (x-account-id) -> backend
    // masks the cross-tenant mismatch as NotFound, same as a real foreign id.
    (getServer as ReturnType<typeof vi.fn>)
      .mockRejectedValueOnce(new (ApiError as any)(404, JSON.stringify({ message: 'server "proxy1" not found' })))
      .mockResolvedValueOnce({ id: "proxy1", accountId: "acc-owner", hostname: "h", container: "c", addr: "", state: "running" });
    (adminListServers as ReturnType<typeof vi.fn>).mockResolvedValueOnce([
      { server: { id: "proxy1", accountId: "acc-owner" } },
    ]);
    (createNetwork as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "net1", proxyServerId: "proxy1", region: "na", createdAt: "t",
    });
    const r = await createNetworkAction("proxy1");
    expect(r.error).toBeUndefined();
    expect(createNetwork).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-admin" }, "proxy1");
    expect(createNetwork).not.toHaveBeenCalledWith({ account: "admin-acc", userId: "u-admin" }, "proxy1");
  });

  it("rejects when the caller (non-admin) does not own the proxy server, without calling the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
      sessionEpoch: 0, userId: "u2", memberRole: "owner",
    });
    const r = await createNetworkAction("proxy1");
    expect(r.error).toBeTruthy();
    expect(createNetwork).not.toHaveBeenCalled();
  });

  it("surfaces the backend's honest refusal text on ApiError", async () => {
    (createNetwork as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new (ApiError as any)(400, JSON.stringify({ message: "proxy_server_id must be a VELOCITY server" })),
    );
    const r = await createNetworkAction("proxy1");
    expect(r.error).toBe("proxy_server_id must be a VELOCITY server");
  });

  it("falls back to a friendly error on a non-ApiError failure", async () => {
    (createNetwork as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("network error"));
    const r = await createNetworkAction("proxy1");
    expect(r.error).toBeTruthy();
  });
});

describe("deleteNetworkAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("without a valid session, rejects and never calls the api client", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("redirect:/login"));
    await expect(deleteNetworkAction("net1")).rejects.toThrow();
    expect(deleteNetwork).not.toHaveBeenCalled();
  });

  it("with a session, calls the api client with session.accountId (self-service only — no serverId to resolve an owner through)", async () => {
    (deleteNetwork as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await deleteNetworkAction("net1");
    expect(r.error).toBeUndefined();
    expect(deleteNetwork).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "net1");
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard");
  });

  it("an admin session still sends its OWN accountId (no owner-resolution path exists here) — documents the deliberate self-service-only scope", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ADMIN_SESSION);
    (deleteNetwork as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await deleteNetworkAction("net1");
    expect(r.error).toBeUndefined();
    expect(deleteNetwork).toHaveBeenCalledWith({ account: "admin-acc", userId: "u-admin" }, "net1");
  });

  it("surfaces the backend's honest refusal text on ApiError", async () => {
    (deleteNetwork as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new (ApiError as any)(403, JSON.stringify({ message: "owner only" })),
    );
    const r = await deleteNetworkAction("net1");
    expect(r.error).toBe("owner only");
  });
});

describe("attachServerAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("without a valid session, rejects and never calls the api client", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("redirect:/login"));
    await expect(attachServerAction("net1", "s1", false)).rejects.toThrow();
    expect(attachServerToNetwork).not.toHaveBeenCalled();
  });

  it("owner acting on their own server: resolves and sends the owner's accountId, threads private through", async () => {
    (attachServerToNetwork as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "s1", hostname: "h", container: "c", addr: "", state: "running", networkId: "net1",
    });
    const r = await attachServerAction("net1", "s1", true);
    expect(r.error).toBeUndefined();
    expect(r.server?.id).toBe("s1");
    expect(attachServerToNetwork).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "net1", "s1", true);
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard/servers/s1");
  });

  it("admin on another account's server (support workflow): sends the OWNER's accountId, not the admin's", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ADMIN_SESSION);
    (getServer as ReturnType<typeof vi.fn>)
      .mockRejectedValueOnce(new (ApiError as any)(404, JSON.stringify({ message: 'server "s1" not found' })))
      .mockResolvedValueOnce({ id: "s1", accountId: "acc-owner", hostname: "h", container: "c", addr: "", state: "running" });
    (adminListServers as ReturnType<typeof vi.fn>).mockResolvedValueOnce([
      { server: { id: "s1", accountId: "acc-owner" } },
    ]);
    (attachServerToNetwork as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "s1", hostname: "h", container: "c", addr: "", state: "running", networkId: "net1",
    });
    const r = await attachServerAction("net1", "s1", false);
    expect(r.error).toBeUndefined();
    expect(attachServerToNetwork).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-admin" }, "net1", "s1", false);
    expect(attachServerToNetwork).not.toHaveBeenCalledWith({ account: "admin-acc", userId: "u-admin" }, "net1", "s1", false);
  });

  it("rejects when the caller (non-admin) does not own the server, without calling the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
      sessionEpoch: 0, userId: "u2", memberRole: "owner",
    });
    const r = await attachServerAction("net1", "s1", false);
    expect(r.error).toBeTruthy();
    expect(attachServerToNetwork).not.toHaveBeenCalled();
  });

  it("surfaces the backend's honest refusal text on ApiError", async () => {
    (attachServerToNetwork as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new (ApiError as any)(412, JSON.stringify({ message: "network members must run on the proxy's node in this phase" })),
    );
    const r = await attachServerAction("net1", "s1", false);
    expect(r.error).toBe("network members must run on the proxy's node in this phase");
  });
});

// Multi-region networks (task 12). attachProxyAction grows a network into a
// new region by adding an owned VELOCITY server as networkId's proxy for its
// own node — the ownership-resolution shape mirrors attachServerAction
// exactly (the server being attached IS the proxy this time).
describe("attachProxyAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("without a valid session, rejects and never calls the api client", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("redirect:/login"));
    await expect(attachProxyAction("net1", "px-eu")).rejects.toThrow();
    expect(attachProxyToNetwork).not.toHaveBeenCalled();
  });

  it("owner acting on their own proxy: resolves and sends the owner's accountId", async () => {
    (attachProxyToNetwork as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "net1", proxyServerId: "px-na", region: "na", createdAt: "t", proxyServerIds: ["px-na", "px-eu"],
    });
    const r = await attachProxyAction("net1", "px-eu");
    expect(r.error).toBeUndefined();
    expect(r.network?.proxyServerIds).toEqual(["px-na", "px-eu"]);
    expect(attachProxyToNetwork).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "net1", "px-eu");
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard/servers/px-eu");
  });

  it("admin on another account's proxy (support workflow): sends the OWNER's accountId, not the admin's", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ADMIN_SESSION);
    (getServer as ReturnType<typeof vi.fn>)
      .mockRejectedValueOnce(new (ApiError as any)(404, JSON.stringify({ message: 'server "px-eu" not found' })))
      .mockResolvedValueOnce({ id: "px-eu", accountId: "acc-owner", hostname: "h", container: "c", addr: "", state: "running" });
    (adminListServers as ReturnType<typeof vi.fn>).mockResolvedValueOnce([
      { server: { id: "px-eu", accountId: "acc-owner" } },
    ]);
    (attachProxyToNetwork as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "net1", proxyServerId: "px-na", region: "na", createdAt: "t", proxyServerIds: ["px-na", "px-eu"],
    });
    const r = await attachProxyAction("net1", "px-eu");
    expect(r.error).toBeUndefined();
    expect(attachProxyToNetwork).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-admin" }, "net1", "px-eu");
    expect(attachProxyToNetwork).not.toHaveBeenCalledWith({ account: "admin-acc", userId: "u-admin" }, "net1", "px-eu");
  });

  it("rejects when the caller (non-admin) does not own the proxy server, without calling the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
      sessionEpoch: 0, userId: "u2", memberRole: "owner",
    });
    const r = await attachProxyAction("net1", "px-eu");
    expect(r.error).toBeTruthy();
    expect(attachProxyToNetwork).not.toHaveBeenCalled();
  });

  it("surfaces the backend's honest refusal text on ApiError", async () => {
    (attachProxyToNetwork as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new (ApiError as any)(409, JSON.stringify({ message: "proxy already belongs to another network" })),
    );
    const r = await attachProxyAction("net1", "px-eu");
    expect(r.error).toBe("proxy already belongs to another network");
  });

  it("falls back to a friendly error on a non-ApiError failure", async () => {
    (attachProxyToNetwork as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("network error"));
    const r = await attachProxyAction("net1", "px-eu");
    expect(r.error).toBeTruthy();
  });
});

// Task 8: SetNetworkAuthMode has no server id of its own (it's a network
// property) — the ownership-resolution shape mirrors attachProxyAction
// exactly, resolving through the proxy the caller supplies alongside
// networkId. The backend's own requireMemberOf(ctx, caller, "owner") is the
// real enforcement for the owner-only rule; the panel surfaces whatever it
// says rather than re-implementing the role check client-side.
describe("setNetworkAuthModeAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("without a valid session, rejects and never calls the api client", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("redirect:/login"));
    await expect(setNetworkAuthModeAction("net1", "px-eu", "offline")).rejects.toThrow();
    expect(setNetworkAuthMode).not.toHaveBeenCalled();
  });

  it("owner acting on their own proxy: resolves and sends the owner's accountId", async () => {
    (setNetworkAuthMode as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "net1", proxyServerId: "px-eu", region: "na", createdAt: "t", proxyServerIds: ["px-eu"],
      authMode: "offline", configChangedAt: "t2",
    });
    const r = await setNetworkAuthModeAction("net1", "px-eu", "offline");
    expect(r.error).toBeUndefined();
    expect(r.network?.authMode).toBe("offline");
    expect(setNetworkAuthMode).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "net1", "offline");
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard/servers/px-eu");
  });

  it("admin on another account's proxy (support workflow): sends the OWNER's accountId, not the admin's", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ADMIN_SESSION);
    (getServer as ReturnType<typeof vi.fn>)
      .mockRejectedValueOnce(new (ApiError as any)(404, JSON.stringify({ message: 'server "px-eu" not found' })))
      .mockResolvedValueOnce({ id: "px-eu", accountId: "acc-owner", hostname: "h", container: "c", addr: "", state: "running" });
    (adminListServers as ReturnType<typeof vi.fn>).mockResolvedValueOnce([
      { server: { id: "px-eu", accountId: "acc-owner" } },
    ]);
    (setNetworkAuthMode as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "net1", proxyServerId: "px-eu", region: "na", createdAt: "t", proxyServerIds: ["px-eu"],
      authMode: "offline", configChangedAt: "t2",
    });
    const r = await setNetworkAuthModeAction("net1", "px-eu", "offline");
    expect(r.error).toBeUndefined();
    expect(setNetworkAuthMode).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-admin" }, "net1", "offline");
    expect(setNetworkAuthMode).not.toHaveBeenCalledWith({ account: "admin-acc", userId: "u-admin" }, "net1", "offline");
  });

  it("rejects when the caller (non-admin) does not own the proxy server, without calling the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
      sessionEpoch: 0, userId: "u2", memberRole: "owner",
    });
    const r = await setNetworkAuthModeAction("net1", "px-eu", "offline");
    expect(r.error).toBeTruthy();
    expect(setNetworkAuthMode).not.toHaveBeenCalled();
  });

  // The backend's requireMemberOf(ctx, caller, "owner") — the panel does not
  // duplicate the role gate, it surfaces this message unchanged.
  it("surfaces the backend's honest refusal text on ApiError (e.g. a non-owner member)", async () => {
    (setNetworkAuthMode as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new (ApiError as any)(403, JSON.stringify({ message: "requires owner role" })),
    );
    const r = await setNetworkAuthModeAction("net1", "px-eu", "offline");
    expect(r.error).toBe("requires owner role");
  });

  it("falls back to a friendly error on a non-ApiError failure", async () => {
    (setNetworkAuthMode as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("network error"));
    const r = await setNetworkAuthModeAction("net1", "px-eu", "offline");
    expect(r.error).toBeTruthy();
  });
});

describe("detachServerAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("without a valid session, rejects and never calls the api client", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("redirect:/login"));
    await expect(detachServerAction("net1", "s1")).rejects.toThrow();
    expect(detachServerFromNetwork).not.toHaveBeenCalled();
  });

  it("owner acting on their own server: resolves and sends the owner's accountId", async () => {
    (detachServerFromNetwork as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "s1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const r = await detachServerAction("net1", "s1");
    expect(r.error).toBeUndefined();
    expect(detachServerFromNetwork).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "net1", "s1");
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard/servers/s1");
  });

  it("admin on another account's server (support workflow): sends the OWNER's accountId, not the admin's", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ADMIN_SESSION);
    (getServer as ReturnType<typeof vi.fn>)
      .mockRejectedValueOnce(new (ApiError as any)(404, JSON.stringify({ message: 'server "s1" not found' })))
      .mockResolvedValueOnce({ id: "s1", accountId: "acc-owner", hostname: "h", container: "c", addr: "", state: "running" });
    (adminListServers as ReturnType<typeof vi.fn>).mockResolvedValueOnce([
      { server: { id: "s1", accountId: "acc-owner" } },
    ]);
    (detachServerFromNetwork as ReturnType<typeof vi.fn>).mockResolvedValue({
      id: "s1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const r = await detachServerAction("net1", "s1");
    expect(r.error).toBeUndefined();
    expect(detachServerFromNetwork).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-admin" }, "net1", "s1");
    expect(detachServerFromNetwork).not.toHaveBeenCalledWith({ account: "admin-acc", userId: "u-admin" }, "net1", "s1");
  });

  it("rejects when the caller (non-admin) does not own the server, without calling the api", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
      sessionEpoch: 0, userId: "u2", memberRole: "owner",
    });
    const r = await detachServerAction("net1", "s1");
    expect(r.error).toBeTruthy();
    expect(detachServerFromNetwork).not.toHaveBeenCalled();
  });

  it("falls back to a friendly error on a non-ApiError failure", async () => {
    (detachServerFromNetwork as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("network error"));
    const r = await detachServerAction("net1", "s1");
    expect(r.error).toBeTruthy();
  });
});
