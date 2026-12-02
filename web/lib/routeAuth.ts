// Next's own predicate for the error redirect() throws; not re-exported from
// next/navigation. If an upgrade moves it, the build fails here, loudly.
import { isRedirectError } from "next/dist/client/components/redirect-error";
import { requireSession, type Session } from "@/lib/session";
import { isSessionCheckUnavailable, SESSION_CHECK_MESSAGE, SESSION_ENDED_MESSAGE } from "@/lib/session-check";
import { isNavigation } from "@/lib/request-kind";
import { callerOf } from "@/lib/caller";
import { getServer, adminListServers, ApiError } from "@/lib/api";
import { publicOrigin } from "@/lib/public-origin";

// The one gate for the raw per-server route handlers under
// /dashboard/servers/[id]/ (file upload/download, world import, jar upload,
// server icon, backup download, diagnostics, tick history). They move whole
// worlds and jars with the SERVICE key — the control-plane trusts the panel
// for them — so this is where the tenant boundary actually is (sec-03):
//
//  1. A state-changing request (anything but GET/HEAD) must provably come from
//     the panel's own pages (isSameOriginRequest). Server actions get Next's
//     own Origin check; route handlers get none, and the session cookie is
//     SameSite=Lax, so a same-site sibling origin (stats., status., any
//     subdomain of the zone) could otherwise POST an import or a jar with the
//     visitor's cookie.
//  2. The session is REVALIDATED: a cookie a password change revoked, or a
//     removed member's, is refused and cleared — requireSession() alone let
//     it keep moving data for its 24 h TTL. A download link (a navigation)
//     goes to /login; a fetch() gets 401 with a readable reason instead (see
//     below). The live role also decides the admin override, so a demoted
//     admin loses it at once. A probe that can't be read answers 503 with a
//     readable reason and keeps the cookie (the upload UIs print the body).
//  3. Ownership, as each route always had it: the server must belong to the
//     session's account, or — where allowAdmin — the session is a platform
//     admin (resolving the owner through the admin listing when GetServer
//     404s for a foreign caller). Anything else is a 404, never a hint that
//     the server exists.
//
// On success `owner` is the SERVER OWNER's account id: the account every
// server-scoped control-plane call must carry (with the acting session's
// userId), which for an admin is the customer's account, not the admin's.
export type ServerRouteAuth =
  | { ok: true; session: Session; owner: string }
  | { ok: false; response: Response };

// The 401 body: the upload, import, icon and diagnostics UIs print it as is.
// Defined beside SESSION_CHECK_MESSAGE, where the edge middleware can read it.
export { SESSION_ENDED_MESSAGE };

export async function authorizeServerRoute(req: Request, id: string, opts: { allowAdmin: boolean }): Promise<ServerRouteAuth> {
  const mutating = req.method !== "GET" && req.method !== "HEAD";
  if (mutating && !isSameOriginRequest(req)) {
    // "Couldn't confirm", not "did not come from": with neither header the
    // check cannot tell where the request came from at all.
    return { ok: false, response: new Response("Request refused: we couldn't confirm it came from the TrueTick panel.", { status: 403 }) };
  }
  let s: Session;
  try {
    s = await requireSession({ revalidate: true });
  } catch (e) {
    if (isSessionCheckUnavailable(e)) return { ok: false, response: new Response(SESSION_CHECK_MESSAGE, { status: 503 }) };
    // No session, or one a password change or a membership removal just
    // ended — requireSession has cleared that cookie already and redirects to
    // /login. A navigation (a download link) follows the redirect to the login
    // page. fetch() would follow it too: a 307 re-sends the upload to /login,
    // and the login page's 200 reads as success to every upload UI. So a
    // script gets a readable 401 instead; the cleared cookie rides on it all
    // the same (Next merges cookies() writes into the returned Response).
    if (isRedirectError(e) && !isNavigation(req)) {
      return { ok: false, response: new Response(SESSION_ENDED_MESSAGE, { status: 401 }) };
    }
    throw e;
  }
  const owner = await resolveOwner(id, s, opts.allowAdmin);
  if (!owner) return { ok: false, response: new Response("Not found", { status: 404 }) };
  return { ok: true, session: s, owner };
}

// Browsers attach Sec-Fetch-Site (Fetch Metadata) and Origin to a
// cross-origin POST, and page script can neither forge nor strip them. Every
// signal present must say "the panel itself"; a request carrying neither
// cannot show it came from the panel and is refused too. The Fetch standard
// has a browser send Origin on every non-GET/HEAD request, and under the
// panel's Referrer-Policy (strict-origin-when-cross-origin, next.config.mjs)
// that is the page's real origin, never "null" — so Origin alone is enough
// for browsers without Fetch Metadata (Safari before 16.4). The panel's origin
// is rebuilt from the proxy headers (publicOrigin, restricted to our DNS
// zone): in production req.url carries Next's bind address, localhost:3000.
export function isSameOriginRequest(req: Request): boolean {
  const site = req.headers.get("sec-fetch-site");
  const origin = req.headers.get("origin");
  if (site === null && origin === null) return false;
  if (site !== null && site !== "same-origin") return false;
  if (origin !== null) {
    const url = new URL(req.url);
    if (origin !== publicOrigin(req.headers, url.host, url.protocol.replace(":", "")) && !isLocalDevOrigin(req, url, origin)) return false;
  }
  return true;
}

// `next dev` on another port (a second worktree: -p 3001) or opened by a LAN
// address: publicOrigin keeps only localhost:3000 and 127.0.0.1:3000 — it also
// builds redirects, where anything else must collapse to production — so the
// panel's own POSTs were all refused there. In development only, the origin
// the request was sent to (its Host header) is the panel's too: a browser sets
// Host to the server it is talking to, and a page on any other origin still
// sends its own Origin. A production build compiles this branch out (Next
// inlines NODE_ENV).
function isLocalDevOrigin(req: Request, url: URL, origin: string): boolean {
  return process.env.NODE_ENV === "development" && origin === `${url.protocol}//${req.headers.get("host")}`;
}

// The server owner's account id, or null when this session may not touch the
// server. A GetServer failure of any kind stays a 404, as it always was here.
async function resolveOwner(id: string, s: Session, allowAdmin: boolean): Promise<string | null> {
  try {
    const srv = await getServer(id, callerOf(s));
    // Server.accountId is optional on the wire (lib/api.ts): a record that
    // can't name its owner is never served against a guess.
    if (!srv.accountId) return null;
    if (srv.accountId === s.accountId) return srv.accountId;
    return allowAdmin && s.role === "admin" ? srv.accountId : null;
  } catch (e) {
    // GetServer is server-scoped (x-account-id must be the owner), so an admin
    // acting on another tenant's server gets NotFound first and finds the
    // owner through the admin listing instead.
    if (allowAdmin && s.role === "admin" && e instanceof ApiError && e.status === 404) {
      return (await adminListServers(callerOf(s))).find((r) => r.server.id === id)?.server.accountId || null;
    }
    return null;
  }
}
