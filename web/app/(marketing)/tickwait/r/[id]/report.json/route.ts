import { getTickWaitReport, ApiError } from "@/lib/api";
import { TICKWAIT_ID_RE } from "@/lib/tickwait-format";

// The raw report behind /tickwait/r/<id> (ADR-0105): the API-validated payload,
// byte for byte, so anyone can check the page's arithmetic. Not indexed, like
// the page itself. Rendered per request like the page (cp() never caches), but
// browsers may keep it for a minute (max-age=60), so a deleted report's JSON
// can outlive its page by up to that.
export const dynamic = "force-dynamic";

export async function GET(_req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const headers = { "x-robots-tag": "noindex" };
  if (!TICKWAIT_ID_RE.test(id)) return new Response("not found\n", { status: 404, headers });
  try {
    const r = await getTickWaitReport(id);
    return new Response(r.payloadJson, {
      headers: { ...headers, "content-type": "application/json; charset=utf-8", "cache-control": "public, max-age=60" },
    });
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return new Response("not found\n", { status: 404, headers });
    return new Response("temporarily unavailable\n", { status: 503, headers });
  }
}
