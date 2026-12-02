import { authorizeServerRoute } from "@/lib/routeAuth";

// File-download proxy: authorizeServerRoute (a revalidated session, then
// ownership) gates it BEFORE any bytes are forwarded (owner-or-admin). Mirrors
// the upload proxy pattern exactly. The control-plane fetch carries the service x-api-key
// (server-only); the browser never touches it. The body is STREAMED so large
// log files never materialize in the panel process. The control-plane enforces
// path-jail and file-size limits; we forward its error status verbatim (e.g. a
// 503 node-unavailable stays a 503, not a misleading 404), matching the upload proxy.
export async function GET(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const auth = await authorizeServerRoute(req, id, { allowAdmin: true });
  if (!auth.ok) return auth.response;
  const path = new URL(req.url).searchParams.get("path") ?? "";

  const base = process.env.CONTROLPLANE_URL ?? "http://127.0.0.1:8080";
  const upstream = await fetch(
    `${base}/v1/servers/${encodeURIComponent(id)}/files/download?path=${encodeURIComponent(path)}`,
    { headers: { "x-api-key": process.env.MCHOST_API_KEY ?? "" } },
  );
  if (!upstream.ok) return new Response(await upstream.text(), { status: upstream.status });
  if (!upstream.body) return new Response("Not found", { status: 404 });
  return new Response(upstream.body, {
    headers: {
      "Content-Type": upstream.headers.get("Content-Type") ?? "application/octet-stream",
      "Content-Disposition": upstream.headers.get("Content-Disposition") ?? `attachment; filename="download"`,
    },
  });
}
