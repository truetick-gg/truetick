import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";

// mocks holds the reassignable per-test implementation for adminListServers
// (Finding 2: a rejected RPC must NOT be swallowed into a
// fabricated "All clear" — see admin-overview.test.tsx's failure-state tests).
// vi.hoisted is required because vi.mock factories are hoisted above imports.
const mocks = vi.hoisted(() => ({
  adminListServers: vi.fn(async () => ([
    { server: { id: "slow", hostname: "slow", state: "running", updatedAt: "2026-07-10T00:00:00Z" }, ownerEmail: "u@x", tps: 12.4, mspt: 55, players: 1, live: true },
  ])),
}));

vi.mock("@/lib/session", () => ({ requireStaff: async () => ({ accountId: "admin1", role: "admin" }) }));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/lib/api", () => ({
  adminGetStats: async () => ({ usersTotal: 2, usersNew: 0, days: 30, serversTotal: 4, serversByState: { hibernated: 4 }, topupMicros: 0, chargeMicros: 0 }),
  getCapacity: async () => ({ activeServers: 0, coresUsed: 0, coresUsable: 7, ramUsedMb: 0, ramUsableMb: 60000, diskFreeMb: 400000, diskTotalMb: 466000, cpuTiers: [] }),
  getRegions: async () => ([
    { region: "na", label: "NA", available: true, freeAvailable: false, capacity: { activeServers: 0, coresUsed: 0, coresUsable: 7, ramUsedMb: 0, ramUsableMb: 60000, diskFreeMb: 66000, diskTotalMb: 466000, cpuTiers: [] } },
    { region: "eu", label: "EU", available: true, freeAvailable: false, capacity: { activeServers: 1, coresUsed: 2, coresUsable: 7, ramUsedMb: 4096, ramUsableMb: 60000, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] } },
  ]),
  getFleetStats: async () => ({ activeServers: 1, liveSamples: 0, avgTps: 0, minTps: 0, coresUsable: 14, coresUsed: 2, cpusPerServer: 1 }),
  adminListServers: mocks.adminListServers,
}));

import AdminOverview from "@/app/dashboard/admin/page";

describe("admin overview per-region capacity", () => {
  beforeEach(() => vi.clearAllMocks());
  it("renders one capacity card per region with NA and EU labels", async () => {
    render(await AdminOverview());
    expect(screen.getByText(/Capacity · NA/)).toBeTruthy();
    expect(screen.getByText(/Capacity · EU/)).toBeTruthy();
    // EU shows its own cores (2/7), proving per-region (not the global snapshot)
    expect(screen.getByText(/cores 2\/7/)).toBeTruthy();
    // Attention surfaces the low-TPS offender (server problems only).
    expect(screen.getByText("slow")).toBeTruthy();
    expect(screen.getByText(/offender/)).toBeTruthy();
    // Health strip renders per-region pills (cores% appears for regions with capacity data).
    expect(screen.getAllByText(/cores/).length).toBeGreaterThan(0);
    // Real disk branch: used = 466000-66000 = 400000 MB → 400000/1024 = 390.625 → "391";
    // total 466000/1024 = 455.07 → "455".
    expect(screen.getByText(/disk 391\/455 GB/)).toBeTruthy();
    // EU has no disk data (diskTotalMb 0) → its card shows the honest "disk —".
    expect(screen.getByText(/disk —/)).toBeTruthy();
    // Relabeled tile: top-ups are net of refunds, not gross (Finding 2).
    expect(screen.getByText(/Paddle top-ups \(net\)/)).toBeTruthy();
  });

  it("renders an honest failure state (not All clear) when adminListServers rejects", async () => {
    mocks.adminListServers.mockRejectedValueOnce(new Error("rpc unavailable"));
    render(await AdminOverview());
    expect(screen.getByText(/Attention data unavailable/)).toBeTruthy();
    expect(screen.queryByText(/All clear/)).toBeNull();
  });
});
