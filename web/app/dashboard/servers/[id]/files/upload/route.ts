import { authorizeServerRoute } from "@/lib/routeAuth";

// Generic file-upload proxy: authorizeServerRoute (same-origin POST, a
// revalidated session, ownership) gates it BEFORE any bytes are forwarded.
// Owner-OR-admin, matching the other file operations (listFiles/writeFile/
// delete all go through ownedServer → ownsOrAdmin); an admin migrating another
// tenant resolves the owner via the admin listing, exactly like world-import.
// The control-plane fetch carries the service x-api-key (server-only); the
// browser never touches it. The
// body is STREAMED (duplex:"half") so a 512 MB file never materializes in the
// panel process. The control-plane enforces the real limits: 512 MB cap (413),
// filename validation (400), jail/path validation (400), concurrent slots (503).
export async function POST(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const auth = await authorizeServerRoute(req, id, { allowAdmin: true });
  if (!auth.ok) return auth.response;
  const url = new URL(req.url);
  const path = url.searchParams.get("path") ?? "";
  const filename = url.searchParams.get("filename") ?? "";
  const base = process.env.CONTROLPLANE_URL ?? "http://127.0.0.1:8080";
  const upstreamUrl =
    `${base}/v1/servers/${encodeURIComponent(id)}/files/upload` +
    `?path=${encodeURIComponent(path)}&filename=${encodeURIComponent(filename)}`;
  const headers: Record<string, string> = { "x-api-key": process.env.MCHOST_API_KEY ?? "" };
  const size = req.headers.get("content-length");
  if (size) headers["x-upload-size"] = size;
  let upstream: Response;
  try {
    upstream = await fetch(upstreamUrl, {
      method: "POST",
      headers,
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
