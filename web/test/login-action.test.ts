import { describe, it, expect, vi, beforeEach } from "vitest";

// M-6: the per-email failure bucket must not lock out a CORRECT password. An
// attacker filling a victim's bucket with wrong guesses (from rotating IPs) could
// otherwise deny the victim login for the window. We verify credentials FIRST;
// the per-IP limit stays the primary throttle.

vi.mock("server-only", () => ({}));
const cookieStore = { get: vi.fn(), set: vi.fn(), delete: vi.fn() };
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
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) {
      super(msg);
    }
  },
};
vi.mock("@/lib/api", () => api);
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));

// Controllable limiter: emailBucketFull simulates an attacker having filled the
// victim's per-email failure bucket. Per-IP keys are never blocked here.
let emailBucketFull = false;
const isEmail = (k: string) => k.startsWith("login:email:");
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn((key: string) => ({ ok: !(isEmail(key) && emailBucketFull), retryAfterMs: 0 })),
  peekRateLimit: vi.fn((key: string) => ({ ok: !(isEmail(key) && emailBucketFull), retryAfterMs: 0 })),
}));

function loginForm(email: string, password: string, next?: string) {
  const f = new FormData();
  f.set("email", email);
  f.set("password", password);
  if (next !== undefined) f.set("next", next);
  return f;
}

describe("login (M-6 per-email lockout)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    emailBucketFull = false;
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 0 });
  });

  it("a correct password is NOT locked out when the per-email failure bucket is full", async () => {
    emailBucketFull = true; // attacker filled victim@x.com's bucket with wrong guesses
    api.login.mockResolvedValue({ accountId: "a", role: "user", emailVerified: true, userId: "u" });
    const { login } = await import("@/app/actions");
    await expect(login(undefined, loginForm("victim@x.com", "correct"))).rejects.toThrow("redirect:/dashboard");
    expect(api.login).toHaveBeenCalledWith("victim@x.com", "correct");
  });

  it("a wrong password still surfaces the throttle message when the bucket is full", async () => {
    emailBucketFull = true;
    api.login.mockRejectedValue(new api.ApiError(401, "bad creds"));
    const { login } = await import("@/app/actions");
    const r = await login(undefined, loginForm("victim@x.com", "wrong"));
    expect(r).toMatch(/too many attempts/i);
  });

  it("a wrong password under the limit returns a generic invalid-credentials message", async () => {
    api.login.mockRejectedValue(new api.ApiError(401, "bad creds"));
    const { login } = await import("@/app/actions");
    const r = await login(undefined, loginForm("victim@x.com", "wrong"));
    expect(r).toMatch(/invalid email or password/i);
  });
});

// Final-fix item 8: session-edge.ts's decodeSessionPayload now rejects u==""
// (empty userId) as a pre-subuser token shape. If the API ever answers login
// WITHOUT a user_id, minting a cookie anyway produces one requireSession()
// itself immediately treats as invalid — the user is bounced straight back
// to /login with the form re-rendered and NO error message, forever. login()
// must refuse to mint that cookie and surface an error instead.
describe("login() refuses to mint an unusable cookie (final-fix item 8)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    emailBucketFull = false;
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 0 });
  });

  it("returns an error and never sets a cookie when the API returns no user id", async () => {
    api.login.mockResolvedValue({ accountId: "a", role: "user", emailVerified: true, userId: "" });
    const { login } = await import("@/app/actions");
    const r = await login(undefined, loginForm("victim@x.com", "correct"));
    expect(typeof r).toBe("string");
    expect(r).toMatch(/login failed|try again/i);
    expect(cookieStore.set).not.toHaveBeenCalled();
  });
});

// ADR-0084: login carries a validated `next` return path (from /device ->
// /dashboard/cli-auth, or middleware's /login?next=... bounce) through to the
// post-login redirect — an open-redirect payload must fall back to /dashboard.
describe("login() redirect target honors safeNext(next)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    emailBucketFull = false;
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 0 });
  });

  it("falls back to /dashboard for an unsafe next value", async () => {
    api.login.mockResolvedValue({ accountId: "a", role: "user", emailVerified: true, userId: "u" });
    const { login } = await import("@/app/actions");
    await expect(
      login(undefined, loginForm("victim@x.com", "correct", "https://evil.com")),
    ).rejects.toThrow("redirect:/dashboard");
  });

  it("redirects to the validated next value", async () => {
    api.login.mockResolvedValue({ accountId: "a", role: "user", emailVerified: true, userId: "u" });
    const { login } = await import("@/app/actions");
    await expect(
      login(undefined, loginForm("victim@x.com", "correct", "/dashboard/cli-auth?code=X")),
    ).rejects.toThrow("redirect:/dashboard/cli-auth?code=X");
  });
});
