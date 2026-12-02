import { describe, it, expect, vi, beforeEach } from "vitest";
import { createSession, readSession } from "@/lib/session";
import { COOKIE } from "@/lib/session-edge";

// L-18: /verify must mark the email verified WITHOUT minting a session — an
// auto-session here lets a phished verify link log the victim into the
// attacker's account (login fixation).
//
// It may, however, REFRESH a session that is already live in this browser when
// the verified user IS that session's user: emailVerified is baked into the
// cookie at login, so without this the banner survived until the 24h TTL even
// though the DB (and the admin panel) said verified.

const verifyEmail = vi.fn();
vi.mock("@/lib/api", () => ({ verifyEmail: (...a: unknown[]) => verifyEmail(...a) }));
vi.mock("@/lib/public-origin", () => ({ publicOrigin: () => "https://truetick.gg" }));

beforeEach(() => vi.clearAllMocks());

async function callGET(qs: string, cookie?: string) {
  const { GET } = await import("@/app/verify/route");
  const { NextRequest } = await import("next/server");
  const req = new NextRequest(`https://truetick.gg/verify?${qs}`);
  if (cookie) req.cookies.set(COOKIE, cookie);
  return GET(req);
}

// The refreshed token as the browser would receive it, or null when none was set.
function issuedToken(res: Response): string | null {
  const sc = res.headers.get("set-cookie");
  if (!sc) return null;
  const m = new RegExp(`${COOKIE}=([^;]+)`).exec(sc);
  return m ? decodeURIComponent(m[1]) : null;
}

const SESSION = { accountId: "acc-1", email: "e@x.com", userId: "u-1" };
const liveSession = (over: Partial<typeof SESSION> = {}) =>
  createSession(
    over.accountId ?? SESSION.accountId,
    over.email ?? SESSION.email,
    "user",
    false,
    7,
    over.userId ?? SESSION.userId,
    "owner",
  );

describe("verify route (L-18 login fixation)", () => {
  it("marks verified and redirects to /login WITHOUT setting a session", async () => {
    verifyEmail.mockResolvedValue({ accountId: "a", email: "e@x.com", role: "user", userId: "u" });
    const res = await callGET("token=tok123");
    expect(verifyEmail).toHaveBeenCalledWith("tok123");
    expect(res.headers.get("location")).toMatch(/\/login\?verified=1$/);
    expect(res.headers.get("set-cookie")).toBeNull(); // no session minted
  });

  it("bounces to /login on a bad token", async () => {
    verifyEmail.mockRejectedValue(new Error("bad token"));
    const res = await callGET("token=bad");
    expect(res.headers.get("location")).toMatch(/verify=failed/);
  });

  it("bounces to /login when the token is missing", async () => {
    const res = await callGET("");
    expect(res.headers.get("location")).toMatch(/verify=failed/);
    expect(verifyEmail).not.toHaveBeenCalled();
  });

  it("does not touch the cookie for a DIFFERENT user than the live session's", async () => {
    // The phishing shape: the victim is logged in as u-1 and the emailed link
    // carries the attacker's token. Verifying it must not rewrite their cookie.
    verifyEmail.mockResolvedValue({ accountId: "acc-attacker", email: "bad@x.com", role: "user", userId: "u-attacker" });
    const res = await callGET("token=attacker", liveSession());
    expect(issuedToken(res)).toBeNull();
    expect(res.headers.get("location")).toMatch(/\/login\?verified=1$/);
  });

  it("does not refresh when the account matches but the USER does not (sub-user)", async () => {
    verifyEmail.mockResolvedValue({ accountId: SESSION.accountId, email: "member@x.com", role: "user", userId: "u-other" });
    const res = await callGET("token=tok", liveSession());
    expect(issuedToken(res)).toBeNull();
    expect(res.headers.get("location")).toMatch(/\/login\?verified=1$/);
  });

  it("does not refresh a tampered cookie", async () => {
    verifyEmail.mockResolvedValue({ accountId: SESSION.accountId, email: SESSION.email, role: "user", userId: SESSION.userId });
    const good = liveSession();
    const tampered = good.slice(0, -1) + (good.endsWith("0") ? "1" : "0");
    const res = await callGET("token=tok", tampered);
    expect(issuedToken(res)).toBeNull();
    expect(res.headers.get("location")).toMatch(/\/login\?verified=1$/);
  });

  it("does not touch the cookie when verification itself failed", async () => {
    verifyEmail.mockRejectedValue(new Error("expired token"));
    const res = await callGET("token=stale", liveSession());
    expect(issuedToken(res)).toBeNull();
    expect(res.headers.get("location")).toMatch(/verify=failed/);
  });
});

describe("verify route refreshes the caller's own live session", () => {
  beforeEach(() => {
    verifyEmail.mockResolvedValue({ accountId: SESSION.accountId, email: SESSION.email, role: "user", userId: SESSION.userId });
  });

  it("re-issues the cookie with emailVerified=true", async () => {
    const res = await callGET("token=tok", liveSession());
    const token = issuedToken(res);
    expect(token).not.toBeNull();
    expect(readSession(token!)?.emailVerified).toBe(true);
  });

  it("keeps the rest of the session identical (account, epoch, roles)", async () => {
    const res = await callGET("token=tok", liveSession());
    expect(readSession(issuedToken(res)!)).toEqual({
      accountId: SESSION.accountId, email: SESSION.email, role: "user",
      emailVerified: true, sessionEpoch: 7, userId: SESSION.userId, memberRole: "owner",
    });
  });

  it("sends the user to the dashboard, not back to the login form", async () => {
    // Landing on /login is what made this look like a no-op: redirectIfSession
    // bounced them straight to /dashboard, still holding the stale cookie.
    const res = await callGET("token=tok", liveSession());
    expect(res.headers.get("location")).toBe("https://truetick.gg/dashboard?verified=1");
  });

  it("issues an httpOnly cookie", async () => {
    const res = await callGET("token=tok", liveSession());
    expect(res.headers.get("set-cookie")?.toLowerCase()).toContain("httponly");
  });

  it("refreshes a session scoped to ANOTHER of the user's accounts", async () => {
    // switchAccountAction re-mints the cookie against a member account, so the
    // session's accountId legitimately differs from the verified user's home
    // account. Verification belongs to the user, so this must still refresh —
    // and must keep the session on the account it was already scoped to.
    const res = await callGET("token=tok", liveSession({ accountId: "acc-team" }));
    const s = readSession(issuedToken(res)!);
    expect(s?.emailVerified).toBe(true);
    expect(s?.accountId).toBe("acc-team");
  });
});
