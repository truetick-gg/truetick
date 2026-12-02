import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";

import { ServersTable } from "@/components/admin/ServersTable";
import { playersOnline } from "@/lib/adminHealth";
import type { AdminServer, Server } from "@/lib/api";

function makeServer(overrides: Partial<Server> & Pick<Server, "id" | "hostname">): Server {
  return {
    container: `c-${overrides.id}`,
    addr: "127.0.0.1:25565",
    state: "running",
    ...overrides,
  } as Server;
}

function row(id: string, opts: { players: number; live: boolean; state?: string }): AdminServer {
  return {
    server: makeServer({ id, hostname: `${id}.truetick.gg`, state: opts.state ?? "running" }),
    ownerEmail: `${id}@x.com`,
    tps: opts.live ? 20 : 0, mspt: opts.live ? 10 : 0,
    players: opts.players, live: opts.live,
  };
}

describe("playersOnline", () => {
  it("returns zeros for an empty fleet", () => {
    expect(playersOnline([])).toEqual({ players: 0, liveServers: 0, notReporting: 0 });
  });

  it("sums players across live servers only", () => {
    const rows = [row("a", { players: 3, live: true }), row("b", { players: 7, live: true })];
    expect(playersOnline(rows)).toEqual({ players: 10, liveServers: 2, notReporting: 0 });
  });

  // live == false → backend sends players = 0; the sum must not treat a stale
  // sample as a real zero-player reading, and a sleeping server is not "not
  // reporting" — only a RUNNING server without live stats is.
  it("counts a running server without live stats as notReporting, sleeping ones not at all", () => {
    const rows = [
      row("live1", { players: 4, live: true }),
      row("stale", { players: 0, live: false, state: "running" }),
      row("asleep", { players: 0, live: false, state: "sleeping" }),
    ];
    expect(playersOnline(rows)).toEqual({ players: 4, liveServers: 1, notReporting: 1 });
  });
});

describe("ServersTable Players column", () => {
  it("shows the live player count and an honest dash for non-live rows", () => {
    const rows = [
      row("busy", { players: 12, live: true }),
      row("quiet", { players: 0, live: false, state: "sleeping" }),
    ];
    render(<ServersTable rows={rows} />);
    expect(screen.getByText("Players")).toBeTruthy();
    const busyRow = screen.getByText("busy.truetick.gg").closest("tr")!;
    const quietRow = screen.getByText("quiet.truetick.gg").closest("tr")!;
    // Players cell sits right after TPS/MSPT (cell index 4).
    expect(busyRow.cells[4].textContent).toBe("12");
    expect(quietRow.cells[4].textContent).toBe("—");
  });
});
