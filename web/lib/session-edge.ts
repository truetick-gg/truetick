// Edge-safe session constants and staleness probe. The middleware runs in the
// edge runtime (no node crypto), so it can never VERIFY a session — the HMAC
// gate is requireSession() in lib/session.ts. What it can do is read the
// unverified payload's issued-at and treat an expired or undecodable cookie as
// absent (and drop it), which breaks the /login <-> /dashboard redirect loop a
// >TTL cookie used to cause: requireSession() bounced to /login, the
// presence-only middleware bounced back, ERR_TOO_MANY_REDIRECTS.
// A forged in-window timestamp still passes here and still fails the HMAC gate
// — that only loops the forger themselves; honest browsers always carry tokens
// we minted.

export const COOKIE = "tt_session";
export const SESSION_TTL_MS = 24 * 60 * 60 * 1000; // 24h

// Mirrors readSession's payload-shape gate: {a,e,r: string, v: boolean, s,t: number, u,m: string}.
// `s` is the session epoch (the user's session_version, a monotonic counter) baked
// in at login; a password change increments it server-side so old cookies go stale.
// A token the server would reject by shape (e.g. pre-role {a,e,t}, pre-verify
// {a,e,r,t}, pre-epoch {a,e,r,v,t}, or pre-subuser {a,e,r,v,s,t} minted by an
// older panel) must count as stale here too, or the bounce loop returns.
// `u` (userId) is required: a missing/empty u means this is a pre-subuser token —
// it must be rejected so old cookies force a clean re-login after deploy (F7 safeguard).
export function decodeSessionPayload(token: string | undefined): { a: string; e: string; r: string; v: boolean; s: number; t: number; u: string; m: string } | null {
  if (!token) return null;
  const i = token.lastIndexOf(".");
  if (i < 0) return null;
  const b64 = token.slice(0, i).replace(/-/g, "+").replace(/_/g, "/");
  try {
    const o = JSON.parse(atob(b64 + "=".repeat((4 - (b64.length % 4)) % 4)));
    if (typeof o.a !== "string" || typeof o.e !== "string" || typeof o.r !== "string" || typeof o.v !== "boolean" || typeof o.s !== "number" || typeof o.t !== "number") return null;
    // u (userId) is required and non-empty — pre-subuser tokens lack it, and an
    // empty string is the same absence by another shape; both must be rejected
    // so old cookies force a clean re-login after deploy (F7 safeguard).
    if (typeof o.u !== "string" || o.u === "") return null;
    if (typeof o.m !== "string") return null;
    return o;
  } catch {
    return null;
  }
}

export function looksFresh(token: string | undefined, nowMs: number = Date.now()): boolean {
  const o = decodeSessionPayload(token);
  return o !== null && nowMs - o.t <= SESSION_TTL_MS && nowMs - o.t >= -60_000;
}
