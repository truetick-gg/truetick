import { authorizeServerRoute } from "@/lib/routeAuth";

// Server-icon upload proxy: authorizeServerRoute (same-origin POST, a
// revalidated session, owner-OR-admin ownership) gates it BEFORE any bytes are
// forwarded. The control-plane
// enforces the real limits: 1 MB upload cap and 64×64 PNG validation.
export async function POST(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const auth = await authorizeServerRoute(req, id, { allowAdmin: true });
  if (!auth.ok) return auth.response;
  const base = process.env.CONTROLPLANE_URL ?? "http://127.0.0.1:8080";
  let upstream: Response;
  try {
    upstream = await fetch(`${base}/v1/servers/${encodeURIComponent(id)}/server-icon`, {
      method: "POST",
      headers: { "x-api-key": process.env.MCHOST_API_KEY ?? "" },
      body: req.body,
      // @ts-expect-error duplex is required by undici for streaming bodies
      duplex: "half",
    });
  } catch {
    return new Response("upload too large or interrupted", { status: 413 });
  }
  if (!upstream.ok) return new Response(await upstream.text(), { status: upstream.status });
  return new Response(null, { status: 204 });
}
