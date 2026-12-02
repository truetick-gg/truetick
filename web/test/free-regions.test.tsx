import { render } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";

// Same stubbing as hero-live.test.tsx: lib/api starts with `import
// "server-only"`, which throws outside a server context.
vi.mock("server-only", () => ({}));

const getFreeAvailability = vi.fn();
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  getFreeAvailability: (timeoutMs?: number) => getFreeAvailability(timeoutMs),
}));

import { FreeRegions } from "@/components/landing/FreeRegions";

// The Free plan card used to hardcode "EU" while /free offered EU and NA. Which
// regions have a free pool is operator config (free_pool_cores per node), so
// the card reads it from the same endpoint /free does instead of retyping it.
describe("FreeRegions", () => {
  beforeEach(() => {
    // Block body: a returned mock would be treated as a cleanup hook (see
    // test/status-page.test.tsx for the gotcha).
    getFreeAvailability.mockReset();
  });

  it("names every region with a free pool, sorted, and omits regions without one", async () => {
    getFreeAvailability.mockResolvedValue({
      regions: [
        { region: "na", freeSlotsTotal: 4, freeSlotsOpen: 0, wakeSlots: 4 },
        { region: "ap", freeSlotsTotal: 0, freeSlotsOpen: 0, wakeSlots: 0 },
        { region: "eu", freeSlotsTotal: 2, freeSlotsOpen: 1, wakeSlots: 2 },
      ],
    });
    const { container } = render(<>{await FreeRegions()}</>);
    expect(container.textContent).toBe(" · EU & NA");
  });

  it("names only the regions the API reports — never a region it does not", async () => {
    getFreeAvailability.mockResolvedValue({
      regions: [{ region: "na", freeSlotsTotal: 4, freeSlotsOpen: 4, wakeSlots: 4 }],
    });
    const { container } = render(<>{await FreeRegions()}</>);
    expect(container.textContent).toBe(" · NA");
  });

  it("names no region when no region has a free pool", async () => {
    getFreeAvailability.mockResolvedValue({
      regions: [{ region: "eu", freeSlotsTotal: 0, freeSlotsOpen: 0, wakeSlots: 0 }],
    });
    expect(await FreeRegions()).toBeNull();
  });

  it("fails soft to naming no region when the control plane throws", async () => {
    getFreeAvailability.mockRejectedValue(new Error("ECONNREFUSED"));
    expect(await FreeRegions()).toBeNull();
  });

  // The landing page renders this beside HeroLive, and cp() is `no-store`: a
  // hung control plane holds the page for as long as the timeout allows. It
  // must be HeroLive's short budget, not cp()'s 20s default.
  it("passes a short timeout, not cp()'s 20s default", async () => {
    getFreeAvailability.mockResolvedValue({ regions: [] });
    await FreeRegions();
    const timeoutMs = getFreeAvailability.mock.calls[0][0];
    expect(timeoutMs).toBeGreaterThan(0);
    expect(timeoutMs).toBeLessThanOrEqual(2_000);
  });
});
