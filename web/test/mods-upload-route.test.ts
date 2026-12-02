import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));

const requireSession = vi.fn();
const getServer = vi.fn();

vi.mock("@/lib/session", () => ({ requireSession: () => requireSession() }));
vi.mock("@/lib/api", () => ({
  getServer: (...a: unknown[]) => getServer(...a),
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
  const { POST } = await import("@/app/dashboard/servers/[id]/mods/upload/route");
  // What the panel's own fetch() carries; authorizeServerRoute refuses a POST
  // that can't show it came from the panel (route-auth.test.ts).
  const headers: Record<string, string> = { "sec-fetch-site": "same-origin" };
  if (contentLength) headers["content-length"] = contentLength;
  const req = new Request(`http://localhost/upload?${qs}`, { method: "POST", body: "data", headers });
  return POST(req, { params: Promise.resolve({ id }) });
}

describe("mods upload route", () => {
  it("owner: proxies and returns 204, forwarding encoded filename and the api key", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    const fetchMock = stubFetch({ ok: true });
    process.env.MCHOST_API_KEY = "secret";
    const res = await callPOST("s1", "filename=my+mod.jar");
    expect(res.status).toBe(204);
    const url = String(fetchMock.mock.calls[0][0]);
    expect(url).toContain("/v1/servers/s1/mods/upload?");
    expect(url).toContain("filename=my%20mod.jar");
    expect((fetchMock.mock.calls[0][1] as { headers: Record<string, string> }).headers["x-api-key"]).toBe("secret");
  });

  it("forwards content-length as x-upload-size", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    const fetchMock = stubFetch({ ok: true });
    await callPOST("s1", "filename=x.jar", "14529653");
    const headers = (fetchMock.mock.calls[0][1] as { headers: Record<string, string> }).headers;
    expect(headers["x-upload-size"]).toBe("14529653");
  });

  it("omits x-upload-size when no content-length", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "a1" });
    const fetchMock = stubFetch({ ok: true });
    await callPOST("s1", "filename=x.jar");
    const headers = (fetchMock.mock.calls[0][1] as { headers: Record<string, string> }).headers;
    expect(headers["x-upload-size"]).toBeUndefined();
  });

  it("non-owner: getServer returns a different accountId -> 404, never calls fetch", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockResolvedValue({ accountId: "OTHER" });
    const fetchMock = stubFetch({ ok: true });
    const res = await callPOST("s1", "filename=x.jar");
    expect(res.status).toBe(404);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("non-owner: getServer throws -> 404, never calls fetch", async () => {
    requireSession.mockResolvedValue({ accountId: "a1", role: "user" });
    getServer.mockRejectedValue(new Error("not found"));
    const fetchMock = stubFetch({ ok: true });
    const res = await callPOST("s1", "filename=x.jar");
    expect(res.status).toBe(404);
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
