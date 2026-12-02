import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));

const requireSession = vi.fn();
const getServer = vi.fn();
const adminListServers = vi.fn();

class FakeApiError extends Error {
  status: number;
  constructor(status: number) { super("api"); this.status = status; }
}

vi.mock("@/lib/session", () => ({ requireSession: () => requireSession() }));
vi.mock("@/lib/api", () => ({
  ApiError: FakeApiError,
  getServer: (...a: unknown[]) => getServer(...a),
  adminListServers: (...a: unknown[]) => adminListServers(...a),
}));

beforeEach(() => {
  vi.clearAllMocks();
  vi.unstubAllGlobals();
});

function stubFetch(resp: { ok: boolean; status?: number; text?: string }) {
  const fn = vi.fn().mockResolvedValue({
    ok: resp.ok, status: resp.status ?? 200, text: async () => resp.text ?? "",
  });
  vi.stubGlobal("fetch", fn);
  return fn;
}

async function callPOST(id: string, qs: string, contentLength?: string) {
  const { POST } = await import("@/app/dashboard/servers/[id]/files/upload/route");
  // What the panel's own fetch() carries; authorizeServerRoute refuses a POST
  // that can't show it came from the panel (route-auth.test.ts).
  const headers: Record<string, string> = { "sec-fetch-site": "same-origin" };
  if (contentLength) headers["content-length"] = contentLength;
  const req = new Request(`http://localhost/upload?${qs}`, { method: "POST", body: "data", headers });
  return POST(req, { params: Promise.resolve({ id }) });
}

describe("file upload route", () => {
  it("owner: proxies and returns 204, forwarding encoded path+filename and the api key", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    const fetchMock = stubFetch({ ok: true });
    process.env.MCHOST_API_KEY = "secret";
    const res = await callPOST("s1", "path=world%2Fx&filename=my+pack.zip");
    expect(res.status).toBe(204);
    const url = String(fetchMock.mock.calls[0][0]);
    expect(url).toContain("/v1/servers/s1/files/upload?");
    expect(url).toContain("path=world%2Fx");
    expect(url).toContain("filename=my%20pack.zip");
    expect((fetchMock.mock.calls[0][1] as { headers: Record<string, string> }).headers["x-api-key"]).toBe("secret");
  });

  it("non-owner non-admin: 404, never calls fetch", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "OTHER" });
    const fetchMock = stubFetch({ ok: true });
    const res = await callPOST("s1", "path=&filename=x.zip");
    expect(res.status).toBe(404);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("forwards an upstream error body and status", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    stubFetch({ ok: false, status: 413, text: "upload too large" });
    const res = await callPOST("s1", "path=&filename=big.zip");
    expect(res.status).toBe(413);
    expect(await res.text()).toBe("upload too large");
  });

  it("forwards content-length as x-upload-size", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    const fetchMock = stubFetch({ ok: true });
    process.env.MCHOST_API_KEY = "secret";
    await callPOST("s1", "path=&filename=x.jar", "14529653");
    const headers = (fetchMock.mock.calls[0][1] as { headers: Record<string, string> }).headers;
    expect(headers["x-upload-size"]).toBe("14529653");
  });

  it("omits x-upload-size when no content-length", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    const fetchMock = stubFetch({ ok: true });
    await callPOST("s1", "path=&filename=x.jar");
    const headers = (fetchMock.mock.calls[0][1] as { headers: Record<string, string> }).headers;
    expect(headers["x-upload-size"]).toBeUndefined();
  });
});
