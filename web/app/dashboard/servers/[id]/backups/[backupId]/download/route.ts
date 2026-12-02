import { authorizeServerRoute } from "@/lib/routeAuth";

// Ownership-proxied download: authorizeServerRoute (a revalidated session,
// then ownership) gates it BEFORE proxying the control-plane stream. A
// user must never download another account's backup. The control-plane fetch
// carries the service x-api-key (server-only) — the client never touches it.
export async function GET(req: Request, { params }: { params: Promise<{ id: string; backupId: string }> }) {
  const { id, backupId } = await params;
  // Deliberately owner-only (no admin override): keeps bulk export of a user's
  // world off the admin surface. Admins can manage backups (restore/delete) and
  // browse files, but not download whole archives. A non-owner (incl. admin)
  // gets NotFound from GetServer, which surfaces as 404.
  const auth = await authorizeServerRoute(req, id, { allowAdmin: false });
  if (!auth.ok) return auth.response;
  const base = process.env.CONTROLPLANE_URL ?? "http://127.0.0.1:8080";
  const upstream = await fetch(`${base}/v1/servers/${encodeURIComponent(id)}/backups/${encodeURIComponent(backupId)}/download`, {
    headers: { "x-api-key": process.env.MCHOST_API_KEY ?? "" },
  });
  if (!upstream.ok || !upstream.body) return new Response("Not found", { status: 404 });
  return new Response(upstream.body, {
    headers: { "Content-Type": "application/gzip", "Content-Disposition": `attachment; filename=${backupId}.tar.gz` },
  });
}
