import { requireSession } from "@/lib/session";

// Assistant proxy (ADR-0099). Forwards the SESSION's own account and user —
// unlike diagnostics/route.ts there is no admin fallback to the customer's
// account: the control plane requires real membership, so an admin's chat is
// never run with owner rights or billed to the customer. The service key stays
// server-side; the SSE body is piped through untouched.
//
// force-dynamic: requireSession() already reads the session cookie via
// next/headers, which opts a route handler out of static rendering on its
// own — but that's an implicit rule an unrelated refactor (dropping the
// cookie read, adding a cached wrapper) could silently break, and a control
// mistake here is exactly the incident class this route can't afford: a
// second viewer's browser replaying a cached SSE stream (someone else's
// assistant reply) or a cached "thread" GET. Forcing it is the same
// belt-and-suspenders as the upstream fetches' own `cache: "no-store"` below.
export const dynamic = "force-dynamic";

const ACTIONS = new Set(["turn", "new", "delete", "escalate", "solved", "apply", "undo"]);

function upstream(id: string, path: string) {
  const base = process.env.CONTROLPLANE_URL ?? "http://127.0.0.1:8080";
  return `${base}/v1/servers/${encodeURIComponent(id)}/assistant/${path}`;
}

function headers(s: { accountId: string; userId: string }): Record<string, string> {
  return {
    "x-api-key": process.env.MCHOST_API_KEY ?? "",
    "X-Account-Id": s.accountId,
    "X-User-Id": s.userId,
    "Content-Type": "application/json",
  };
}

export async function GET(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const s = await requireSession();
  const res = await fetch(upstream(id, "thread"), { headers: headers(s), cache: "no-store", signal: req.signal });
  if (!res.ok) return new Response("Not found", { status: 404 });
  return new Response(res.body, { headers: { "Content-Type": "application/json", "Cache-Control": "no-store" } });
}

export async function POST(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const s = await requireSession();
  let body: { action?: string; text?: string; note?: string; solved?: boolean; actionId?: string; decision?: string; turnId?: string };
  try {
    body = await req.json();
  } catch {
    return new Response("Bad request", { status: 400 });
  }
  if (!body.action || !ACTIONS.has(body.action)) return new Response("Bad request", { status: 400 });
  const payload =
    body.action === "turn" ? { text: String(body.text ?? "").slice(0, 8000) }
    : body.action === "escalate" ? { note: String(body.note ?? "").slice(0, 4000) }
    : body.action === "solved" ? { solved: Boolean(body.solved) }
    // S2: the ids are opaque strings the drawer got from GET /thread; the
    // control plane checks they belong to this session's account, user and
    // server before touching anything.
    : body.action === "apply" ? { actionId: String(body.actionId ?? "").slice(0, 64), decision: body.decision === "apply" ? "apply" : "dismiss" }
    : body.action === "undo" ? { turnId: String(body.turnId ?? "").slice(0, 64) }
    : {};
  // signal: req.signal — closing the tab (or navigating away) mid-turn must
  // cancel the forwarded control-plane call, not let it run to completion or
  // the 240s TurnTimeout burning model calls/tools/budget for a client no
  // longer listening (task-14 review r1, Important, plan-mandated).
  const res = await fetch(upstream(id, body.action), { method: "POST", headers: headers(s), body: JSON.stringify(payload), cache: "no-store", signal: req.signal });
  if (body.action === "turn" && res.ok) {
    return new Response(res.body, { headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" } });
  }
  if ((body.action === "apply" || body.action === "undo") && res.ok) {
    return new Response(res.body, { headers: { "Content-Type": "application/json", "Cache-Control": "no-store" } });
  }
  // Curated statuses only (409 busy, 400 bad input, 503 support down); the
  // control plane's bodies on these paths are fixed strings.
  const text = res.status === 409 || res.status === 400 || res.status === 503 ? await res.text() : res.ok ? "" : "Unavailable";
  return new Response(text || null, { status: res.status });
}
