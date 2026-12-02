import { NextResponse, type NextRequest } from "next/server";
import { verifyEmail } from "@/lib/api";
import { publicOrigin } from "@/lib/public-origin";
import { markSessionVerified, readSession } from "@/lib/session";
import { COOKIE, SESSION_TTL_MS, decodeSessionPayload } from "@/lib/session-edge";

// Public verify endpoint (no requireSession): the link in the verification email
// lands here. It marks the email verified and never MINTS a session (L-18): a
// phished /verify?token=<attacker-token> link would otherwise silently log the
// victim into the ATTACKER's account (login fixation). Failures bounce to login
// with a friendly flag. Redirect targets are built via publicOrigin, NOT req.url
// — standalone Next derives req.url from the internal bind address
// (localhost:3000), which leaked into the post-verify redirect in prod.
//
// It DOES refresh a session already live in this browser when that session
// belongs to the user we just verified (see refreshOwnSession). Without it the
// click looked like a no-op: emailVerified is baked into the cookie at login, so
// the dashboard kept nagging "verify your email" off the stale cookie for up to
// the full 24h TTL while the DB and the admin panel already said verified — and
// /login bounced the still-logged-in user straight back to /dashboard, so they
// never even saw the ?verified=1 flag.
export async function GET(req: NextRequest): Promise<NextResponse> {
  const u0 = new URL(req.url);
  const origin = publicOrigin(req.headers, u0.host, u0.protocol.replace(":", ""));
  const token = u0.searchParams.get("token");
  if (!token) return NextResponse.redirect(`${origin}/login?verify=failed`);
  let verified: { userId: string };
  try {
    verified = await verifyEmail(token);
  } catch {
    return NextResponse.redirect(`${origin}/login?verify=failed`);
  }
  return refreshOwnSession(req, origin, verified) ?? NextResponse.redirect(`${origin}/login?verified=1`);
}

// Rewriting the verified flag on a live cookie is safe ONLY when that cookie
// belongs to the very user the token just verified. The key is userId and
// nothing else: email verification is a property of the USER, not of an account
// (an account can hold several sub-users, each with their own address), and
// switchAccountAction re-mints the cookie against another account the same
// person belongs to — matching on accountId would leave those sessions stuck on
// the stale banner. Everything else — no cookie, someone else's cookie, a
// tampered or expired one, a session whose userId is unknown — returns null and
// falls through to the untouched /login path, so no session is ever created or
// pointed at another account (L-18 holds). Empty userIds never count as a match,
// or a pre-subuser cookie and a userId-less API reply would "agree" on "".
function refreshOwnSession(
  req: NextRequest,
  origin: string,
  verified: { userId: string },
): NextResponse | null {
  const cookie = req.cookies.get(COOKIE)?.value;
  const s = readSession(cookie);
  if (!s || !s.userId || s.userId !== verified.userId) return null;
  const refreshed = markSessionVerified(cookie);
  if (!refreshed) return null;
  const res = NextResponse.redirect(`${origin}/dashboard?verified=1`);
  // maxAge tracks what is LEFT of the original session, not a fresh 24h —
  // markSessionVerified keeps the issued-at, so a browser told to hold the
  // cookie longer would only be handed a token the server already rejects.
  const issuedAt = decodeSessionPayload(refreshed)!.t;
  res.cookies.set(COOKIE, refreshed, {
    httpOnly: true,
    sameSite: "lax",
    path: "/",
    secure: process.env.NODE_ENV === "production",
    maxAge: Math.max(1, Math.floor((issuedAt + SESSION_TTL_MS - Date.now()) / 1000)),
  });
  return res;
}
