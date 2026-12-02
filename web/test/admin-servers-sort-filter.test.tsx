import { describe, it, expect, beforeEach } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { ServersTable } from "@/components/admin/ServersTable";
import type { AdminServer, Server } from "@/lib/api";

function makeServer(overrides: Partial<Server> & Pick<Server, "id" | "hostname">): Server {
  return { container: `c-${overrides.id}`, addr: "127.0.0.1:25565", state: "running", ...overrides } as Server;
}

const rows: AdminServer[] = [
  {
    server: makeServer({ id: "s1", hostname: "alice-smp", state: "running", lastActiveAt: "2026-07-20T00:00:00Z" }),
    ownerEmail: "alice@x.com", tps: 20, mspt: 12, players: 2, live: true,
  },
  {
    server: makeServer({ id: "s2", hostname: "bob-creative", state: "hibernated", lastActiveAt: "2026-07-22T00:00:00Z" }),
    ownerEmail: "bob@y.com", tps: 0, mspt: 0, players: 0, live: false,
  },
  {
    server: makeServer({ id: "s3", hostname: "carl-broken", state: "start_failed", lastActiveAt: "2026-07-19T00:00:00Z" }),
    ownerEmail: "carl@z.com", tps: 0, mspt: 0, players: 0, live: false,
  },
];

function hostnames() {
  return screen.getAllByRole("link").map((l) => l.textContent).filter((t) => t && !t.includes("forensics"));
}

beforeEach(() => window.localStorage.clear());

describe("ServersTable sort + filter", () => {
  it("defaults to Last active desc when nothing is stored", () => {
    render(<ServersTable rows={rows} />);
    expect(hostnames()).toEqual(["bob-creative", "alice-smp", "carl-broken"]);
  });

  it("shows chip counts for All/Running/Sleeping/Problem", () => {
    render(<ServersTable rows={rows} />);
    expect(screen.getByText("All (3)")).toBeTruthy();
    expect(screen.getByText("Running (1)")).toBeTruthy();
    expect(screen.getByText("Sleeping (1)")).toBeTruthy();
    expect(screen.getByText("Problem (1)")).toBeTruthy();
  });

  it("Problem chip narrows to only the failed server", () => {
    render(<ServersTable rows={rows} />);
    fireEvent.click(screen.getByText("Problem (1)"));
    expect(screen.getByText("carl-broken")).toBeTruthy();
    expect(screen.queryByText("alice-smp")).toBeNull();
    expect(screen.queryByText("bob-creative")).toBeNull();
  });

  it("clicking the Hostname header sorts alphabetically; clicking again reverses", () => {
    render(<ServersTable rows={rows} />);
    fireEvent.click(screen.getByText("Hostname"));
    expect(hostnames()).toEqual(["alice-smp", "bob-creative", "carl-broken"]);
    fireEvent.click(screen.getByText(/Hostname/));
    expect(hostnames()).toEqual(["carl-broken", "bob-creative", "alice-smp"]);
  });

  it("persists the chosen chip filter across remounts via localStorage", () => {
    const { unmount } = render(<ServersTable rows={rows} />);
    fireEvent.click(screen.getByText("Problem (1)"));
    unmount();
    render(<ServersTable rows={rows} />);
    expect(screen.getByText("carl-broken")).toBeTruthy();
    expect(screen.queryByText("alice-smp")).toBeNull();
  });
});

describe("ServersTable measured-TPS marker", () => {
  it("marks a measured TPS with ~ and leaves a core-reported one bare (ADR-0057)", () => {
    const mixed: AdminServer[] = [
      { server: makeServer({ id: "p1", hostname: "paper-smp", state: "running" }),
        ownerEmail: "a@x.com", tps: 19.8, mspt: 12, players: 1, live: true, tpsSource: "TPS_SOURCE_CORE" },
      { server: makeServer({ id: "v1", hostname: "vanilla-smp", state: "running" }),
        ownerEmail: "b@x.com", tps: 20, mspt: 1, players: 1, live: true, tpsSource: "TPS_SOURCE_MEASURED" },
    ];
    render(<ServersTable rows={mixed} />);
    expect(screen.getByText("19.8 / 12ms")).toBeTruthy();
    expect(screen.getByText("~20.0 / 1ms")).toBeTruthy();
  });

  // The exact bug this fix closes: a live row with no TPS reading yet
  // (TickLive true, TPSSource Unspecified — first poll after start/wake)
  // used to render "0.0 / Xms" with no marker, indistinguishable from a core
  // that genuinely reported a measured zero.
  it("shows a dash for TPS (not a fabricated 0.0) when live but not yet measured", () => {
    const rows: AdminServer[] = [
      { server: makeServer({ id: "w1", hostname: "just-woke", state: "running" }),
        ownerEmail: "c@x.com", tps: 0, mspt: 3, players: 0, live: true },
    ];
    render(<ServersTable rows={rows} />);
    expect(screen.getByText("— / 3ms")).toBeTruthy();
    expect(screen.queryByText(/0\.0/)).toBeNull();
  });
});
