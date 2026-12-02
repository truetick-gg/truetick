// isNavigation: a top-level navigation (a download link) rather than page
// script. Fetch Metadata says which directly; without it (Safari before 16.4)
// a navigation still asks for HTML, which fetch() does not unless told to.
//
// It decides how a dead session is answered on the raw per-server routes: a
// navigation is redirected to /login, while page script gets a readable 401,
// because fetch() FOLLOWS a redirect (a 307 re-sends an upload to /login, and
// the login page's 200 reads as success). Edge-safe on purpose (no imports):
// middleware.ts and lib/routeAuth.ts both use it.
export function isNavigation(req: Request): boolean {
  const mode = req.headers.get("sec-fetch-mode");
  if (mode !== null) return mode === "navigate";
  return (req.method === "GET" || req.method === "HEAD") && (req.headers.get("accept") ?? "").includes("text/html");
}
