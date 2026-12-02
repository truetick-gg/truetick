import { authorizeServerRoute } from "@/lib/routeAuth";

// World-import proxy: authorizeServerRoute (same-origin POST, a revalidated
// session, ownership) gates it BEFORE any bytes are forwarded — an import
// replaces the whole /data. Owner-OR-admin (unlike backup download):
// import is a manage-operation — admins do "we move it for you" migrations.
// The control-plane fetch carries the service x-api-key (server-only); the
// browser never touches it.
//
// The request body is STREAMED to the control-plane (undici requires
// duplex:"half" for streaming request bodies) so a 512 MB archive never
// materializes in the panel process. The control-plane enforces the real
// limits: 512 MB upload cap (413), stopped-only (409), archive validation
// (400 with a reason), concurrent-import slots (503).
export async function POST(req: Request, { params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const auth = await authorizeServerRoute(req, id, { allowAdmin: true });
  if (!auth.ok) return auth.response;
  const base = process.env.CONTROLPLANE_URL ?? "http://127.0.0.1:8080";
  let upstream: Response;
  try {
    upstream = await fetch(`${base}/v1/servers/${encodeURIComponent(id)}/world-import`, {
      method: "POST",
      // x-account-id: the server's owner this upload was authorized for — the
      // control-plane refuses it for any other account's server (R-N4 B7b).
      headers: { "x-api-key": process.env.MCHOST_API_KEY ?? "", "x-account-id": auth.owner },
      body: req.body,
      // @ts-expect-error duplex is required by undici for streaming bodies
      duplex: "half",
    });
  } catch {
    // The upstream may reset the stream mid-upload (e.g. MaxBytesReader trips
    // before the body is fully sent) — undici then rejects instead of returning
    // the response. Report it as "too large", the only way this path is hit.
    return new Response("upload too large or interrupted", { status: 413 });
  }
  // Forward the control-plane's plain-text error body as-is — the UI shows it.
  if (!upstream.ok) return new Response(await upstream.text(), { status: upstream.status });
  // On success the body is the import report (api.ImportedWorlds): which world
  // the import activated, which ones it found, which one the server will boot.
  // An import still saving the current files first answers 202 with just
  // {pending: true} (R-N4 B7b); it is passed on the same way.
  // It must reach the UI — dropping it is how the panel ended up claiming
  // "start the server to load it" over an import that loaded nothing.
  return new Response(await upstream.text(), {
    status: 200,
    headers: { "content-type": "application/json" },
  });
}
