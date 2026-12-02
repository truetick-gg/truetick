import { describe, it, expect, vi } from "vitest";
import crypto from "crypto";
import { createSession, readSession, shouldRedirect, markSessionVerified, applySecurity, canSeeAdminArea, canOpenAdminShell, adminEntryHref } from "@/lib/session";
import { decodeSessionPayload } from "@/lib/session-edge";

describe("session", () => {
  it("round-trips account context", () => {
    // role/emailVerified/sessionEpoch passed as undefined (not omitted, and not
    // hardcoded to their current default values) so this still exercises
    // createSession's actual defaults rather than silently pinning them.
    const s = readSession(createSession("acct1", "a@x.com", undefined, undefined, undefined, "u1"));
    expect(s).toEqual({ accountId: "acct1", email: "a@x.com", role: "user", emailVerified: false, sessionEpoch: 0, userId: "u1", memberRole: "member" });
  });
  it("round-trips role", () => {
    const s = readSession(createSession("acct1", "a@x.com", "admin", undefined, undefined, "u1"));
    expect(s).toEqual({ accountId: "acct1", email: "a@x.com", role: "admin", emailVerified: false, sessionEpoch: 0, userId: "u1", memberRole: "member" });
  });
  it("round-trips emailVerified", () => {
    const s = readSession(createSession("acct1", "a@x.com", "user", true, undefined, "u1"));
    expect(s).toEqual({ accountId: "acct1", email: "a@x.com", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "member" });
  });
  it("round-trips sessionEpoch", () => {
    const s = readSession(createSession("acct1", "a@x.com", "user", true, 1717000000, "u1"));
    expect(s).toEqual({ accountId: "acct1", email: "a@x.com", role: "user", emailVerified: true, sessionEpoch: 1717000000, userId: "u1", memberRole: "member" });
  });
  it("round-trips userId and memberRole", () => {
    const s = readSession(createSession("acct1", "a@x.com", "user", false, 0, "user-uuid-1", "owner"));
    expect(s).toEqual({ accountId: "acct1", email: "a@x.com", role: "user", emailVerified: false, sessionEpoch: 0, userId: "user-uuid-1", memberRole: "owner" });
  });
  it("round-trips memberRole=member default", () => {
    const s = readSession(createSession("acct1", "a@x.com", "user", false, 0, "user-uuid-2"));
    expect(s?.userId).toBe("user-uuid-2");
    expect(s?.memberRole).toBe("member");
  });
  it("createSession defaults role to user", () => {
    // undefined (not "user") for role/emailVerified/sessionEpoch: a literal "user"
    // here would stop this test from ever seeing a changed default (fix round 2).
    expect(readSession(createSession("acct1", "a@x.com", undefined, undefined, undefined, "u1"))).toEqual({ accountId: "acct1", email: "a@x.com", role: "user", emailVerified: false, sessionEpoch: 0, userId: "u1", memberRole: "member" });
  });
  it("rejects validly-signed tokens missing u (userId)", () => {
    const payload = Buffer.from(JSON.stringify({ a: "acct1", e: "a@x.com", r: "user", v: false, s: 0, m: "owner", t: Date.now() })).toString("base64url");
    const secret = process.env.SESSION_SECRET ?? "dev-secret-change-me-please-0001";
    const sig = crypto.createHmac("sha256", secret).update(payload).digest("hex");
    expect(readSession(`${payload}.${sig}`)).toBeNull();
  });
  it("rejects validly-signed tokens with an EMPTY u (userId)", () => {
    // The bug this pins: `typeof o.u !== "string"` alone accepts "", which is
    // the same absence by another shape (session-edge.ts decodeSessionPayload).
    const payload = Buffer.from(JSON.stringify({ a: "acct1", e: "a@x.com", r: "user", v: false, s: 0, u: "", m: "owner", t: Date.now() })).toString("base64url");
    const secret = process.env.SESSION_SECRET ?? "dev-secret-change-me-please-0001";
    const sig = crypto.createHmac("sha256", secret).update(payload).digest("hex");
    expect(readSession(`${payload}.${sig}`)).toBeNull();
  });
  it("rejects validly-signed pre-epoch tokens lacking s", () => {
    const payload = Buffer.from(JSON.stringify({ a: "acct1", e: "a@x.com", r: "user", v: false, t: Date.now() })).toString("base64url");
    const secret = process.env.SESSION_SECRET ?? "dev-secret-change-me-please-0001";
    const sig = crypto.createHmac("sha256", secret).update(payload).digest("hex");
    expect(readSession(`${payload}.${sig}`)).toBeNull();
  });
  it("rejects validly-signed pre-role tokens lacking r", () => {
    const payload = Buffer.from(JSON.stringify({ a: "acct1", e: "a@x.com", v: false, t: Date.now() })).toString("base64url");
    const secret = process.env.SESSION_SECRET ?? "dev-secret-change-me-please-0001";
    const sig = crypto.createHmac("sha256", secret).update(payload).digest("hex");
    expect(readSession(`${payload}.${sig}`)).toBeNull();
  });
  it("rejects validly-signed pre-verify tokens lacking v", () => {
    const payload = Buffer.from(JSON.stringify({ a: "acct1", e: "a@x.com", r: "user", t: Date.now() })).toString("base64url");
    const secret = process.env.SESSION_SECRET ?? "dev-secret-change-me-please-0001";
    const sig = crypto.createHmac("sha256", secret).update(payload).digest("hex");
    expect(readSession(`${payload}.${sig}`)).toBeNull();
  });
  it("rejects tampered / missing / stale tokens", () => {
    expect(readSession(undefined)).toBeNull();
    expect(readSession("garbage.deadbeef")).toBeNull();
    const t = createSession("acct1", "a@x.com");
    // Flip the last hex nibble (instead of overwriting with a constant that
    // could coincide with the real signature ~1/256 of runs).
    const flipped = t.slice(0, -1) + (t.endsWith("0") ? "1" : "0");
    expect(readSession(flipped)).toBeNull();
    const old = createSession("acct1", "a@x.com", "user", false, 0, "u1", "member", Date.now() - 25 * 60 * 60 * 1000);
    expect(readSession(old)).toBeNull();
  });
});

// redirectIfSession: tested via the extracted pure helper shouldRedirect.
// vi.doMock on next/headers is unreliable when the module is already loaded at
// test startup (Next.js's request-scope enforcement fires before the mock takes).
// shouldRedirect(token) is the decision kernel — if it returns correctly the
// async wrapper calling cookies() + redirect() is correct by construction.
describe("redirectIfSession", () => {
  it("shouldRedirect returns true for a valid session token", () => {
    const token = createSession("acct1", "a@x.com", undefined, undefined, undefined, "u1");
    expect(shouldRedirect(token)).toBe(true);
  });

  it("shouldRedirect returns false for an invalid/absent token", () => {
    // tampered token
    const token = createSession("acct1", "a@x.com");
    const tampered = token.slice(0, -1) + (token.endsWith("0") ? "1" : "0");
    expect(shouldRedirect(tampered)).toBe(false);
    expect(shouldRedirect(undefined)).toBe(false);
    expect(shouldRedirect("garbage.deadbeef")).toBe(false);
  });

  it("shouldRedirect returns false for an expired token", () => {
    const old = createSession("acct1", "a@x.com", "user", false, 0, "u1", "member", Date.now() - 25 * 60 * 60 * 1000);
    expect(shouldRedirect(old)).toBe(false);
  });
});

// markSessionVerified: the ONLY mutation /verify is allowed to make to a live
// cookie. emailVerified is baked in at login, so a user who verifies while
// already logged in kept seeing the "verify your email" banner until the 24h TTL
// expired — the DB said verified, the cookie said not.
describe("markSessionVerified", () => {
  it("flips v to true and leaves every other field alone", () => {
    const before = createSession("acct1", "a@x.com", "admin", false, 42, "u1", "owner");
    const after = markSessionVerified(before);
    expect(readSession(after!)).toEqual({
      accountId: "acct1", email: "a@x.com", role: "admin",
      emailVerified: true, sessionEpoch: 42, userId: "u1", memberRole: "owner",
    });
  });

  it("preserves issued-at — verifying must not extend the session's lifetime", () => {
    const issuedAt = Date.now() - 20 * 60 * 60 * 1000; // 20h into a 24h TTL
    const before = createSession("acct1", "a@x.com", "user", false, 0, "u1", "member", issuedAt);
    const after = markSessionVerified(before);
    expect(decodeSessionPayload(after!)!.t).toBe(issuedAt);
  });

  it("re-signs, so the refreshed token verifies", () => {
    const after = markSessionVerified(createSession("acct1", "a@x.com", "user", false, 0, "u1", "member"));
    expect(readSession(after!)).not.toBeNull();
  });

  it("returns null for a tampered / absent / expired token", () => {
    const t = createSession("acct1", "a@x.com", "user", false, 0, "u1", "member");
    const flipped = t.slice(0, -1) + (t.endsWith("0") ? "1" : "0");
    expect(markSessionVerified(flipped)).toBeNull();
    expect(markSessionVerified(undefined)).toBeNull();
    expect(markSessionVerified("garbage.deadbeef")).toBeNull();
    const old = createSession("acct1", "a@x.com", "user", false, 0, "u1", "member", Date.now() - 25 * 60 * 60 * 1000);
    expect(markSessionVerified(old)).toBeNull();
  });

  it("is a no-op shape for an already-verified session", () => {
    const before = createSession("acct1", "a@x.com", "user", true, 7, "u1", "member");
    expect(readSession(markSessionVerified(before)!)?.emailVerified).toBe(true);
  });
});

describe("applySecurity", () => {
  const cookie = { accountId: "acc-1", email: "a@b.c", role: "user", emailVerified: true,
                   sessionEpoch: 1, userId: "user-1", memberRole: "owner" };

  it("takes the live member role over the cookie's", () => {
    const out = applySecurity(cookie, { role: "user", sessionEpoch: 1, memberRole: "member" });
    expect(out).not.toBe("reauth");
    expect(out !== "reauth" && out.memberRole).toBe("member");
  });

  it("demands re-auth when the epoch moved on", () => {
    expect(applySecurity(cookie, { role: "user", sessionEpoch: 2, memberRole: "owner" })).toBe("reauth");
  });

  it("demands re-auth when the membership is gone", () => {
    expect(applySecurity(cookie, { role: "user", sessionEpoch: 1, memberRole: "" })).toBe("reauth");
  });

  // member_role has explicit presence on the wire: ABSENT (undefined) means the
  // server didn't set it at all (version skew during a rolling deploy), which
  // must NEVER be treated the same as PRESENT-and-"" (genuinely not a member).
  it("does NOT reauth when the member role is absent (version skew), and carries the cookie's role forward", () => {
    const out = applySecurity(cookie, { role: "user", sessionEpoch: 1, memberRole: undefined });
    expect(out).not.toBe("reauth");
    expect(out !== "reauth" && out.memberRole).toBe("owner"); // unchanged from the cookie
  });
});

describe("canSeeAdminArea", () => {
  it("admits admin and staff, nobody else", () => {
    expect(canSeeAdminArea("admin")).toBe(true);
    expect(canSeeAdminArea("staff")).toBe(true);
    expect(canSeeAdminArea("user")).toBe(false);
    expect(canSeeAdminArea("")).toBe(false);
    // Exact match, no case folding: the DB column is CHECK-constrained to the
    // lowercase set, so anything else is a bug, not a variant to be lenient about.
    expect(canSeeAdminArea("Staff")).toBe(false);
  });

  it("does NOT admit reviewer — this predicate also gates the log poller", () => {
    // adminServerLogsAction (web/app/actions.ts) is gated on this exact
    // predicate and reads docker logs of ANY server. Widening it here would
    // hand a reviewer every customer's console.
    expect(canSeeAdminArea("reviewer")).toBe(false);
  });
});

describe("canOpenAdminShell", () => {
  it("admits admin, staff and reviewer", () => {
    expect(canOpenAdminShell("admin")).toBe(true);
    expect(canOpenAdminShell("staff")).toBe(true);
    expect(canOpenAdminShell("reviewer")).toBe(true);
  });
  it("refuses everyone else", () => {
    expect(canOpenAdminShell("user")).toBe(false);
    expect(canOpenAdminShell("")).toBe(false);
  });
  it("is case-sensitive", () => {
    expect(canOpenAdminShell("Reviewer")).toBe(false);
  });
});

// The account menu's "Admin" entry. It used to be a hard-coded /dashboard/admin,
// which is the Overview page — requireStaff(), a 404 for a reviewer. So the one
// person the reviewer role was built for logged in, saw "Admin", and clicked
// into a 404 (prod, 2026-09-21). The entry has to point at a page the role can
// actually open.
describe("adminEntryHref", () => {
  it("sends admin and staff to the Overview", () => {
    expect(adminEntryHref("admin")).toBe("/dashboard/admin");
    expect(adminEntryHref("staff")).toBe("/dashboard/admin");
  });
  it("sends a reviewer straight to the queue, the only admin page they can open", () => {
    expect(adminEntryHref("reviewer")).toBe("/dashboard/admin/contributions");
  });
  it("offers no entry to anyone else", () => {
    expect(adminEntryHref("user")).toBeNull();
    expect(adminEntryHref("")).toBeNull();
    expect(adminEntryHref("Reviewer")).toBeNull();
  });
});
