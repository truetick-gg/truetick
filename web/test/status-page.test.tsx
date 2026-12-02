import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";

const getFleetStats = vi.fn();
vi.mock("@/lib/api", () => ({ getFleetStats: (...a: unknown[]) => getFleetStats(...a) }));

import StatusPage, { metadata } from "@/app/(marketing)/status/page";

describe("/status page", () => {
  beforeEach(() => {
    // Do NOT write `beforeEach(() => getFleetStats.mockReset())`: mockReset()
    // returns the mock itself (chainable), and vitest treats any function
    // returned from beforeEach as a post-test cleanup hook — it re-invokes
    // getFleetStats() after the test body finishes, using whatever
    // implementation was active during the test. For the rejecting test that
    // produces a second, unawaited rejected promise attributed to the test,
    // reported as an unrelated-looking failure. Block body -> no return value.
    getFleetStats.mockReset();
  });

  it("links the status monitor alongside fleet stats", async () => {
    getFleetStats.mockResolvedValue({
      activeServers: 3, coresUsable: 14, coresUsed: 2.5,
      avgTps: 19.9, minTps: 19.5, liveSamples: 3,
    });
    render(await StatusPage());
    expect(screen.getByText(/servers active now/i)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /status\.truetick\.gg/i }))
      .toHaveAttribute("href", "https://status.truetick.gg");
    expect(screen.getByRole("heading", { name: /incident log/i })).toBeInTheDocument();
  });

  it("still links the monitor when fleet stats are unavailable — that's exactly when people come here", async () => {
    getFleetStats.mockRejectedValue(new Error("control-plane down"));
    render(await StatusPage());
    expect(screen.getByRole("link", { name: /status\.truetick\.gg/i }))
      .toHaveAttribute("href", "https://status.truetick.gg");
    // The fallback branch is exactly where deleting <IncidentLog> would stay green under a test
    // that asserted nothing about it, so this is the one that would have caught it.
    expect(screen.getByRole("heading", { name: /incident log/i })).toBeInTheDocument();
  });

  // getFleetStats sums the nodes that answer the capacity read in time
  // (internal/api/fleetstats.go, readCapacities under capacityFanoutTimeout):
  // a node that is down or slower than that is left out of both totals.
  // Free-tier pool and per-node leftovers are included, while a server needs
  // its whole share on ONE node — EU refused paid wakes with 5.5 such "free"
  // cores in the region (docs/ops/fleet.md, 2026-09-08). So the number is
  // unreserved CPU on the nodes answering now: not free capacity, not per
  // region, and not every node.
  it("labels spare CPU as unreserved on the nodes answering now, not as free capacity", async () => {
    getFleetStats.mockResolvedValue({
      activeServers: 3, coresUsable: 14, coresUsed: 2.5,
      avgTps: 19.9, minTps: 19.5, liveSamples: 3,
    });
    const { container } = render(await StatusPage());
    const text = container.textContent ?? "";
    expect(text).toMatch(/CPU cores unreserved on the nodes answering now, of 14/i);
    expect(text).not.toMatch(/all nodes/i);
    expect(text).not.toMatch(/cores? free\b/i);
  });

  it("says the same in the snippet: the nodes answering now, never all nodes", () => {
    const og = metadata.openGraph as { description?: string };
    for (const d of [metadata.description, og.description]) {
      expect(String(d)).toMatch(/unreserved on the nodes answering now/i);
      expect(String(d)).not.toMatch(/all nodes/i);
    }
  });

  // liveSamples counts only servers with a fresh, tick-live TPS reading
  // (internal/api/fleetstats.go): a running server that just woke, whose RCON
  // is stale, or whose core reports no tick data adds nothing. So zero samples
  // with servers running must not claim the fleet is asleep.
  it("with no TPS sample, names no cause it cannot know", async () => {
    getFleetStats.mockResolvedValue({
      activeServers: 2, coresUsable: 14, coresUsed: 1,
      avgTps: 0, minTps: 0, liveSamples: 0,
    });
    const { container } = render(await StatusPage());
    const text = container.textContent ?? "";
    expect(text).not.toMatch(/all (?:of them|servers) are (?:asleep|sleeping)/i);
    expect(text).toMatch(/no running server has a fresh TPS reading/i);
  });

  it("promises no per-region capacity the page does not show", () => {
    const og = metadata.openGraph as { description?: string };
    for (const d of [metadata.description, og.description]) {
      expect(String(d)).not.toMatch(/per region|free capacity/i);
    }
  });
});
