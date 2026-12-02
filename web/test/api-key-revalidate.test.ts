import { describe, it, expect, vi, beforeEach } from "vitest";
import type { getUserSecurity } from "@/lib/api";

// sec-04: createApiKeyAction / revokeApiKeyAction used plain requireSession().
// A ttk_ key outlives the cookie that minted it, so a cookie that a password
// change had already revoked (its epoch moved) could still mint a durable
// owner-level key for the rest of the cookie's 24 h TTL — and the owner gate
// read the memberRole baked into the cookie at login instead of the live one.
// Real requireSession, mocked probe (the pattern of session-revalidate-actions).
// approveDeviceCodeAction has the same gap and is NOT covered here: it is
// being reworked on a parallel branch (feat/app-signin), see the batch report.

vi.mock("server-only", () => ({}));

const cookieStore = { get: vi.fn(), delete: vi.fn(), set: vi.fn() };
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => cookieStore) }));

const RedirectError = class extends Error {};
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => {
    throw new RedirectError(`redirect:${to}`);
  }),
  notFound: vi.fn(() => {
    throw new Error("notFound");
  }),
}));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));

const api = {
  getUserSecurity: vi.fn<typeof getUserSecurity>(),
  createApiKey: vi.fn(async () => ({ secret: "ttk_secret", key: { prefix: "ttk_ab12" } })),
  revokeApiKey: vi.fn(async () => undefined),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) {
      super(msg);
    }
  },
};
vi.mock("@/lib/api", () => api);

// Cookie minted at login as the account OWNER, at session epoch `epoch`.
async function ownerCookie(epoch: number) {
  const { createSession } = await import("@/lib/session");
  cookieStore.get.mockReturnValue({ value: createSession("acc1", "o@x.com", "user", true, epoch, "u1", "owner") });
}
const live = (epoch: number, memberRole: string) =>
  api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: epoch, memberRole });

describe("createApiKeyAction revalidates the session (sec-04)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("a cookie whose epoch moved (password changed elsewhere) is sent to /login and mints nothing", async () => {
    await ownerCookie(100);
    live(101, "owner");
    const { createApiKeyAction } = await import("@/app/actions");
    await expect(createApiKeyAction("ci", ["servers:read"])).rejects.toThrow(/redirect:\/login/);
    expect(api.createApiKey).not.toHaveBeenCalled();
    expect(cookieStore.delete).toHaveBeenCalled();
  });

  it("the owner gate reads the LIVE memberRole: an owner demoted to member mints nothing", async () => {
    await ownerCookie(100); // the cookie still says owner
    live(100, "member");
    const { createApiKeyAction } = await import("@/app/actions");
    const r = await createApiKeyAction("ci", ["servers:read"]);
    expect(r.error).toBe("Owner only");
    expect(api.createApiKey).not.toHaveBeenCalled();
  });

  it("a probe that can't be read refuses with a readable error and keeps the cookie", async () => {
    await ownerCookie(100);
    api.getUserSecurity.mockRejectedValue(new TypeError("fetch failed"));
    const { createApiKeyAction } = await import("@/app/actions");
    const { SESSION_CHECK_MESSAGE } = await import("@/lib/session-check");
    const r = await createApiKeyAction("ci", ["servers:read"]);
    expect(r.error).toBe(SESSION_CHECK_MESSAGE);
    expect(r.secret).toBeUndefined();
    expect(api.createApiKey).not.toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  it("a current owner session still mints the key", async () => {
    await ownerCookie(100);
    live(100, "owner");
    const { createApiKeyAction } = await import("@/app/actions");
    const r = await createApiKeyAction("ci", ["servers:read"]);
    expect(r.error).toBeUndefined();
    expect(r.secret).toBe("ttk_secret");
    expect(api.createApiKey).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "ci", ["servers:read"]);
  });
});

describe("revokeApiKeyAction revalidates the session (sec-04)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("a cookie whose epoch moved is sent to /login and revokes nothing", async () => {
    await ownerCookie(100);
    live(101, "owner");
    const { revokeApiKeyAction } = await import("@/app/actions");
    await expect(revokeApiKeyAction("k1")).rejects.toThrow(/redirect:\/login/);
    expect(api.revokeApiKey).not.toHaveBeenCalled();
  });

  it("the owner gate reads the LIVE memberRole", async () => {
    await ownerCookie(100);
    live(100, "member");
    const { revokeApiKeyAction } = await import("@/app/actions");
    const r = await revokeApiKeyAction("k1");
    expect(r.error).toBe("Owner only");
    expect(api.revokeApiKey).not.toHaveBeenCalled();
  });

  it("a probe that can't be read refuses with a readable error and keeps the cookie", async () => {
    await ownerCookie(100);
    api.getUserSecurity.mockRejectedValue(new TypeError("fetch failed"));
    const { revokeApiKeyAction } = await import("@/app/actions");
    const { SESSION_CHECK_MESSAGE } = await import("@/lib/session-check");
    const r = await revokeApiKeyAction("k1");
    expect(r.error).toBe(SESSION_CHECK_MESSAGE);
    expect(api.revokeApiKey).not.toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });
});
