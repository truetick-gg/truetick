import { describe, it, expect, vi, beforeEach } from "vitest";

// Review of the verify-banner sync: once UserSecurity says the user HAS
// verified (on another device), the layout hides the banner — but the cookie
// kept v=false, so every 4 s LivePoller tick re-asked the API for the rest of
// the cookie's life. syncVerifiedCookieAction re-issues the cookie (same
// markSessionVerified the /verify link uses) only when the API confirms.
vi.mock("server-only", () => ({}));
const cookieStore = { get: vi.fn(), set: vi.fn(), delete: vi.fn() };
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => cookieStore) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn(), notFound: vi.fn() }));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
const api = vi.hoisted(() => ({
  getUserSecurity: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
}));
vi.mock("@/lib/api", () => api);

async function cookieFor(verified: boolean) {
  const { createSession } = await import("@/lib/session");
  const token = createSession("acc1", "a@x.com", "user", verified, 3, "u1", "owner");
  cookieStore.get.mockReturnValue({ value: token });
  return token;
}
function payloadOf(token: string) {
  return JSON.parse(Buffer.from(token.slice(0, token.lastIndexOf(".")), "base64url").toString());
}

describe("syncVerifiedCookieAction", () => {
  beforeEach(() => { vi.clearAllMocks(); });

  it("re-issues the cookie with v=true when the API confirms verification", async () => {
    await cookieFor(false);
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 3, memberRole: "owner", emailVerified: true });
    const { syncVerifiedCookieAction } = await import("@/app/actions");
    await syncVerifiedCookieAction();
    expect(cookieStore.set).toHaveBeenCalledTimes(1);
    const [name, token, opts] = cookieStore.set.mock.calls[0];
    expect(name).toBe("tt_session");
    expect(payloadOf(token)).toMatchObject({ a: "acc1", u: "u1", v: true, s: 3 });
    expect(opts).toMatchObject({ httpOnly: true, sameSite: "lax", path: "/" });
  });

  it("leaves the cookie alone when the API says still unverified, or can't be read", async () => {
    await cookieFor(false);
    const { syncVerifiedCookieAction } = await import("@/app/actions");
    api.getUserSecurity.mockResolvedValueOnce({ role: "user", sessionEpoch: 3, memberRole: "owner", emailVerified: false });
    await syncVerifiedCookieAction();
    api.getUserSecurity.mockResolvedValueOnce({ role: "user", sessionEpoch: 3, memberRole: "owner" });
    await syncVerifiedCookieAction();
    api.getUserSecurity.mockRejectedValueOnce(new Error("down"));
    await syncVerifiedCookieAction();
    expect(cookieStore.set).not.toHaveBeenCalled();
  });

  it("does nothing (no API call) when the cookie already says verified", async () => {
    await cookieFor(true);
    const { syncVerifiedCookieAction } = await import("@/app/actions");
    await syncVerifiedCookieAction();
    expect(api.getUserSecurity).not.toHaveBeenCalled();
    expect(cookieStore.set).not.toHaveBeenCalled();
  });
});
