import { describe, it, expect, vi, afterEach } from "vitest";

// `lib/api` starts with `import "server-only"`, which throws outside a server
// context. Stub it so the module can be imported under vitest.
vi.mock("server-only", () => ({}));

import { adminListNodes, adminFleetSpend } from "@/lib/api";

function headers(call: any[]): Record<string, string> {
  return (call[1] as RequestInit).headers as Record<string, string>;
}

function mockFetch(status: number, body: unknown) {
  return vi.fn().mockResolvedValue({
    ok: status >= 200 && status < 300, status,
    json: async () => body, text: async () => JSON.stringify(body),
  });
}

afterEach(() => vi.restoreAllMocks());

describe("adminListNodes", () => {
  it("GETs /v1/admin/nodes with admin account header and maps AdminNode[]", async () => {
    const f = mockFetch(200, {
      nodes: [{
        id: "na-1", region: "na", state: "ready", role: "permanent",
        provider: "hetzner", costPerHourMicros: "50000", provisionedAtUnix: "1719792000",
        publicIp: "1.2.3.4", serversTotal: "10", runningServers: "3",
      }],
    });
    vi.stubGlobal("fetch", f);
    const nodes = await adminListNodes({ account: "admin-acct", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/admin/nodes");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin-acct");
    expect(nodes).toHaveLength(1);
    const n = nodes[0];
    expect(n.id).toBe("na-1");
    expect(n.region).toBe("na");
    expect(n.state).toBe("ready");
    expect(n.role).toBe("permanent");
    expect(n.provider).toBe("hetzner");
    expect(n.publicIp).toBe("1.2.3.4");
    // int64 string fields coerced to numbers
    expect(n.costPerHourMicros).toBe(50000);
    expect(typeof n.costPerHourMicros).toBe("number");
    expect(n.provisionedAtUnix).toBe(1719792000);
    expect(typeof n.provisionedAtUnix).toBe("number");
    expect(n.serversTotal).toBe(10);
    expect(n.runningServers).toBe(3);
  });

  it("returns [] when nodes field is missing", async () => {
    vi.stubGlobal("fetch", mockFetch(200, {}));
    const nodes = await adminListNodes({ account: "admin-acct", userId: "user-1" });
    expect(nodes).toEqual([]);
  });

  it("returns [] when nodes array is empty", async () => {
    vi.stubGlobal("fetch", mockFetch(200, { nodes: [] }));
    const nodes = await adminListNodes({ account: "admin-acct", userId: "user-1" });
    expect(nodes).toEqual([]);
  });

  it("defaults missing string fields to empty string", async () => {
    vi.stubGlobal("fetch", mockFetch(200, {
      nodes: [{ id: "x" }], // all other fields absent
    }));
    const nodes = await adminListNodes({ account: "admin-acct", userId: "user-1" });
    expect(nodes[0].region).toBe("");
    expect(nodes[0].state).toBe("");
    expect(nodes[0].provider).toBe("");
    expect(nodes[0].publicIp).toBe("");
    expect(nodes[0].costPerHourMicros).toBe(0);
    expect(nodes[0].serversTotal).toBe(0);
    expect(nodes[0].runningServers).toBe(0);
  });
});

describe("adminFleetSpend", () => {
  it("GETs /v1/admin/fleet-spend with admin account header and maps AdminFleetSpend", async () => {
    const f = mockFetch(200, {
      enabled: true,
      runRateMicrosPerHour: "120000",
      projectedMonthMicros: "86400000",
      budgetCapMicrosMonth: "500000000",
      activeBurstNodes: "2",
      totalNodes: "3",
    });
    vi.stubGlobal("fetch", f);
    const spend = await adminFleetSpend({ account: "admin-acct", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/admin/fleet-spend");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin-acct");
    expect(spend.enabled).toBe(true);
    // int64 string fields coerced to numbers
    expect(spend.runRateMicrosPerHour).toBe(120000);
    expect(typeof spend.runRateMicrosPerHour).toBe("number");
    expect(spend.projectedMonthMicros).toBe(86400000);
    expect(spend.budgetCapMicrosMonth).toBe(500000000);
    expect(spend.activeBurstNodes).toBe(2);
    expect(spend.totalNodes).toBe(3);
  });

  it("returns enabled=false and zeroed numbers when autoscaling is disabled", async () => {
    const f = mockFetch(200, { enabled: false });
    vi.stubGlobal("fetch", f);
    const spend = await adminFleetSpend({ account: "admin-acct", userId: "user-1" });
    expect(spend.enabled).toBe(false);
    expect(spend.runRateMicrosPerHour).toBe(0);
    expect(spend.projectedMonthMicros).toBe(0);
    expect(spend.budgetCapMicrosMonth).toBe(0);
    expect(spend.activeBurstNodes).toBe(0);
    expect(spend.totalNodes).toBe(0);
  });

  it("coerces numeric (non-string) int64 fields too", async () => {
    vi.stubGlobal("fetch", mockFetch(200, {
      enabled: true,
      runRateMicrosPerHour: 999,
      projectedMonthMicros: 12345,
      budgetCapMicrosMonth: 0,
      activeBurstNodes: 1,
      totalNodes: 1,
    }));
    const spend = await adminFleetSpend({ account: "admin-acct", userId: "user-1" });
    expect(spend.runRateMicrosPerHour).toBe(999);
    expect(typeof spend.runRateMicrosPerHour).toBe("number");
  });
});
