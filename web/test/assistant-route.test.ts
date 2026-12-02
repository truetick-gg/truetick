import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));
const requireSession = vi.fn();
vi.mock("@/lib/session", () => ({ requireSession: () => requireSession() }));

beforeEach(() => {
  vi.restoreAllMocks();
  process.env.MCHOST_API_KEY = "svc";
  process.env.CONTROLPLANE_URL = "http://cp";
  requireSession.mockResolvedValue({ accountId: "acc", userId: "u1", role: "admin" });
});

describe("assistant route", () => {
  it("forwards the session's own account and user, never a fallback owner", async () => {
    const fetchMock = vi.spyOn(global, "fetch").mockResolvedValue(new Response("data: {}\n\n", { headers: { "Content-Type": "text/event-stream" } }));
    const { POST } = await import("@/app/dashboard/servers/[id]/assistant/route");
    const res = await POST(new Request("http://x", { method: "POST", body: JSON.stringify({ action: "turn", text: "why lag" }) }), { params: Promise.resolve({ id: "srv" }) });
    expect(res.headers.get("Content-Type")).toBe("text/event-stream");
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("http://cp/v1/servers/srv/assistant/turn");
    const h = init.headers as Record<string, string>;
    expect(h["X-Account-Id"]).toBe("acc");
    expect(h["X-User-Id"]).toBe("u1");
    expect(h["x-api-key"]).toBe("svc");
  });

  // NOTE ON THIS TEST: the brief's literal body was `{ action: "delete" }`,
  // but "delete" is one of the five documented actions (task-14-brief.md
  // line 9; control plane exposes .../assistant/delete) and IS in this
  // route's ACTIONS set — with the brief's own sample implementation that
  // body does NOT 400, it proceeds to fetch. Read literally the given test
  // would have exercised real global.fetch against a nonexistent "http://cp"
  // host instead of testing the 400 path its own title and second assertion
  // describe. Using a string that is genuinely not in ACTIONS is what makes
  // the title ("rejects an unknown action") and both assertions true.
  // S2: apply/undo reach the control plane with only the fields it expects,
  // bounded, and a decision that is either "apply" or "dismiss" — nothing
  // else the browser sends can turn a dismiss into an apply.
  it("forwards apply and undo with bounded ids and a two-valued decision", async () => {
    const fetchMock = vi.spyOn(global, "fetch").mockResolvedValue(new Response("{}", { status: 200 }));
    const { POST } = await import("@/app/dashboard/servers/[id]/assistant/route");
    const long = "a".repeat(500);
    await POST(new Request("http://x", { method: "POST", body: JSON.stringify({ action: "apply", actionId: long, decision: "yes please" }) }), { params: Promise.resolve({ id: "srv" }) });
    await POST(new Request("http://x", { method: "POST", body: JSON.stringify({ action: "undo", turnId: "t1", extra: "x" }) }), { params: Promise.resolve({ id: "srv" }) });
    const [applyUrl, applyInit] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(applyUrl).toBe("http://cp/v1/servers/srv/assistant/apply");
    expect(JSON.parse(String(applyInit.body))).toEqual({ actionId: "a".repeat(64), decision: "dismiss" });
    const [undoUrl, undoInit] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(undoUrl).toBe("http://cp/v1/servers/srv/assistant/undo");
    expect(JSON.parse(String(undoInit.body))).toEqual({ turnId: "t1" });
  });

  it("rejects an unknown action without calling the control plane", async () => {
    const fetchMock = vi.spyOn(global, "fetch");
    const { POST } = await import("@/app/dashboard/servers/[id]/assistant/route");
    const res = await POST(new Request("http://x", { method: "POST", body: JSON.stringify({ action: "nonsense" }) }), { params: Promise.resolve({ id: "srv" }) });
    expect(res.status).toBe(400);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  // Task 14 review r1, Important (plan-mandated): closing the tab must
  // cancel the in-flight control-plane turn (model calls, tools, budget
  // spend), not let it run to completion or the 240s TurnTimeout. The
  // incoming Request's AbortSignal must be forwarded to the upstream fetch
  // so an aborted client request actually aborts the forwarded one.
  // Built as a minimal request-shaped object rather than `new Request(url,
  // { signal })`: jsdom's Request constructor rejects a signal from its own
  // AbortController with "Expected signal to be an instance of AbortSignal"
  // (a realm-mismatch quirk between jsdom's and undici's AbortSignal, not
  // something route.ts controls). The route only ever reads `req.signal` and
  // (for POST) awaits `req.json()`, so a plain object with those two members
  // exercises exactly the same code path.
  it("forwards the incoming request's abort signal to the upstream turn fetch", async () => {
    const fetchMock = vi.spyOn(global, "fetch").mockResolvedValue(new Response("data: {}\n\n", { headers: { "Content-Type": "text/event-stream" } }));
    const { POST } = await import("@/app/dashboard/servers/[id]/assistant/route");
    const controller = new AbortController();
    const req = { signal: controller.signal, json: async () => ({ action: "turn", text: "why lag" }) } as unknown as Request;
    await POST(req, { params: Promise.resolve({ id: "srv" }) });
    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(init.signal).toBe(controller.signal);
    expect(init.signal!.aborted).toBe(false);
    controller.abort();
    expect(init.signal!.aborted).toBe(true);
  });

  it("forwards the incoming request's abort signal on GET thread", async () => {
    const fetchMock = vi.spyOn(global, "fetch").mockResolvedValue(new Response("{}", { headers: { "Content-Type": "application/json" } }));
    const { GET } = await import("@/app/dashboard/servers/[id]/assistant/route");
    const controller = new AbortController();
    const req = { signal: controller.signal } as unknown as Request;
    await GET(req, { params: Promise.resolve({ id: "srv" }) });
    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(init.signal).toBe(controller.signal);
  });
});
