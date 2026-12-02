import { describe, it, expect } from "vitest";
import { serversSummaryLine } from "@/lib/serversSummary";
import type { Server } from "@/lib/api";

function makeServer(overrides: Partial<Server> = {}): Server {
  return {
    id: "abc",
    hostname: "survival.truetick.gg",
    container: "mc_abc",
    addr: "0.0.0.0",
    state: "hibernated",
    wakeOnJoin: true,
    bedrockCrossplay: false,
    moving: false,
    canMoveToNodeWithRoom: false,
    moveSizeMb: 0,
    nextRenameAt: "",
    previousNames: [],
    renameHoldUntil: "",
    renameNextIfNow: "",
    renaming: false,
    renameAvailable: false,
    ...overrides,
  };
}

describe("serversSummaryLine", () => {
  it("handles a single server with RAM", () => {
    const line = serversSummaryLine([makeServer({ ramMb: 4096 })]);
    expect(line).toBe("1 server · 4096 MB total · you pay metered for active GB-hours");
  });

  it("uses plural for multiple servers", () => {
    const line = serversSummaryLine([
      makeServer({ ramMb: 2048 }),
      makeServer({ id: "def", ramMb: 4096 }),
    ]);
    expect(line).toBe("2 servers · 6144 MB total · you pay metered for active GB-hours");
  });

  it("omits MB total when no server has ramMb", () => {
    const line = serversSummaryLine([makeServer({ ramMb: undefined })]);
    expect(line).toBe("1 server · you pay metered for active GB-hours");
  });

  // The billing clause names the plans the list actually holds (meter.go skips
  // flat; free never touches the wallet) — an empty list holds none, so it
  // makes no billing claim. (ServersEmptyOrList shows its empty state before
  // ever calling this, so no user sees this string.)
  it("handles zero-length list gracefully — no plans, so no billing claim", () => {
    const line = serversSummaryLine([]);
    expect(line).toBe("0 servers");
    expect(line).not.toContain("metered");
  });
});
