import crypto from "crypto";
import { cookies } from "next/headers";
import { notFound, redirect } from "next/navigation";

import { COOKIE, SESSION_TTL_MS, decodeSessionPayload, looksFresh } from "./session-edge";
import { SessionCheckUnavailable } from "./session-check";

export { COOKIE, SESSION_TTL_MS }; // canonical home is session-edge.ts (middleware can't import node crypto)
export { SessionCheckUnavailable, isSessionCheckUnavailable, SESSION_CHECK_MESSAGE } from "./session-check"; // client-safe home: the error boundary reads it
// sessionEpoch is the user's session_version (a monotonic counter) baked in at login.
// A password change increments it server-side, so a cookie whose epoch != the current
// DB epoch is rejected on revalidated ops (invalidates stolen / pre-change cookies).
// The counter has no granularity gap, so a change in the same instant as a login is
// still caught (unlike the old second-resolution password_changed_at epoch).
export type Session = { accountId: string; email: string; role: string; emailVerified: boolean; sessionEpoch: number; userId: string; memberRole: string };

// Fail closed: a real secret is required everywhere except an EXPLICIT
// development/test environment. The public dev fallback must never apply when
// NODE_ENV is unset or anything else (staging/production) — otherwise a
// misconfigured box signs cookies with a public constant and admin sessions
// become forgeable (L-1).
function secret(): string {
  const s = process.env.SESSION_SECRET;
  if (s && s.length >= 16) return s;
  if (process.env.NODE_ENV === "development" || process.env.NODE_ENV === "test") {
    return "dev-secret-change-me-please-0001";
  }
  throw new Error("SESSION_SECRET must be set to at least 16 characters outside development");
}

function sign(payload: string): string {
  return crypto.createHmac("sha256", secret()).update(payload).digest("hex");
}

// createSession accepts an optional timestamp so TTL behaviour is testable.
// The signed payload carries the account context: {a: accountId, e: email, r: role,
// v: emailVerified, s: sessionEpoch, u: userId, m: memberRole, t: issuedAtMs}.
// `s` is the session_version baked in at login; a later password change increments
// the DB epoch, so this cookie no longer matches and revalidated ops reject it.
// `u` (userId) and `m` (memberRole in the active account) are required by shape;
// pass "" / "member" as placeholders until Task 3 wires in the real values.
export function createSession(accountId: string, email: string, role: string = "user", emailVerified: boolean = false, sessionEpoch: number = 0, userId: string = "", memberRole: string = "member", nowMs: number = Date.now()): string {
  const payload = Buffer.from(JSON.stringify({ a: accountId, e: email, r: role, v: emailVerified, s: sessionEpoch, u: userId, m: memberRole, t: nowMs })).toString("base64url");
  return `${payload}.${sign(payload)}`;
}

// markSessionVerified re-issues a live cookie with emailVerified=true and NOTHING
// else changed — the one mutation /verify is allowed to make. emailVerified is
// baked in at login, so a user who verified while already logged in kept seeing
// the "verify your email" banner until the 24h TTL rolled over, even though the
// DB (and the admin panel) said verified. issuedAt is carried over deliberately:
// refreshing the flag must not hand out extra session lifetime. Returns null
// unless the token verifies (HMAC + shape + TTL), so a tampered or expired
// cookie can never be laundered into a valid one here.
export function markSessionVerified(token: string | undefined): string | null {
  const s = readSession(token);
  if (!s) return null;
  const issuedAt = decodeSessionPayload(token)!.t;
  return createSession(s.accountId, s.email, s.role, true, s.sessionEpoch, s.userId, s.memberRole, issuedAt);
}

export function readSession(token: string | undefined): Session | null {
  if (!token) return null;
  const i = token.lastIndexOf(".");
  if (i < 0) return null;
  const payload = token.slice(0, i);
  const sig = token.slice(i + 1);
  const expected = sign(payload);
  try {
    if (sig.length !== expected.length || !crypto.timingSafeEqual(Buffer.from(sig), Buffer.from(expected))) {
      return null;
    }
    // shape + TTL live in session-edge so the middleware probe can never accept
    // a token this gate would reject (that asymmetry caused a redirect loop).
    // Shape now requires v (emailVerified), s (sessionEpoch), u (userId), and m
    // (memberRole) — pre-subuser tokens missing u are rejected; with a 24h TTL
    // one forced re-login is acceptable and is the F7-incident safeguard.
    if (!looksFresh(token)) return null;
    const o = decodeSessionPayload(token)!;
    return { accountId: o.a, email: o.e, role: o.r, emailVerified: o.v, sessionEpoch: o.s, userId: o.u, memberRole: o.m };
  } catch {
    return null;
  }
}

// requireSession() — the real auth gate. Call at the top of EVERY protected
// server component, route handler and mutating server action. Middleware only
// checks cookie presence (edge), so this HMAC verify is what actually protects.
// Returns the session ({accountId, email, role, ...}) so callers can scope by account.
//
// Pass { revalidate: true } on SENSITIVE / state-changing ops: it additionally
// re-reads the account's current epoch+role from the API and rejects the cookie
// (clears it + redirects to /login) if the password epoch has moved on — this is
// what invalidates a stolen/old cookie after a password change. If that probe
// cannot be read at all, it throws SessionCheckUnavailable instead and leaves
// the cookie alone (see revalidate below). Read-only page
// renders skip the round-trip (cheap), but they still carry the epoch and are
// gated by the same check the next time they perform a sensitive op.
export async function requireSession(opts?: { revalidate?: boolean }): Promise<Session> {
  const s = readSession((await cookies()).get(COOKIE)?.value);
  if (!s) redirect("/login");
  if (opts?.revalidate) return revalidate(s);
  return s;
}

// forceLogout clears the session cookie and redirects to /login — the exact
// "cookie is stale, drop it" outcome revalidate() already produces for a
// moved epoch or gone membership. Exported so an account-scoped page can
// reach the SAME outcome from a call-specific error (e.g. NotFound from
// listServers/getWallet when the caller's membership is gone) WITHOUT
// paying revalidate()'s per-render getUserSecurity round-trip — which is a
// real cost, not a hypothetical one, on a page that renders under
// LivePoller (every 8-10s, per open tab, forever). Deleting the cookie
// BEFORE calling redirect() matters: it's what stops a follow-up request
// from finding a still-valid-looking cookie and bouncing straight back to
// the page that just redirected away from it.
export async function forceLogout(): Promise<never> {
  (await cookies()).delete(COOKIE);
  redirect("/login"); // never returns — satisfies the Promise<never> return type
}

// memberRole is `undefined` when the field was ABSENT on the wire (server
// didn't set it — version skew during a rolling deploy, or the caller asked
// with no account context) and a plain string ("" included) when it was
// PRESENT — see the long comment on getUserSecurity in lib/api.ts and the
// wire-shape proof in internal/api/user_security_wire_test.go.
export type LiveSecurity = { role: string; sessionEpoch: number; memberRole: string | undefined };

// applySecurity folds the freshly-read security state into the cookie's session,
// or returns "reauth" when the cookie must be dropped. Two reasons to drop it:
// the password epoch moved on (existing guarantee), or the membership is
// PRESENT-and-empty — rendering an account the user was removed from is the bug
// ADR-0025 said could not happen because "membership is checked on every RPC".
// It wasn't. memberRole ABSENT (undefined) is a THIRD, safe case: the server
// didn't tell us anything (skew), so we carry the cookie's existing memberRole
// forward rather than reauth — a transient version-skew window during a
// rolling deploy must never look like "everyone lost their membership".
export function applySecurity(s: Session, cur: LiveSecurity): Session | "reauth" {
  if (cur.sessionEpoch !== s.sessionEpoch) return "reauth";
  if (cur.memberRole === "") return "reauth";
  const memberRole = cur.memberRole === undefined ? s.memberRole : cur.memberRole;
  return { ...s, role: cur.role, memberRole };
}

// revalidate re-reads the live epoch, role, and account membership for this
// session and forces a re-login when the cookie is stale — either the password
// epoch moved on (password changed elsewhere) or the membership is gone (the
// user was removed from / demoted out of the account). Those are the only two
// DEFINITIVE verdicts, and only they clear the cookie.
//
// A probe that could not be read at all (control-plane restarting on a
// deploy, cp()'s timeout, a 5xx) is not a verdict: it throws
// SessionCheckUnavailable and KEEPS the cookie (pnl-02). It still fails
// closed — the caller that needed a fresh session does not proceed — but it no
// longer logs out everyone who had the console open during a deploy. Deleting
// the cookie there did log them out even when the calling action swallowed the
// redirect: the Set-Cookie is written to the response at delete() time. A
// cookie we can't check stays bounded by its own 24h TTL.
//
// The returned session carries the FRESH role and memberRole so callers
// (e.g. requireAdmin, owner-only actions) see demotions immediately, not after
// the 24h TTL.
async function revalidate(s: Session): Promise<Session> {
  // Imported lazily: ./api pulls in "server-only", so a static import would taint
  // the pure-function callers (createSession/readSession) used in edge/unit tests.
  const { getUserSecurity } = await import("./api");
  let cur: LiveSecurity;
  try {
    cur = await getUserSecurity(s.userId, s.accountId);
  } catch (e) {
    throw new SessionCheckUnavailable({ cause: e });
  }
  const next = applySecurity(s, cur);
  if (next === "reauth") {
    (await cookies()).delete(COOKIE);
    redirect("/login");
  }
  return next;
}

// Admin gate: valid session AND role=admin. Always revalidates so a demoted admin
// loses the UI immediately (role is re-read from the DB) AND a stale cookie is
// rejected. Non-admins get 404 (don't reveal the area exists).
export async function requireAdmin(): Promise<Session> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") notFound();
  return s;
}

// canSeeAdminArea: pure predicate — true iff a role may READ the admin area.
// Extracted for unit-testability without mocks (like shouldRedirect below), and
// shared with the nav so the link and the gate can never disagree about who
// gets in. READ only: what may be CHANGED is a separate, admin-only question.
export function canSeeAdminArea(role: string): boolean {
  return role === "admin" || role === "staff";
}

// Staff gate: the read-only pages of the admin area. Always revalidates,
// exactly like requireAdmin, so a revoked staff member loses the area on their
// next request rather than at cookie expiry. Mutating server actions keep their
// own `s.role !== "admin"` check — this gate decides which pages render, never
// what may be changed.
export async function requireStaff(): Promise<Session> {
  const s = await requireSession({ revalidate: true });
  if (!canSeeAdminArea(s.role)) notFound();
  return s;
}

// canOpenAdminShell: may this role OPEN the admin area at all? A superset of
// canSeeAdminArea by exactly one role — "reviewer" (ADR-0082), who needs the
// shell to reach /dashboard/admin/contributions and nothing else.
//
// Deliberately NOT folded into canSeeAdminArea: that predicate also gates
// adminServerLogsAction, which streams docker logs of any server. The two
// questions ("may open the shell" / "may read admin data") happen to have the
// same answer for admin and staff and a different one for reviewer, so they
// stay two predicates.
export function canOpenAdminShell(role: string): boolean {
  return canSeeAdminArea(role) || role === "reviewer";
}

// adminEntryHref: where the account menu's "Admin" entry sends this role, or
// null for no entry at all. Derived from the same two predicates the pages gate
// on, so the link and the gate cannot disagree: a role that may read the admin
// area lands on the Overview; a role that may only open the shell (reviewer,
// ADR-0082) lands on the one page that shell admits it to. A single hard-coded
// /dashboard/admin sent a reviewer into the Overview's requireStaff() — a 404 —
// on their first click (prod, 2026-09-21).
export function adminEntryHref(role: string): string | null {
  if (canSeeAdminArea(role)) return "/dashboard/admin";
  if (canOpenAdminShell(role)) return "/dashboard/admin/contributions";
  return null;
}

// Shell gate: the admin area's layout and the one page a reviewer may open.
// Every OTHER admin page keeps requireStaff(), so a reviewer who walks to it
// gets the same 404 a customer does — the shell admits, the page refuses.
export async function requireAdminShell(): Promise<Session> {
  const s = await requireSession({ revalidate: true });
  if (!canOpenAdminShell(s.role)) notFound();
  return s;
}

// shouldRedirect: pure helper — true iff the raw cookie token holds a valid
// (HMAC-verified, in-TTL) session. Extracted for unit-testability without mocks.
export function shouldRedirect(token: string | undefined): boolean {
  return readSession(token) !== null;
}

// redirectIfSession: authoritative "already logged in" bounce for the login/signup
// pages. The middleware no longer bounces /login → /dashboard on cookie PRESENCE
// (that paired with requireSession's HMAC reject to cause ERR_TOO_MANY_REDIRECTS
// on an in-window but invalid-signature cookie). This HMAC-verifies, so it can
// never disagree with requireSession. Renders the form when the session is invalid.
export async function redirectIfSession(to: string): Promise<void> {
  if (shouldRedirect((await cookies()).get(COOKIE)?.value)) redirect(to);
}
