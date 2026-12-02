import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({ requireStaff: async () => ({ accountId: "admin1", role: "admin" }) }));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({ adminServerLogsAction: vi.fn(async () => ({ lines: [], cursor: "", containerMissing: false })) }));
vi.mock("@/lib/api", () => ({
  adminGetServer: vi.fn(async () => ({
    server: { id: "s1", hostname: "chaos", state: "running", region: "na", ramMb: 8192, diskUsageKnown: true, diskUsageMb: 1024, diskQuotaEffectiveMb: 10240 },
    // tpsSource predates neither this fixture nor the 19.9 assertion below:
    // the row always meant "the core reported 19.9", so it says so now that an
    // absent source means "no reading yet" rather than "trust the number".
    ownerEmail: "own@x", tps: 19.9, mspt: 12, players: 3, live: true, tpsSource: "TPS_SOURCE_CORE",
  })),
  adminServerTimeline: vi.fn(async () => ([
    { ts: "2026-07-11T10:00:00Z", source: "system", kind: "wake.join", detail: "", actor: "" },
    { ts: "2026-07-11T09:00:00Z", source: "user", kind: "power.stop", detail: "", actor: "u1" },
  ])),
  adminServerMetrics: vi.fn(async () => ({ tps: 19.9, mspt: 12, players: 3, live: true, series: [], cpuPercent: 10, memUsedMb: 1, memLimitMb: 2 })),
}));

import AdminServerPage from "@/app/dashboard/admin/servers/[id]/page";

describe("admin server forensics page", () => {
  it("renders header, live metrics, and merged timeline", async () => {
    render(await AdminServerPage({ params: Promise.resolve({ id: "s1" }) }));
    expect(screen.getByText("chaos")).toBeTruthy();
    expect(screen.getByText(/own@x/)).toBeTruthy();
    expect(screen.getByText(/wake.join/)).toBeTruthy();
    expect(screen.getByText(/power.stop/)).toBeTruthy();
    expect(screen.getByText(/19.9/)).toBeTruthy();
    // Disk-quota override moved here from the servers table (2026-07-13).
    expect(screen.getByLabelText("Disk quota override, GB")).toBeTruthy();
  });
  // live=true says the tick stats are fresh (mspt and players are real), NOT
  // that a TPS reading exists: the `tick` flavor sets it on the first poll,
  // while the world tick counter needs a second poll to yield a rate — and a
  // pause-when-empty world never yields one. `tps` is then 0 purely as a
  // zero value, and tpsSource is the only thing that says so. This is the same
  // defect already fixed in ServersTable; the detail page kept printing it.
  it("shows a dash, not a fabricated 0.0, when live with no TPS reading", async () => {
    const api = await import("@/lib/api");
    vi.mocked(api.adminGetServer as any).mockResolvedValueOnce({
      server: { id: "s1", hostname: "chaos", state: "running", region: "na", ramMb: 8192 },
      ownerEmail: "own@x", tps: 0, mspt: 3, players: 2, live: true, tpsSource: "TPS_SOURCE_UNSPECIFIED",
    });
    render(await AdminServerPage({ params: Promise.resolve({ id: "s1" }) }));
    expect(screen.queryByText(/TPS 0\.0/)).toBeNull();
    expect(screen.getByText(/TPS —/)).toBeTruthy();
    // MSPT and the player count are real measurements — the honest degradation
    // is to drop the TPS number, not the whole line ("not reporting" would be
    // a second, opposite lie about a server that IS reporting).
    expect(screen.getByText(/MSPT 3ms/)).toBeTruthy();
    expect(screen.getByText(/2 online/)).toBeTruthy();
    expect(screen.queryByText(/not reporting/)).toBeNull();
  });
  it("renders honest empty timeline marker", async () => {
    const api = await import("@/lib/api");
    vi.mocked(api.adminServerTimeline as any).mockResolvedValueOnce([]);
    render(await AdminServerPage({ params: Promise.resolve({ id: "s1" }) }));
    expect(screen.getByText(/events recorded since/i)).toBeTruthy();
  });
  // The Operations forms (power / RAM / plan / version) and the disk-quota
  // override used to stand on the body grid while Timeline and Logs below
  // them drew .block cards. One surface for the whole page now.
  it("puts Operations and the disk-quota override on a section card", async () => {
    render(await AdminServerPage({ params: Promise.resolve({ id: "s1" }) }));
    const quota = screen.getByLabelText("Disk quota override, GB").closest("section.section-card.block");
    expect(quota).not.toBeNull();
    expect(screen.getByRole("heading", { level: 2, name: "Operations" }).closest("section.section-card.block")).toBe(quota);
  });
});
