import { describe, it, expect, vi, beforeEach } from "vitest";

// Login lands in the account the user last chose (ttk_last_acct), not always
// in the home account — cedarsmp, 2026-09-28: a member kept logging in to
// their own empty account, read it as "kicked", and was re-invited nine times.
// The cookie is a hint only: login re-checks membership for the user who just
// proved their password.

vi.mock("server-only", () => ({}));
const jar = new Map<string, string>();
const cookieStore = {
  get: vi.fn((name: string) => (jar.has(name) ? { name, value: jar.get(name)! } : undefined)),
  set: vi.fn((name: string, value: string) => void jar.set(name, value)),
  delete: vi.fn((name: string) => void jar.delete(name)),
};
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => cookieStore) }));
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => {
    throw new Error(`redirect:${to}`);
  }),
  notFound: vi.fn(() => {
    throw new Error("notFound");
  }),
}));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));

const api = {
  login: vi.fn(),
  getUserSecurity: vi.fn(async () => ({ role: "user", sessionEpoch: 0 })),
  listMyAccounts: vi.fn(),
  acceptInvite: vi.fn(),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) {
      super(msg);
    }
  },
};
vi.mock("@/lib/api", () => api);
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
  peekRateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));
// switch/accept revalidate the session first; stub it to a signed-in user.
vi.mock("@/lib/session-gate", () => ({
  revalidatedSessionOrError: vi.fn(async () => ({
    accountId: "home", email: "joey@x.com", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u-joey", memberRole: "owner",
  })),
}));

const LAST = "ttk_last_acct";

function loginForm(next?: string) {
  const f = new FormData();
  f.set("email", "joey@x.com");
  f.set("password", "pw");
  if (next !== undefined) f.set("next", next);
  return f;
}

async function loginAndReadSession(next?: string) {
  const { login } = await import("@/app/actions");
  const { COOKIE, readSession } = await import("@/lib/session");
  await expect(login(undefined, loginForm(next))).rejects.toThrow(`redirect:${next ?? "/dashboard"}`);
  return readSession(jar.get(COOKIE));
}

describe("login lands in the remembered account", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    jar.clear();
    api.login.mockResolvedValue({ accountId: "home", role: "user", emailVerified: true, userId: "u-joey", email: "joey@x.com" });
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 0 });
    api.listMyAccounts.mockResolvedValue([
      { accountId: "home", name: "joey@x.com", role: "owner", frozen: false },
      { accountId: "cedar", name: "host@x.com", role: "member", frozen: false },
    ]);
  });

  it("no cookie: home account as owner, and no membership lookup", async () => {
    const s = await loginAndReadSession();
    expect(s?.accountId).toBe("home");
    expect(s?.memberRole).toBe("owner");
    expect(api.listMyAccounts).not.toHaveBeenCalled();
  });

  it("remembered account the user still belongs to: lands there with that role", async () => {
    jar.set(LAST, "u-joey.cedar");
    const s = await loginAndReadSession();
    expect(s?.accountId).toBe("cedar");
    expect(s?.memberRole).toBe("member");
    // Asked as the user who just logged in, from their home account.
    expect(api.listMyAccounts).toHaveBeenCalledWith({ account: "home", userId: "u-joey" });
  });

  it("removed from the remembered account since: home account", async () => {
    jar.set(LAST, "u-joey.cedar");
    api.listMyAccounts.mockResolvedValue([{ accountId: "home", name: "", role: "owner", frozen: false }]);
    const s = await loginAndReadSession();
    expect(s?.accountId).toBe("home");
    expect(s?.memberRole).toBe("owner");
  });

  it("cookie written for another user on this browser: ignored", async () => {
    jar.set(LAST, "u-someone-else.cedar");
    const s = await loginAndReadSession();
    expect(s?.accountId).toBe("home");
    expect(api.listMyAccounts).not.toHaveBeenCalled();
  });

  it("membership lookup fails: home account, login still succeeds", async () => {
    jar.set(LAST, "u-joey.cedar");
    api.listMyAccounts.mockRejectedValue(new Error("timeout"));
    const s = await loginAndReadSession();
    expect(s?.accountId).toBe("home");
  });

  // Links from outside that act on "your account" without naming it. The CLI
  // device grant is the sharp case: ApproveDeviceCode mints an account-wide
  // key for the ACTIVE account.
  it.each(["/dashboard/cli-auth?code=ABCD-1234", "/dashboard/api-keys", "/dashboard/wallet", "/dashboard/wallet?topup=ok", "/dashboard/servers/new?plan=free", "/dashboard/earn"])(
    "%s lands in the home account, remembered account ignored",
    async (next) => {
      jar.set(LAST, "u-joey.cedar");
      const s = await loginAndReadSession(next);
      expect(s?.accountId).toBe("home");
      expect(s?.memberRole).toBe("owner");
      expect(api.listMyAccounts).not.toHaveBeenCalled();
    },
  );

  // Middleware sends an expired session back with the page it was on —
  // next=/dashboard for the plain landing. That page belongs to the account
  // the user was working in, so it must not disable the feature.
  it.each(["/dashboard", "/dashboard/servers/cedarsmp", "/dashboard/walletish"])(
    "next=%s still lands in the remembered account",
    async (next) => {
      jar.set(LAST, "u-joey.cedar");
      const s = await loginAndReadSession(next);
      expect(s?.accountId).toBe("cedar");
    },
  );

  it("switching accounts remembers the choice for this user", async () => {
    const { switchAccountAction } = await import("@/app/actions");
    expect(await switchAccountAction("cedar")).toEqual({});
    expect(jar.get(LAST)).toBe("u-joey.cedar");
  });

  it("a refused switch remembers nothing", async () => {
    const { switchAccountAction } = await import("@/app/actions");
    expect((await switchAccountAction("not-mine")).error).toBeTruthy();
    expect(jar.has(LAST)).toBe(false);
  });

  it("accepting an invite remembers the joined account", async () => {
    api.acceptInvite.mockResolvedValue({ accountId: "cedar", role: "member" });
    const { acceptInviteAction } = await import("@/app/actions");
    expect(await acceptInviteAction("tok")).toEqual({ accountId: "cedar" });
    expect(jar.get(LAST)).toBe("u-joey.cedar");
  });
});
