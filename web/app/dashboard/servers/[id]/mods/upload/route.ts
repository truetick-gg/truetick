import { authorizeServerRoute } from "@/lib/routeAuth";

// Jar-upload proxy: authorizeServerRoute (same-origin POST, a revalidated
// session, then OWNER-ONLY ownership) gates it before any bytes are forwarded
// (managed mods are owner-scoped — no
// admin override, unlike world-import). The control-plane fetch carries the
// service x-api-key; the browser never sees it. The body is STREAMED
// (duplex:"half") so a 100 MB jar never materializes in the panel process.
export async function POST(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const auth = await authorizeServerRoute(req, id, { allowAdmin: false });
  if (!auth.ok) return auth.response;
  const filename = new URL(req.url).searchParams.get("filename") ?? "";
  const base = process.env.CONTROLPLANE_URL ?? "http://127.0.0.1:8080";
  const headers: Record<string, string> = { "x-api-key": process.env.MCHOST_API_KEY ?? "" };
  const size = req.headers.get("content-length");
  if (size) headers["x-upload-size"] = size;
  let upstream: Response;
  try {
    upstream = await fetch(
      `${base}/v1/servers/${encodeURIComponent(id)}/mods/upload?filename=${encodeURIComponent(filename)}`,
      {
        method: "POST",
        headers,
        body: req.body,
        // @ts-expect-error duplex is required by undici for streaming bodies
        duplex: "half",
      },
    );
  } catch {
    return new Response("upload too large or interrupted", { status: 413 });
  }
  if (!upstream.ok) return new Response(await upstream.text(), { status: upstream.status });
  return new Response(null, { status: 204 });
}
