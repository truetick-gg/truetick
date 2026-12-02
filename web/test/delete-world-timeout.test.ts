import { describe, it, expect, vi, afterEach } from "vitest";
// `lib/api` starts with `import "server-only"`; stub it so the module imports.
vi.mock("server-only", () => ({}));
import { deleteServerWorld, LONG_OP_TIMEOUT_MS } from "@/lib/api";

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

// R-N4 B7 (review, I1): a world deletion snapshots the server's files first,
// and the API answers "still running" only after 100 s. With cp()'s 20 s
// default the panel gave up first and reported a deletion that went on to
// finish as failed.
describe("deleteServerWorld request bound", () => {
  it("waits as long as the other long operations do", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({
      ok: true, status: 200,
      json: async () => ({ worlds: [], activeName: "world", activeMissing: false }),
      text: async () => "",
    }));
    const timeout = vi.spyOn(AbortSignal, "timeout");
    await deleteServerWorld("s1", "smp", { account: "acc1", userId: "u1" });
    expect(timeout).toHaveBeenCalledWith(LONG_OP_TIMEOUT_MS);
    expect(LONG_OP_TIMEOUT_MS).toBeGreaterThan(100_000);
  });
});
