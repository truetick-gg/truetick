import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("@/lib/session", () => ({ requireSession: vi.fn() }));
vi.mock("@/lib/api", () => ({
  getServer: vi.fn(),
  adminListServers: vi.fn(),
  ApiError: class ApiError extends Error { status: number; constructor(s: number) { super("e"); this.status = s; } },
}));

import { GET } from "./route";
import { requireSession } from "@/lib/session";
import { getServer } from "@/lib/api";

const params = (id: string) => ({ params: Promise.resolve({ id }) });

describe("file download proxy", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    global.fetch = vi.fn(async () =>
      new Response("filebytes", { status: 200, headers: { "Content-Disposition": 'attachment; filename="latest.log"' } }),
    ) as unknown as typeof fetch;
  });

  it("404s when the caller does not own the server", async () => {
    (requireSession as any).mockResolvedValue({ accountId: "acc-1", role: "user" });
    (getServer as any).mockResolvedValue({ id: "s1", accountId: "acc-2" });
    const res = await GET(new Request("http://x/?path=logs/latest.log"), params("s1"));
    expect(res.status).toBe(404);
    // Ownership is rejected BEFORE any upstream fetch — no bytes requested.
    expect(global.fetch).not.toHaveBeenCalled();
  });

  it("forwards the upstream error status (e.g. 503 node-unavailable, not a misleading 404)", async () => {
    (requireSession as any).mockResolvedValue({ accountId: "acc-1", role: "user" });
    (getServer as any).mockResolvedValue({ id: "s1", accountId: "acc-1" });
    global.fetch = vi.fn(async () => new Response("node unavailable", { status: 503 })) as unknown as typeof fetch;
    const res = await GET(new Request("http://x/?path=logs/latest.log"), params("s1"));
    expect(res.status).toBe(503);
  });

  it("streams the file for the owner", async () => {
    (requireSession as any).mockResolvedValue({ accountId: "acc-1", role: "user" });
    (getServer as any).mockResolvedValue({ id: "s1", accountId: "acc-1" });
    const res = await GET(new Request("http://x/?path=logs/latest.log"), params("s1"));
    expect(res.status).toBe(200);
    expect(res.headers.get("Content-Disposition")).toContain("latest.log");
    expect(await res.text()).toBe("filebytes");
  });
});
