import { authorizeServerRoute } from "@/lib/routeAuth";
import { listServerDiagnostics, runServerDiagnostic, ApiError } from "@/lib/api";

// Lag-diagnostics list (GET) + run-now (POST), owner-scoped. Own route
// handler rather than a server-component fetch, for the same two reasons
// tick-history/route.ts documents:
//
//  1. Cadence. The diagnostics card (Task 12) polls on its own clock while
//     open, independent of the page's render cycle.
//  2. Scoping. Next's data cache keys on the request, and trusting it to
//     carry the x-account-id header would stake another account's lag
//     history — a real record of what their server was doing — on an
//     assumption instead of a per-request check. Ownership is verified here
//     every time, exactly like tick-history and the file/mod proxies.
//
// Auth idiom mirrors tick-history/route.ts: authorizeServerRoute (a
// revalidated session, a same-origin check on the POST, then owner-or-admin
// with the admin fallback through adminListServers), then the
// control-plane call carries the service key server-side only.
export async function GET(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const auth = await authorizeServerRoute(req, id, { allowAdmin: true });
  if (!auth.ok) return auth.response;
  const { session: s, owner } = auth;

  try {
    // Admin fallback above may have set owner to the CUSTOMER's account —
    // account stays owner, user is whoever is acting (s.userId).
    const diagnostics = await listServerDiagnostics(id, { account: owner, userId: s.userId });
    return new Response(JSON.stringify({ diagnostics }), {
      headers: { "Content-Type": "application/json", "Cache-Control": "no-store" },
    });
  } catch (e) {
    // Status is always forwarded verbatim (mirrors files/download and
    // tick-history: the panel gets a real 503/404/etc., never a misleading
    // catch-all). The BODY is a narrower call: internal/api/diagnostics.go's
    // non-429 paths (list/cooldown-check/insert errors, :90/:116/:170) wrap
    // the underlying error with %v — that's uncurated, and for the manual
    // diagnose path in particular it can be a raw grpc-go dial failure
    // against the owning node's INTERNAL cluster address (task-11 review,
    // Important 1). files/download's forward-the-body precedent doesn't
    // apply here: every error it forwards is a fixed, curated string
    // (internal/api/files.go has no %v-wrapped error on that path) — lag
    // diagnostics doesn't have that property, so we can't reuse the
    // precedent for the general case. 429 (ResourceExhausted, the cooldown
    // gate) is the one status whose message is curated — see
    // manualDiagnosticCooldown's two ResourceExhausted strings,
    // internal/api/diagnostics.go:120-121,146-147 — and is exactly the case
    // the panel needs the real text for ("try again at ..."), so it alone
    // is forwarded; everything else falls back to a fixed string like
    // tick-history's "Tick history unavailable".
    const status = e instanceof ApiError ? e.status : 502;
    const body = e instanceof ApiError && status === 429 ? e.message : "Diagnostics unavailable";
    return new Response(body, { status });
  }
}

export async function POST(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const auth = await authorizeServerRoute(req, id, { allowAdmin: true });
  if (!auth.ok) return auth.response;
  const { session: s, owner } = auth;

  try {
    const diagnostic = await runServerDiagnostic(id, { account: owner, userId: s.userId });
    return new Response(JSON.stringify(diagnostic), {
      headers: { "Content-Type": "application/json", "Cache-Control": "no-store" },
    });
  } catch (e) {
    // codes.ResourceExhausted from the control-plane's cooldown gate arrives
    // here as an ApiError with status 429 (grpc-gateway's default
    // HTTPStatusFromCode mapping), carrying a CURATED message (see
    // internal/api/diagnostics.go:120-121,146-147) — that one is forwarded
    // verbatim so the panel can show its own honest "try again later" using
    // the control-plane's own reason. Every OTHER status here is NOT
    // curated the same way: RunServerDiagnostic's Unavailable path
    // (internal/api/diagnostics.go:156) wraps whatever Router.Diagnose
    // returned with %v, and that can be a live grpc-go dial failure against
    // the owning node's internal cluster address when the node is down mid
    // manual-diagnose — a normal prod event, not a hypothetical (task-11
    // review, Important 1). Leaking that address to the browser is why only
    // the 429 case forwards its body; everything else falls back to a fixed
    // string, same idiom as tick-history/route.ts.
    const status = e instanceof ApiError ? e.status : 502;
    const body = e instanceof ApiError && status === 429 ? e.message : "Diagnostic run unavailable";
    return new Response(body, { status });
  }
}
