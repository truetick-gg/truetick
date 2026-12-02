import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";

vi.mock("server-only", () => ({}));

// Route-level dependencies are mocked; mapDiagnostic and ApiError are kept
// REAL (via importActual) so the mapper tests below exercise the actual
// implementation, not a stand-in — this is the piece the brief calls "the
// last hop before the wire's truthful absence becomes an invented number".
const requireSession = vi.fn();
const getServer = vi.fn();
const adminListServers = vi.fn();
const listServerDiagnostics = vi.fn();
const runServerDiagnostic = vi.fn();

vi.mock("@/lib/session", () => ({ requireSession: () => requireSession() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return {
    ...actual,
    getServer: (...a: unknown[]) => getServer(...a),
    adminListServers: (...a: unknown[]) => adminListServers(...a),
    listServerDiagnostics: (...a: unknown[]) => listServerDiagnostics(...a),
    runServerDiagnostic: (...a: unknown[]) => runServerDiagnostic(...a),
  };
});

beforeEach(() => {
  vi.clearAllMocks();
});
afterEach(() => {
  vi.restoreAllMocks();
});

describe("mapDiagnostic", () => {
  // The mapper must not turn an absent measurement into a number. Same class
  // as the extra-port mapper that dropped onDisk and made the panel show a
  // ghost: a mapper is where a truthful wire payload becomes a lie.
  it("keeps an unmeasured block undefined, not zero", async () => {
    const { mapDiagnostic } = await import("@/lib/api");
    const got = mapDiagnostic({
      id: "d1", createdAt: "2026-08-30T00:00:00Z", kind: "auto", depth: "counters",
      nodeId: "eu-3", coreType: "PAPER", mcVersion: "1.21.11",
      platformAbsent: "node did not answer", contentAbsent: "",
    });
    expect(got.throttledPct).toBeUndefined();
    expect(got.platformAbsent).toBe("node did not answer");
  });

  // A measured zero is the opposite claim and must survive as a zero.
  it("keeps a measured zero as zero", async () => {
    const { mapDiagnostic } = await import("@/lib/api");
    const got = mapDiagnostic({
      id: "d2", createdAt: "2026-08-30T00:00:00Z", kind: "manual", depth: "counters",
      nodeId: "eu-3", coreType: "PAPER", mcVersion: "1.21.11",
      platformAbsent: "", contentAbsent: "", throttledPct: 0,
    });
    expect(got.throttledPct).toBe(0);
  });

  it("carries mob caps and top entities through, coercing counts to numbers", async () => {
    const { mapDiagnostic } = await import("@/lib/api");
    const got = mapDiagnostic({
      id: "d3", createdAt: "2026-08-30T00:00:00Z", kind: "auto", depth: "counters",
      nodeId: "eu-3", coreType: "PAPER", mcVersion: "1.21.11",
      platformAbsent: "", contentAbsent: "", tickingEntities: 2871,
      mobCaps: [{ category: "animal", current: 1416, cap: 205 }],
      topEntities: [{ type: "minecraft:cow", count: 900 }],
    });
    expect(got.tickingEntities).toBe(2871);
    expect(got.mobCaps).toEqual([{ category: "animal", current: 1416, cap: 205 }]);
    expect(got.topEntities).toEqual([{ type: "minecraft:cow", count: 900 }]);
  });

  // windowSeconds is a real measured number, not the wire's fallback zero —
  // same class as throttledPct above: `== null` is the only correct absence
  // test, `?? 0`/`|| 0` would turn "no window measured" into "measured over
  // 0 seconds."
  it("keeps a measured windowSeconds as a number, not undefined", async () => {
    const { mapDiagnostic } = await import("@/lib/api");
    const got = mapDiagnostic({
      id: "d5", createdAt: "2026-08-30T00:00:00Z", kind: "auto", depth: "counters",
      nodeId: "eu-3", coreType: "PAPER", mcVersion: "1.21.11",
      platformAbsent: "", contentAbsent: "", throttledPct: 4.2, windowSeconds: 5.043,
    });
    expect(got.windowSeconds).toBe(5.043);
  });

  it("keeps an absent windowSeconds undefined, not a fabricated zero", async () => {
    const { mapDiagnostic } = await import("@/lib/api");
    const got = mapDiagnostic({
      id: "d6", createdAt: "2026-08-30T00:00:00Z", kind: "auto", depth: "counters",
      nodeId: "eu-3", coreType: "PAPER", mcVersion: "1.21.11",
      platformAbsent: "node did not answer", contentAbsent: "",
    });
    expect(got.windowSeconds).toBeUndefined();
  });

  it("defaults absent mobCaps/topEntities to empty arrays, not undefined", async () => {
    const { mapDiagnostic } = await import("@/lib/api");
    const got = mapDiagnostic({
      id: "d4", createdAt: "2026-08-30T00:00:00Z", kind: "auto", depth: "counters",
      nodeId: "eu-3", coreType: "PAPER", mcVersion: "1.21.11",
      platformAbsent: "", contentAbsent: "no census: core is not Paper/Purpur",
    });
    expect(got.mobCaps).toEqual([]);
    expect(got.topEntities).toEqual([]);
  });
});

describe("diagnostics route", () => {
  async function callGET(id: string) {
    const { GET } = await import("@/app/dashboard/servers/[id]/diagnostics/route");
    const req = new Request("http://localhost/diagnostics");
    return GET(req, { params: Promise.resolve({ id }) });
  }
  async function callPOST(id: string) {
    const { POST } = await import("@/app/dashboard/servers/[id]/diagnostics/route");
    // What the panel's own fetch() carries; authorizeServerRoute refuses a POST
    // that can't show it came from the panel (route-auth.test.ts).
    const req = new Request("http://localhost/diagnostics", { method: "POST", headers: { "sec-fetch-site": "same-origin" } });
    return POST(req, { params: Promise.resolve({ id }) });
  }

  it("returns the owner's diagnostics list", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user", userId: "u1" });
    getServer.mockResolvedValue({ accountId: "a1" });
    listServerDiagnostics.mockResolvedValue([{ id: "d1" }]);
    const res = await callGET("s1");
    expect(res.status).toBe(200);
    const body = await res.json();
    expect(body.diagnostics).toEqual([{ id: "d1" }]);
    expect(listServerDiagnostics).toHaveBeenCalledWith("s1", { account: "a1", userId: "u1" });
  });

  it("refuses to list diagnostics for a server the session does not own", async () => {
    requireSession.mockResolvedValue({ accountId: "a2", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    const res = await callGET("s1");
    expect(res.status).toBe(404);
    expect(listServerDiagnostics).not.toHaveBeenCalled();
  });

  it("lets an admin read another account's diagnostics through the owner lookup", async () => {
    const { ApiError } = await import("@/lib/api");
    requireSession.mockResolvedValue({ accountId: "adm", role: "admin", userId: "u-adm" });
    getServer.mockRejectedValueOnce(new ApiError(404, "not found"));
    adminListServers.mockResolvedValue([{ server: { id: "s1", accountId: "a9" } }]);
    listServerDiagnostics.mockResolvedValue([]);
    const res = await callGET("s1");
    expect(res.status).toBe(200);
    expect(listServerDiagnostics).toHaveBeenCalledWith("s1", { account: "a9", userId: "u-adm" });
  });

  it("forwards a control-plane read error's status but NOT its raw message", async () => {
    // internal/api/diagnostics.go's non-429 paths (list/cooldown-check/
    // insert) wrap the underlying error with %v — uncurated, so the status
    // is honest but the body must not leak whatever that wrapped error says
    // (task-11 review, Important). Only 429's curated cooldown message is
    // safe to forward verbatim (see the 429 test above/below).
    const { ApiError } = await import("@/lib/api");
    requireSession.mockResolvedValue({ accountId: "a1", role: "user", userId: "u1" });
    getServer.mockResolvedValue({ accountId: "a1" });
    listServerDiagnostics.mockRejectedValue(new ApiError(503, "transport: Error while dialing: dial tcp 10.0.4.7:9443: connect: connection refused"));
    const res = await callGET("s1");
    expect(res.status).toBe(503);
    const text = await res.text();
    expect(text).not.toContain("10.0.4.7");
    expect(text).not.toContain("dial tcp");
  });

  it("runs a diagnosis for the owner", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user", userId: "u1" });
    getServer.mockResolvedValue({ accountId: "a1" });
    runServerDiagnostic.mockResolvedValue({ id: "d2" });
    const res = await callPOST("s1");
    expect(res.status).toBe(200);
    const body = await res.json();
    expect(body).toEqual({ id: "d2" });
    expect(runServerDiagnostic).toHaveBeenCalledWith("s1", { account: "a1", userId: "u1" });
  });

  it("refuses to run a diagnosis for a server the session does not own", async () => {
    requireSession.mockResolvedValue({ accountId: "a2", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    const res = await callPOST("s1");
    expect(res.status).toBe(404);
    expect(runServerDiagnostic).not.toHaveBeenCalled();
  });

  // Core requirement: codes.ResourceExhausted from the control-plane's
  // cooldown gate arrives here (via grpc-gateway's default HTTPStatusFromCode
  // mapping) as an ApiError with status 429 — that must reach the panel as
  // 429, not collapse into a generic 500. The panel needs this to render an
  // honest "try again later" instead of an error page.
  it("forwards a cooldown ResourceExhausted as 429, not a 500", async () => {
    const { ApiError } = await import("@/lib/api");
    requireSession.mockResolvedValue({ accountId: "a1", role: "user", userId: "u1" });
    getServer.mockResolvedValue({ accountId: "a1" });
    runServerDiagnostic.mockRejectedValue(new ApiError(429, "try again in 4m12s"));
    const res = await callPOST("s1");
    expect(res.status).toBe(429);
    expect(await res.text()).toBe("try again in 4m12s");
  });

  // Important (task-11 review): RunServerDiagnostic's Unavailable path
  // (internal/api/diagnostics.go:156) wraps whatever Router.Diagnose
  // returned — a live grpc-go RPC to the owning node — with %v. A node down
  // mid manual-diagnose surfaces as grpc-go's own dial-failure text, which
  // names the node's INTERNAL cluster address. That must never reach the
  // browser: only the curated 429 body is safe to forward (see the 429 test
  // above); every other status here gets the fixed string, same idiom as
  // tick-history/route.ts.
  it("forwards a control-plane run error's status but NOT its raw message", async () => {
    const { ApiError } = await import("@/lib/api");
    requireSession.mockResolvedValue({ accountId: "a1", role: "user", userId: "u1" });
    getServer.mockResolvedValue({ accountId: "a1" });
    runServerDiagnostic.mockRejectedValue(new ApiError(503, "diagnose \"s1\": transport: Error while dialing: dial tcp 10.0.4.7:9443: connect: connection refused"));
    const res = await callPOST("s1");
    expect(res.status).toBe(503);
    const text = await res.text();
    expect(text).not.toContain("10.0.4.7");
    expect(text).not.toContain("dial tcp");
  });
});
