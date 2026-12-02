import { NextRequest, NextResponse } from "next/server";
import { COOKIE, looksFresh } from "@/lib/session-edge";

// Staleness-aware /dashboard gate. The real auth gate is requireSession() (HMAC
// verify) at the top of every protected page, route handler and mutating server
// action — a forged in-window cookie passes here but is rejected there. Edge
// runtime has no Node crypto, so signature verification lives server-side; what
// we CAN check here is the unverified issued-at, so an expired (>TTL) or garbage
// cookie is treated as absent and dropped.
// This middleware deliberately does NOT bounce /login|/signup → /dashboard on
// cookie presence: that presence-bounce paired with requireSession's HMAC reject
// caused ERR_TOO_MANY_REDIRECTS for an in-window but invalid-signature cookie
// (e.g. after SESSION_SECRET rotation; seen in prod 2026-06-12, F7). The
// "already-logged-in → /dashboard" redirect now lives on the login/signup pages
// via redirectIfSession() (full HMAC), which can never disagree with this gate.
// Self-hosted standalone Next derives req.url's origin from the internal bind
// address (localhost:3000), not the public Host header, and the edge runtime
// rejects relative Location values — so the redirect origin is rebuilt from
// the proxy headers via publicOrigin (shared with the /verify route),
// restricted to the DNS zone we own (ADR-0019) to rule out host-header
// open redirects.
import { publicOrigin } from "@/lib/public-origin";
import { isNavigation } from "@/lib/request-kind";
import { SESSION_ENDED_MESSAGE } from "@/lib/session-check";

const redirect = (req: NextRequest, to: string) =>
  NextResponse.redirect(`${publicOrigin(req.headers, req.nextUrl.host, req.nextUrl.protocol.replace(":", ""))}${to}`);

// Everything under /dashboard/servers/<id>/ is a raw route handler — file
// download, server icon, diagnostics, tick history, backup download (the
// upload routes skip this middleware, see the matcher) — and no page lives
// there. fetch() follows a redirect, so page script calling one of them
// without a live cookie got /login's 200: the icon card read its HTML as
// "server-icon.png … not a PNG", and an icon POST re-sent to /login read as
// "Saved". Script gets the readable 401 authorizeServerRoute gives a session a
// verdict just ended; a navigation (a download link) still goes to /login.
const SERVER_ROUTE = /^\/dashboard\/servers\/[^/]+\/./;

// That 401. A present (so stale) cookie is dropped on it, as on every other
// response below.
function sessionEnded(hadCookie: boolean): NextResponse {
  const res = new NextResponse(SESSION_ENDED_MESSAGE, { status: 401 });
  if (hadCookie) res.cookies.delete(COOKIE);
  return res;
}

export function middleware(req: NextRequest) {
  const p = req.nextUrl.pathname;
  const raw = req.cookies.get(COOKIE)?.value;
  const fresh = looksFresh(raw);
  if (!fresh && SERVER_ROUTE.test(p) && !isNavigation(req)) return sessionEnded(raw !== undefined);
  // a present-but-stale cookie is dropped on whatever response goes out
  const drop = (res: NextResponse) => {
    if (raw !== undefined && !fresh) res.cookies.delete(COOKIE);
    return res;
  };
  if (p.startsWith("/dashboard") && !fresh) {
    const next = encodeURIComponent(p + req.nextUrl.search);
    return drop(redirect(req, `/login?next=${next}`));
  }
  return drop(NextResponse.next());
}

// Big-body API routes (files/upload, mods/upload, import) are EXCLUDED from
// the matcher: Next clones the body of every middleware-matched request and
// silently truncates it at experimental.middlewareClientMaxBodySize (10 MiB
// default) — the root cause of the elmsmp axyronac incident (14.5 MB jar →
// 10.48 MB on disk, plugin silently skipped). Raising the limit instead would
// buffer up to ~2× the body per concurrent upload in panel RAM (OOM risk at
// 8+8+4 concurrent upload slots), so exclusion is the fix. These routes lose
// nothing: each begins with authorizeServerRoute() (lib/routeAuth.ts — a
// revalidated requireSession(), the real auth gate, plus a same-origin check)
// and the control-plane enforces the real size caps (512 MB files /
// 100 MB mods / 512 MB import) plus the x-upload-size integrity check.
// Adding a new big-body route under /dashboard? Exclude it here too —
// otherwise bodies >10 MiB will be cut (now loudly: HTTP 400 + a panel-log
// "Request body exceeded" warning, courtesy of the integrity check).
export const config = {
  matcher: [
    "/dashboard",
    "/dashboard/((?!servers/[^/]+/(?:files/upload|mods/upload|import)/?$).*)",
    "/login",
    "/signup",
  ],
};
