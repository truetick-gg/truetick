import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import type { getUserSecurity } from "@/lib/api";

// sec-03: the raw server routes (file upload/download, world import, jar
// upload, server icon, backup download, diagnostics, tick history) gated on a
// plain requireSession(): no epoch revalidation, so a cookie revoked by a
// password change kept uploading/downloading for up to its 24 h TTL, and no
// Origin check, so a same-site sibling origin (stats., status. — the cookie is
// SameSite=Lax) could POST an import or a jar with the victim's cookie. Server
// actions get Next's own Origin check; route handlers get none.
//
// Everything below runs the REAL requireSession + authorizeServerRoute against
// a mocked security probe and control-plane, with requests shaped like
// production ones: Next standalone builds req.url from its bind address
// (localhost:3000), and Caddy forwards the public host in X-Forwarded-Host.

vi.mock("server-only", () => ({}));

const cookieStore = { get: vi.fn(), delete: vi.fn(), set: vi.fn() };
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => cookieStore) }));

// Shaped like Next's own: redirect() throws an error whose digest is
// "NEXT_REDIRECT;<type>;<url>;<status>;" (next/dist/client/components/redirect-error.js).
const RedirectError = class extends Error {};
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => {
    throw Object.assign(new RedirectError(`redirect:${to}`), { digest: `NEXT_REDIRECT;replace;${to};307;` });
  }),
  notFound: vi.fn(() => {
    throw new Error("notFound");
  }),
}));

const api = {
  getUserSecurity: vi.fn<typeof getUserSecurity>(),
  getServer: vi.fn(),
  adminListServers: vi.fn(),
  listServerDiagnostics: vi.fn(),
  runServerDiagnostic: vi.fn(),
  getServerTickHistory: vi.fn(),
};
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return {
    ...actual,
    getUserSecurity: (...a: Parameters<typeof getUserSecurity>) => api.getUserSecurity(...a),
    getServer: (...a: unknown[]) => api.getServer(...a),
    adminListServers: (...a: unknown[]) => api.adminListServers(...a),
    listServerDiagnostics: (...a: unknown[]) => api.listServerDiagnostics(...a),
    runServerDiagnostic: (...a: unknown[]) => api.runServerDiagnostic(...a),
    getServerTickHistory: (...a: unknown[]) => api.getServerTickHistory(...a),
  };
});

const upstream = vi.fn();

beforeEach(() => {
  vi.clearAllMocks();
  upstream.mockResolvedValue(new Response("ok", { status: 200, headers: { "content-type": "application/octet-stream" } }));
  vi.stubGlobal("fetch", upstream);
  api.getServer.mockResolvedValue({ id: "s1", accountId: "acc1" });
  api.listServerDiagnostics.mockResolvedValue([]);
  api.runServerDiagnostic.mockResolvedValue({ id: "d1" });
  api.getServerTickHistory.mockResolvedValue({ hours: 24, minutes: [] });
});

const PANEL = "https://truetick.gg";
// What a browser sends on the panel's own fetch(..., { method: "POST" }):
// fetch()'s default mode is "cors", and Fetch Metadata reports it even for a
// same-origin request.
const SAME_ORIGIN = { origin: PANEL, "sec-fetch-site": "same-origin", "sec-fetch-mode": "cors" };
// What a browser sends when the owner clicks a download link (Backups'
// "Download", Console's "Download log"): a top-level navigation.
const NAVIGATION = {
  "sec-fetch-site": "same-origin", "sec-fetch-mode": "navigate", "sec-fetch-dest": "document", "sec-fetch-user": "?1",
  accept: "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
};

function request(method: string, path: string, headers: Record<string, string> = {}): Request {
  return new Request(`http://localhost:3000${path}`, {
    method,
    headers: { "x-forwarded-host": "truetick.gg", "x-forwarded-proto": "https", ...headers },
    body: method === "POST" ? "bytes" : undefined,
  });
}

async function cookie(epoch: number, role = "user", accountId = "acc1") {
  const { createSession } = await import("@/lib/session");
  cookieStore.get.mockReturnValue({ value: createSession(accountId, "a@x.com", role, true, epoch, "u1", "owner") });
}
const live = (epoch: number, role = "user") =>
  api.getUserSecurity.mockResolvedValue({ role, sessionEpoch: epoch, memberRole: "owner" });

type Handler = (req: Request, ctx: { params: Promise<Record<string, string>> }) => Promise<Response>;
type Route = { name: string; method: "GET" | "POST"; path: string; load: () => Promise<Handler>; params?: Record<string, string> };

const ROUTES: Route[] = [
  { name: "files/upload", method: "POST", path: "/dashboard/servers/s1/files/upload?path=&filename=a.txt",
    load: async () => (await import("@/app/dashboard/servers/[id]/files/upload/route")).POST as Handler },
  { name: "import", method: "POST", path: "/dashboard/servers/s1/import",
    load: async () => (await import("@/app/dashboard/servers/[id]/import/route")).POST as Handler },
  { name: "mods/upload", method: "POST", path: "/dashboard/servers/s1/mods/upload?filename=a.jar",
    load: async () => (await import("@/app/dashboard/servers/[id]/mods/upload/route")).POST as Handler },
  { name: "server-icon", method: "POST", path: "/dashboard/servers/s1/server-icon",
    load: async () => (await import("@/app/dashboard/servers/[id]/server-icon/route")).POST as Handler },
  { name: "diagnostics (run)", method: "POST", path: "/dashboard/servers/s1/diagnostics",
    load: async () => (await import("@/app/dashboard/servers/[id]/diagnostics/route")).POST as Handler },
  { name: "files/download", method: "GET", path: "/dashboard/servers/s1/files/download?path=a.txt",
    load: async () => (await import("@/app/dashboard/servers/[id]/files/download/route")).GET as Handler },
  { name: "backup download", method: "GET", path: "/dashboard/servers/s1/backups/b1/download", params: { backupId: "b1" },
    load: async () => (await import("@/app/dashboard/servers/[id]/backups/[backupId]/download/route")).GET as Handler },
  { name: "diagnostics (list)", method: "GET", path: "/dashboard/servers/s1/diagnostics",
    load: async () => (await import("@/app/dashboard/servers/[id]/diagnostics/route")).GET as Handler },
  { name: "tick-history", method: "GET", path: "/dashboard/servers/s1/tick-history?hours=24",
    load: async () => (await import("@/app/dashboard/servers/[id]/tick-history/route")).GET as Handler },
];
const MUTATING = ROUTES.filter((r) => r.method === "POST");

async function call(route: Route, headers: Record<string, string> = SAME_ORIGIN): Promise<Response> {
  const handler = await route.load();
  return handler(request(route.method, route.path, headers), { params: Promise.resolve({ id: "s1", ...route.params }) });
}

// Did the handler reach the control-plane for the operation itself (the raw
// upstream fetch, or the diagnostics/tick-history RPC)?
function reachedUpstream(): boolean {
  return upstream.mock.calls.length > 0 || api.listServerDiagnostics.mock.calls.length > 0
    || api.runServerDiagnostic.mock.calls.length > 0 || api.getServerTickHistory.mock.calls.length > 0;
}

describe("isSameOriginRequest", () => {
  const same = async (headers: Record<string, string>, url = "http://localhost:3000/x") => {
    const { isSameOriginRequest } = await import("@/lib/routeAuth");
    return isSameOriginRequest(new Request(url, { method: "POST", headers }));
  };
  const proxied = { "x-forwarded-host": "truetick.gg", "x-forwarded-proto": "https" };

  it("accepts the panel's own fetch: Sec-Fetch-Site same-origin and a matching Origin", async () => {
    expect(await same({ ...proxied, ...SAME_ORIGIN })).toBe(true);
  });
  it("accepts a matching Origin alone (browsers without Fetch Metadata, e.g. Safari < 16.4)", async () => {
    expect(await same({ ...proxied, origin: PANEL })).toBe(true);
  });
  it("accepts Sec-Fetch-Site same-origin alone", async () => {
    expect(await same({ ...proxied, "sec-fetch-site": "same-origin" })).toBe(true);
  });
  it("accepts DEV's own origin (dev.truetick.gg), not just production's", async () => {
    expect(await same({ "x-forwarded-host": "dev.truetick.gg", "x-forwarded-proto": "https", origin: "https://dev.truetick.gg", "sec-fetch-site": "same-origin" })).toBe(true);
  });
  it("accepts local development (npm run dev on localhost:3000)", async () => {
    expect(await same({ host: "localhost:3000", origin: "http://localhost:3000", "sec-fetch-site": "same-origin" })).toBe(true);
  });
  it("refuses a same-site sibling origin (stats./status. carry the Lax cookie)", async () => {
    expect(await same({ ...proxied, origin: "https://stats.truetick.gg", "sec-fetch-site": "same-site" })).toBe(false);
  });
  it("refuses Sec-Fetch-Site same-site even without an Origin header", async () => {
    expect(await same({ ...proxied, "sec-fetch-site": "same-site" })).toBe(false);
  });
  it("refuses cross-site and user-initiated (none) requests", async () => {
    expect(await same({ ...proxied, "sec-fetch-site": "cross-site", origin: "https://evil.example" })).toBe(false);
    expect(await same({ ...proxied, "sec-fetch-site": "none" })).toBe(false);
  });
  it("refuses a foreign Origin even when Sec-Fetch-Site claims same-origin", async () => {
    expect(await same({ ...proxied, origin: "https://stats.truetick.gg", "sec-fetch-site": "same-origin" })).toBe(false);
  });
  it("refuses an opaque Origin (null) — sandboxed frames, data: URLs", async () => {
    expect(await same({ ...proxied, origin: "null" })).toBe(false);
  });
  it("refuses a POST that carries neither signal: it cannot show it came from the panel", async () => {
    expect(await same({ ...proxied })).toBe(false);
  });
});

// `next dev -p 3001` (a second worktree) or a LAN address: publicOrigin keeps
// only localhost:3000 and 127.0.0.1:3000 (it also builds redirects, where
// anything else collapses to production), so every upload, import, jar, icon
// and diagnostics POST was refused in local development and on QA stands.
describe("isSameOriginRequest in local development", () => {
  afterEach(() => vi.unstubAllEnvs());
  const same = async (url: string, headers: Record<string, string>) => {
    const { isSameOriginRequest } = await import("@/lib/routeAuth");
    return isSameOriginRequest(new Request(url, { method: "POST", headers }));
  };

  it("accepts next dev on another port", async () => {
    vi.stubEnv("NODE_ENV", "development");
    expect(await same("http://localhost:3001/x", { host: "localhost:3001", origin: "http://localhost:3001", "sec-fetch-site": "same-origin" })).toBe(true);
  });
  it("accepts next dev opened by a LAN address", async () => {
    vi.stubEnv("NODE_ENV", "development");
    expect(await same("http://192.168.1.20:3000/x", { host: "192.168.1.20:3000", origin: "http://192.168.1.20:3000" })).toBe(true);
  });
  it("still refuses any other origin in development", async () => {
    vi.stubEnv("NODE_ENV", "development");
    expect(await same("http://localhost:3001/x", { host: "localhost:3001", origin: "http://localhost:4000" })).toBe(false);
    expect(await same("http://localhost:3001/x", { host: "localhost:3001", origin: "http://evil.example", "sec-fetch-site": "cross-site" })).toBe(false);
  });
  it("a production build does not take the Host header as the panel's origin", async () => {
    vi.stubEnv("NODE_ENV", "production");
    expect(await same("http://localhost:3001/x", { host: "localhost:3001", origin: "http://localhost:3001", "sec-fetch-site": "same-origin" })).toBe(false);
  });
});

// With neither header the code cannot tell where a request came from; with a
// foreign one it knows it was not the panel. "Couldn't confirm" is true of
// both; "it did not come from the panel" overclaims the first.
describe("the 403 says only what the check knows", () => {
  it.each([
    ["neither Origin nor Sec-Fetch-Site", {}],
    ["a foreign Origin", { origin: "https://stats.truetick.gg", "sec-fetch-site": "same-site" }],
  ])("%s", async (_name, headers: Record<string, string>) => {
    await cookie(100);
    live(100);
    const res = await call(ROUTES.find((r) => r.name === "import")!, headers);
    expect(res.status).toBe(403);
    expect(await res.text()).toBe("Request refused: we couldn't confirm it came from the TrueTick panel.");
  });
});

describe.each(MUTATING)("$name refuses a POST that did not come from the panel", (route) => {
  it("foreign Origin → 403 before the session is even read", async () => {
    await cookie(100);
    live(100);
    const res = await call(route, { origin: "https://stats.truetick.gg", "sec-fetch-site": "same-site" });
    expect(res.status).toBe(403);
    expect(api.getUserSecurity).not.toHaveBeenCalled();
    expect(reachedUpstream()).toBe(false);
  });

  it("no Origin and no Sec-Fetch-Site → 403", async () => {
    await cookie(100);
    live(100);
    const res = await call(route, {});
    expect(res.status).toBe(403);
    expect(reachedUpstream()).toBe(false);
  });
});

describe.each(ROUTES)("$name revalidates the session", (route) => {
  // The panel calls every one of these with fetch(), which FOLLOWS a redirect:
  // a 307 to /login would re-send the upload there and hand the UI the login
  // page's 200, which useFileUpload, ModsManager, ImportWorld and the icon
  // card all read as success. So the script gets a readable refusal, and the
  // cookie the verdict cleared still rides on that response.
  it("a cookie whose epoch moved (password changed elsewhere): fetch() gets a readable 401, the cookie is cleared, nothing is forwarded", async () => {
    await cookie(100);
    live(101);
    const { SESSION_ENDED_MESSAGE } = await import("@/lib/routeAuth");
    const res = await call(route);
    expect(res.status).toBe(401);
    expect(res.headers.get("location")).toBeNull();
    expect(await res.text()).toBe(SESSION_ENDED_MESSAGE);
    expect(cookieStore.delete).toHaveBeenCalled();
    expect(reachedUpstream()).toBe(false);
  });

  it("no session at all: fetch() gets a readable 401, not a redirect it would follow", async () => {
    cookieStore.get.mockReturnValue(undefined);
    const res = await call(route);
    expect(res.status).toBe(401);
    expect(api.getUserSecurity).not.toHaveBeenCalled();
    expect(reachedUpstream()).toBe(false);
  });

  it("a probe that can't be read → 503 with a readable reason, cookie kept, nothing forwarded", async () => {
    await cookie(100);
    api.getUserSecurity.mockRejectedValue(new TypeError("fetch failed"));
    const { SESSION_CHECK_MESSAGE } = await import("@/lib/session-check");
    const res = await call(route);
    expect(res.status).toBe(503);
    expect(await res.text()).toBe(SESSION_CHECK_MESSAGE);
    expect(cookieStore.delete).not.toHaveBeenCalled();
    expect(reachedUpstream()).toBe(false);
  });

  it("the owner's current session goes through", async () => {
    await cookie(100);
    live(100);
    const res = await call(route);
    expect(res.status).toBeLessThan(300);
    expect(reachedUpstream()).toBe(true);
  });
});

// A download link is a page navigation: the browser shows whatever comes back,
// so a dead session goes to /login like any other page.
const DOWNLOADS = ROUTES.filter((r) => r.name === "files/download" || r.name === "backup download");

describe.each(DOWNLOADS)("$name opened as a link", (route) => {
  it("a cookie whose epoch moved is sent to /login, cookie cleared, nothing forwarded", async () => {
    await cookie(100);
    live(101);
    await expect(call(route, NAVIGATION)).rejects.toThrow(/redirect:\/login/);
    expect(cookieStore.delete).toHaveBeenCalled();
    expect(reachedUpstream()).toBe(false);
  });

  it("no session at all is sent to /login", async () => {
    cookieStore.get.mockReturnValue(undefined);
    await expect(call(route, NAVIGATION)).rejects.toThrow(/redirect:\/login/);
    expect(reachedUpstream()).toBe(false);
  });

  it("the owner's current session downloads", async () => {
    await cookie(100);
    live(100);
    const res = await call(route, NAVIGATION);
    expect(res.status).toBe(200);
    expect(reachedUpstream()).toBe(true);
  });
});

// Safari before 16.4 sends no Fetch Metadata. A link still asks for HTML;
// fetch() asks for */* unless told otherwise.
describe("a dead session, from a browser without Fetch Metadata", () => {
  const byName = (name: string) => ROUTES.find((r) => r.name === name)!;

  it("a download link (GET asking for HTML) is sent to /login", async () => {
    await cookie(100);
    live(101);
    await expect(call(byName("backup download"), { accept: NAVIGATION.accept })).rejects.toThrow(/redirect:\/login/);
  });

  it("a fetch() GET gets 401", async () => {
    await cookie(100);
    live(101);
    const res = await call(byName("tick-history"), { accept: "*/*" });
    expect(res.status).toBe(401);
  });

  it("a fetch() POST (Origin, no Fetch Metadata) gets 401 and forwards nothing", async () => {
    await cookie(100);
    live(101);
    const res = await call(byName("import"), { origin: PANEL });
    expect(res.status).toBe(401);
    expect(reachedUpstream()).toBe(false);
  });
});

// Only the login redirect becomes a 401: any other failure while reading the
// session is a bug, and must surface as one, not as "your session has ended".
it("a failure other than the login redirect still propagates", async () => {
  cookieStore.get.mockImplementation(() => {
    throw new TypeError("cookie store broke");
  });
  await expect(call(ROUTES.find((r) => r.name === "files/upload")!)).rejects.toThrow("cookie store broke");
  expect(reachedUpstream()).toBe(false);
});

describe("ownership reads the LIVE role", () => {
  beforeEach(() => api.getServer.mockResolvedValue({ id: "s1", accountId: "someone-else" }));

  it("an admin demoted since login (cookie still says admin) loses the override", async () => {
    await cookie(100, "admin");
    live(100, "user");
    const res = await call(ROUTES.find((r) => r.name === "files/upload")!);
    expect(res.status).toBe(404);
    expect(reachedUpstream()).toBe(false);
  });

  it("a current admin keeps the override on owner-or-admin routes", async () => {
    await cookie(100, "admin");
    live(100, "admin");
    const res = await call(ROUTES.find((r) => r.name === "files/upload")!);
    expect(res.status).toBe(204);
  });

  it.each(["mods/upload", "backup download"])("%s stays same-account only, even for a current admin", async (name) => {
    await cookie(100, "admin");
    live(100, "admin");
    const res = await call(ROUTES.find((r) => r.name === name)!);
    expect(res.status).toBe(404);
    expect(reachedUpstream()).toBe(false);
  });

  it("an admin resolves another account's server through the admin listing (tick-history carries the owner)", async () => {
    const { ApiError } = await import("@/lib/api");
    await cookie(100, "admin", "adm");
    live(100, "admin");
    api.getServer.mockRejectedValueOnce(new ApiError(404, "not found"));
    api.adminListServers.mockResolvedValue([{ server: { id: "s1", accountId: "a9" } }]);
    const res = await call(ROUTES.find((r) => r.name === "tick-history")!);
    expect(res.status).toBe(200);
    expect(api.getServerTickHistory).toHaveBeenCalledWith("s1", 24, { account: "a9", userId: "u1" });
  });
});

// R-N4 B7b: the world import names the server's owner it authorized the upload
// for; the control-plane refuses the upload for any other account's server of
// that name (one deleted and made again in between).
describe("import names the server's owner upstream", () => {
  it("forwards x-account-id", async () => {
    await cookie(100);
    live(100);
    const res = await call(ROUTES.find((r) => r.name === "import")!, SAME_ORIGIN);
    expect(res.status).toBe(200);
    const init = upstream.mock.calls[0][1] as RequestInit;
    expect((init.headers as Record<string, string>)["x-account-id"]).toBe("acc1");
  });

  // Admins import for customers ("we move it for you"): the header names the
  // customer's account, which the control-plane checks — not the admin's.
  it("an admin's import carries the owner, not the admin's account", async () => {
    const { ApiError } = await import("@/lib/api");
    await cookie(100, "admin", "adm");
    live(100, "admin");
    api.getServer.mockRejectedValueOnce(new ApiError(404, "not found"));
    api.adminListServers.mockResolvedValue([{ server: { id: "s1", accountId: "a9" } }]);
    const res = await call(ROUTES.find((r) => r.name === "import")!, SAME_ORIGIN);
    expect(res.status).toBe(200);
    const init = upstream.mock.calls[0][1] as RequestInit;
    expect((init.headers as Record<string, string>)["x-account-id"]).toBe("a9");
  });
});
