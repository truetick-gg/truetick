import { describe, it, expect, vi, beforeEach } from "vitest";
import type { getUserSecurity } from "@/lib/api";

// requireSession({revalidate:true}) is the session-invalidation gate: it re-reads
// the user's live epoch+role+membership and forces a re-login (clear cookie +
// redirect) when the cookie's baked-in epoch is stale (password changed
// elsewhere) OR the live membership comes back PRESENT-and-empty (removed /
// demoted out of the account — see the "membership gone" test below). A probe
// that cannot be READ at all (refused, timed out, 5xx) is not a verdict: it
// throws SessionCheckUnavailable and keeps the cookie (pnl-02). We mock
// the boundaries it touches: next/headers (cookies), next/navigation (redirect),
// and @/lib/api (getUserSecurity).

vi.mock("server-only", () => ({}));

const cookieStore = { get: vi.fn(), delete: vi.fn(), set: vi.fn() };
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => cookieStore) }));

// redirect() throws in real Next (NEXT_REDIRECT); model that so callers can't
// proceed past a forced re-login.
const RedirectError = class extends Error {};
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => {
    throw new RedirectError(`redirect:${to}`);
  }),
  notFound: vi.fn(() => {
    throw new Error("notFound");
  }),
}));

// Typed against the REAL getUserSecurity signature: memberRole is a required
// key (string | undefined, not `memberRole?:`), so a mock literal that omits
// it is a COMPILE error, not a silently-undefined field that only misbehaves
// at runtime. This is what let the pre-fix-round mocks here go unnoticed.
const api = { getUserSecurity: vi.fn<typeof getUserSecurity>() };
vi.mock("@/lib/api", () => api);

// cp()'s REAL error class, for probe failures shaped exactly like production
// ones — @/lib/api is mocked above, so the actual module is loaded explicitly.
async function realApiError() {
  return (await vi.importActual<typeof import("@/lib/api")>("@/lib/api")).ApiError;
}

// Mint a real signed cookie via the actual createSession (so readSession accepts it).
async function cookieFor(epoch: number, role = "user") {
  const { createSession, COOKIE } = await import("@/lib/session");
  cookieStore.get.mockReturnValue({ value: createSession("acc1", "a@x.com", role, true, epoch, "u1") });
  return COOKIE;
}

describe("requireSession revalidation (password-epoch binding)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("accepts a cookie whose epoch matches the current epoch", async () => {
    await cookieFor(100);
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 100, memberRole: "member" });
    const { requireSession } = await import("@/lib/session");
    const s = await requireSession({ revalidate: true });
    expect(s.accountId).toBe("acc1");
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  it("rejects a cookie minted at epoch N when the current epoch is N+1", async () => {
    const COOKIE = await cookieFor(100);
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 101, memberRole: "member" });
    const { requireSession } = await import("@/lib/session");
    await expect(requireSession({ revalidate: true })).rejects.toThrow(/redirect:\/login/);
    expect(cookieStore.delete).toHaveBeenCalledWith(COOKIE);
  });

  it("returns the FRESH role so a demoted admin loses the role immediately", async () => {
    await cookieFor(100, "admin"); // cookie still says admin
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 100, memberRole: "member" }); // DB demoted
    const { requireSession } = await import("@/lib/session");
    const s = await requireSession({ revalidate: true });
    expect(s.role).toBe("user");
  });

  // The headline behaviour of this branch: a live member_role that comes back
  // PRESENT-and-empty ("checked, and you're not a member of this account
  // anymore") must end the session through the REAL requireSession wiring, not
  // just the pure applySecurity unit (session.test.ts) — this is what every
  // server action actually calls.
  it("rejects a cookie when the live membership is PRESENT and empty (removed/demoted)", async () => {
    const COOKIE = await cookieFor(100);
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 100, memberRole: "" });
    const { requireSession } = await import("@/lib/session");
    await expect(requireSession({ revalidate: true })).rejects.toThrow(/redirect:\/login/);
    expect(cookieStore.delete).toHaveBeenCalledWith(COOKIE);
  });

  // The companion safety case: member_role ABSENT (undefined — version skew,
  // an old controlplane briefly answering without the field during a rolling
  // deploy) must NOT end the session, even though the epoch still matches.
  it("does NOT reauth when the live membership is ABSENT (version skew)", async () => {
    await cookieFor(100); // cookie's memberRole defaults to "member" (createSession default)
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 100, memberRole: undefined });
    const { requireSession } = await import("@/lib/session");
    const s = await requireSession({ revalidate: true });
    expect(s.memberRole).toBe("member"); // carried forward from the cookie, unchanged
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  it("keeps the cookie and throws SessionCheckUnavailable (no re-login) when the security probe errors", async () => {
    await cookieFor(100);
    api.getUserSecurity.mockRejectedValue(new Error("boom"));
    const { requireSession, SessionCheckUnavailable } = await import("@/lib/session");
    await expect(requireSession({ revalidate: true })).rejects.toBeInstanceOf(SessionCheckUnavailable);
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  // pnl-02: a probe that could not be READ says nothing about the cookie —
  // the control-plane restarting on a deploy (connection refused), cp()'s
  // 20 s timeout (ApiError 408), a 5xx. Every shape of that failure keeps the
  // cookie and never redirects; only a definitive answer (epoch moved,
  // membership present-and-empty — the tests above) ends the session.
  it.each([
    ["connection refused (fetch TypeError)", () => new TypeError("fetch failed")],
    ["cp() timeout (ApiError 408)", async () => new (await realApiError())(408, "Request timed out — the operation may still be running")],
    ["control-plane 503", async () => new (await realApiError())(503, "unavailable")],
    ["control-plane 500", async () => new (await realApiError())(500, "internal error")],
  ])("%s → SessionCheckUnavailable, cookie kept, no redirect", async (_label, makeErr) => {
    await cookieFor(100);
    api.getUserSecurity.mockRejectedValue(await makeErr());
    const { requireSession, SessionCheckUnavailable } = await import("@/lib/session");
    await expect(requireSession({ revalidate: true })).rejects.toBeInstanceOf(SessionCheckUnavailable);
    expect(cookieStore.delete).not.toHaveBeenCalled();
    const { redirect } = await import("next/navigation");
    expect(redirect).not.toHaveBeenCalled();
  });

  // The dashboard error boundary tells this failure apart by digest: Next
  // redacts a server error's MESSAGE in production but keeps a digest the
  // error already carries (next/dist/server/app-render/create-error-handler.js:
  // "If the error already has a digest, respect the original digest").
  it("carries the digest the dashboard error boundary reads", async () => {
    await cookieFor(100);
    api.getUserSecurity.mockRejectedValue(new Error("boom"));
    const { requireSession } = await import("@/lib/session");
    const { SESSION_CHECK_UNAVAILABLE } = await import("@/lib/session-check");
    const err = await requireSession({ revalidate: true }).catch((e: unknown) => e);
    expect((err as { digest?: string }).digest).toBe(SESSION_CHECK_UNAVAILABLE);
  });

  it("does NOT call the API on a non-revalidated read (cheap page render)", async () => {
    await cookieFor(100);
    const { requireSession } = await import("@/lib/session");
    const s = await requireSession();
    expect(s.accountId).toBe("acc1");
    expect(api.getUserSecurity).not.toHaveBeenCalled();
  });
});
