import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";

vi.mock("server-only", () => ({}));

const requireSession = vi.fn();
const getServer = vi.fn();
const adminListServers = vi.fn();
const getServerTickHistory = vi.fn();

class FakeApiError extends Error {
  status: number;
  constructor(status: number) { super("api"); this.status = status; }
}

vi.mock("@/lib/session", () => ({ requireSession: () => requireSession() }));
vi.mock("@/lib/api", () => ({
  ApiError: FakeApiError,
  getServer: (...a: unknown[]) => getServer(...a),
  adminListServers: (...a: unknown[]) => adminListServers(...a),
  getServerTickHistory: (...a: unknown[]) => getServerTickHistory(...a),
}));

beforeEach(() => {
  vi.spyOn(Date, "now").mockReturnValue(Date.parse("2026-08-01T01:00:00Z"));
  vi.clearAllMocks();
});

afterEach(() => {
  vi.restoreAllMocks();
});

async function callGET(id: string, qs = "") {
  const { GET } = await import("@/app/dashboard/servers/[id]/tick-history/route");
  const req = new Request(`http://localhost/tick-history${qs}`);
  return GET(req, { params: Promise.resolve({ id }) });
}

const T0 = Date.parse("2026-08-01T00:00:00Z");
function row(i: number, over: Record<string, unknown> = {}) {
  return {
    minute: new Date(T0 + i * 60_000).toISOString(),
    tps: 20, msptMean: 10, msptP95: 12, players: 2, lagging: false, samples: 12, ...over,
  };
}

describe("tick-history route", () => {
  it("returns buckets and a summary for the owner", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    getServerTickHistory.mockResolvedValue({ hours: 1, minutes: [row(0), row(1)] });
    const res = await callGET("s1", "?hours=1");
    expect(res.status).toBe(200);
    const body = await res.json();
    expect(body.hours).toBe(1);
    expect(body.bucketMinutes).toBe(1);
    expect(body.buckets.length).toBe(2);
    expect(body.summary.measuredMinutes).toBe(2);
    expect(body.hasP95).toBe(true);
  });

  it("refuses a server the session does not own", async () => {
    requireSession.mockResolvedValue({ accountId: "a2", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    const res = await callGET("s1");
    expect(res.status).toBe(404);
    expect(getServerTickHistory).not.toHaveBeenCalled();
  });

  it("lets an admin read another account's history through the owner lookup", async () => {
    requireSession.mockResolvedValue({ accountId: "adm", role: "admin", userId: "u-adm" });
    getServer.mockRejectedValueOnce(new FakeApiError(404));
    adminListServers.mockResolvedValue([{ server: { id: "s1", accountId: "a9" } }]);
    getServerTickHistory.mockResolvedValue({ hours: 24, minutes: [row(0)] });
    const res = await callGET("s1", "?hours=24");
    expect(res.status).toBe(200);
    expect(getServerTickHistory).toHaveBeenCalledWith("s1", 24, { account: "a9", userId: "u-adm" });
  });

  it("clamps a junk hours parameter to the default instead of trusting it", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user", userId: "u1" });
    getServer.mockResolvedValue({ accountId: "a1" });
    getServerTickHistory.mockResolvedValue({ hours: 24, minutes: [] });
    await callGET("s1", "?hours=notanumber");
    expect(getServerTickHistory).toHaveBeenCalledWith("s1", 24, { account: "a1", userId: "u1" });
  });

  it("reports hasP95 false when no minute in the window carried a tail", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    getServerTickHistory.mockResolvedValue({ hours: 1, minutes: [row(0, { msptP95: undefined })] });
    const body = await (await callGET("s1", "?hours=1")).json();
    expect(body.hasP95).toBe(false);
  });

  // B2 (final review): hasP95 used to come from history.minutes.some(...) —
  // the RAW rows — while the line the panel actually draws comes from the
  // BUCKETS. A tail-carrying minute that never survives bucketize's own
  // domain filter could still flip hasP95 true, labelling a p95 axis
  // (`p95 MSPT · 0-Nms`) over a plot with nothing in it.
  it("does not report hasP95 true from a minute that never survives into any bucket", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    // Date.now() is mocked to 2026-08-01T01:00:00Z; hours=1 puts domainStartMs
    // at 2026-08-01T00:00:00Z. The first row is a full day earlier — well
    // outside the domain bucketize actually builds buckets from — and must
    // not be able to turn the p95 axis on. The second row is IN-domain but
    // carries no tail.
    getServerTickHistory.mockResolvedValue({
      hours: 1,
      minutes: [
        row(0, { minute: "2026-07-31T00:00:00.000Z", msptP95: 40 }),
        row(0, { msptP95: undefined }),
      ],
    });
    const body = await (await callGET("s1", "?hours=1")).json();
    expect(body.buckets.length).toBe(1);
    expect(body.hasP95).toBe(false);
  });

  it("returns 404 when server record has no accountId (admin escalation path)", async () => {
    // The ownership check short-circuits for admins, so control reaches the
    // accountId guard. Non-admin sessions would fail at the ownership check
    // before reaching this guard, so we must test with an admin.
    requireSession.mockResolvedValue({ accountId: "adm", role: "admin" });
    getServer.mockResolvedValue({ accountId: undefined });
    const res = await callGET("s1");
    expect(res.status).toBe(404);
    expect(getServerTickHistory).not.toHaveBeenCalled();
  });

  it("forwards control-plane errors as their original status", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    getServerTickHistory.mockRejectedValue(new FakeApiError(503));
    const res = await callGET("s1");
    expect(res.status).toBe(503);
  });
});
