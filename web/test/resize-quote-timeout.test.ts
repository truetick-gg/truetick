import { describe, it, expect, vi, afterEach } from "vitest";

// `lib/api` starts with `import "server-only"`; stub it so the module imports
// under vitest (same as api.test.ts).
vi.mock("server-only", () => ({}));

import { getResizeQuote } from "@/lib/api";

// restoreAllMocks puts the AbortSignal.timeout spy back but not the fetch
// stub; vi.stubGlobal is undone only by unstubAllGlobals.
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function quoteFetch() {
  return vi.fn().mockResolvedValue({
    ok: true, status: 200,
    json: async () => ({ ramMb: "4096", hourlyMicros: "48000", dailyMicros: "400000", discountBps: 0 }),
    text: async () => "",
  });
}

// GetResizeQuote asks the server's node for capacity, and a remote node's
// GetCapacity has no deadline of its own. A caller that must not hold its
// tab's action queue (PlanSwitch's price, via getPlanPriceAction) bounds the
// request itself; every other caller keeps cp()'s default.
describe("getResizeQuote request bound", () => {
  it("uses the caller's timeout when one is given", async () => {
    vi.stubGlobal("fetch", quoteFetch());
    const timeout = vi.spyOn(AbortSignal, "timeout");
    await getResizeQuote("s1", 4096, { account: "acc1", userId: "u1" }, 3000);
    expect(timeout).toHaveBeenCalledTimes(1);
    expect(timeout).toHaveBeenCalledWith(3000);
  });

  it("keeps cp()'s 20 s default when none is given (the Resources pane's quote)", async () => {
    vi.stubGlobal("fetch", quoteFetch());
    const timeout = vi.spyOn(AbortSignal, "timeout");
    await getResizeQuote("s1", 8192, { account: "acc1", userId: "u1" });
    expect(timeout).toHaveBeenCalledWith(20_000);
  });
});
