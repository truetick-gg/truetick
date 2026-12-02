import { authorizeServerRoute } from "@/lib/routeAuth";
import { getServerTickHistory, ApiError } from "@/lib/api";
import { bucketize, summarizeWindow, type TickHistoryPayload } from "@/lib/tick-buckets";

// Tick-history JSON for the panel's chart. Exists as our own handler rather
// than a server-component fetch for two reasons:
//
//  1. Cadence. LivePoller refreshes the page every 4s, and cp() is no-store —
//     a server-rendered history re-pulled every minute row on every one of
//     those ticks. Minute buckets only change once a minute by construction
//     (buckets.go writes a closed minute), so the chart polls on its own,
//     slower clock.
//  2. Scoping. Next's data cache keys on the request, and relying on it to
//     include the x-account-id header would be trusting an assumption with
//     another account's server history as the stake. Here ownership is
//     checked per request, exactly like the file/mod proxies.
//
// Auth idiom mirrors files/download/route.ts: authorizeServerRoute (a
// revalidated session, then owner-or-admin), then the control-plane call
// carries the service key server-side only.
const WINDOWS = new Set([1, 6, 24, 168]);
const DEFAULT_HOURS = 24;

export async function GET(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const auth = await authorizeServerRoute(req, id, { allowAdmin: true });
  if (!auth.ok) return auth.response;
  const { session: s, owner } = auth;
  const asked = Number(new URL(req.url).searchParams.get("hours"));
  // Only the windows the UI offers. The backend clamps to [1,720] anyway, but
  // an arbitrary caller-chosen window would let one request pull 720h of rows
  // through a path meant to serve four fixed choices.
  const hours = WINDOWS.has(asked) ? asked : DEFAULT_HOURS;

  let history;
  try {
    // Admin fallback above may have set owner to the CUSTOMER's account —
    // account stays owner, user is whoever is acting (s.userId).
    history = await getServerTickHistory(id, hours, { account: owner, userId: s.userId });
  } catch (e) {
    // Mirror the file proxies: forward the control-plane's own status instead
    // of letting the error escape as an unhandled 500. The panel then renders
    // its honest "couldn't load" state, which is a truthful account of what
    // happened; an exception page is not.
    return new Response("Tick history unavailable", { status: e instanceof ApiError ? e.status : 502 });
  }

  const asOfMs = Date.now();
  // The window the BACKEND applied (post-clamp), never the one we asked for.
  // lib/api.ts documents that a successful call always reports what it
  // applied, so there is nothing to fall back to — substituting our own ask
  // here would report a window the data does not come from.
  const appliedHours = history.hours;
  const domainEndMs = asOfMs;
  const domainStartMs = domainEndMs - appliedHours * 3_600_000;

  const { buckets, bucketMinutes } = bucketize(history.minutes, { domainStartMs, domainEndMs });
  const payload: TickHistoryPayload = {
    hours: appliedHours,
    asOfMs,
    domainStartMs,
    domainEndMs,
    bucketMinutes,
    buckets,
    summary: summarizeWindow(history.minutes, { domainStartMs, domainEndMs }),
    // Derived from the BUCKETS the chart actually draws, never the raw rows:
    // a tail-carrying minute that doesn't survive bucketize's own domain
    // filter must not be able to turn the p95 axis on over an empty plot —
    // hasP95 has to mean precisely "the buckets carry a tail", which is what
    // the chart's own panel gate and the panel's absence-reason line already
    // assume it means.
    hasP95: buckets.some((b) => (b.p95Max ?? 0) > 0),
  };
  return new Response(JSON.stringify(payload), {
    headers: { "Content-Type": "application/json", "Cache-Control": "no-store" },
  });
}
