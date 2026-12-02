import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));
vi.mock("@/lib/api", () => {
  class ApiError extends Error {
    constructor(public status: number, msg: string) { super(msg); }
  }
  return { ApiError, getServer: vi.fn() };
});

import { ApiError } from "@/lib/api";
import {
  getServerForView, STALE_WINDOW_MS, STALE_CAPACITY, __resetServerViewCacheForTests,
} from "@/lib/serverViewCache";

const alice = { account: "acc-a", userId: "u-alice" };
const bob = { account: "acc-a", userId: "u-bob" };
const other = { account: "acc-b", userId: "u-alice" };
const srv = (v: string) => ({ id: "smp", hostname: "smp", state: v }) as any;

let t = 1_000_000;
const now = () => t;
const ok = (v: string) => vi.fn(async () => srv(v));
const fail = (e: unknown) => vi.fn(async () => { throw e; });

beforeEach(() => { __resetServerViewCacheForTests(); t = 1_000_000; });

describe("getServerForView", () => {
  it("returns a fresh read without staleSince", async () => {
    expect(await getServerForView("smp", alice, ok("running"), now)).toEqual({ server: srv("running") });
  });

  it.each([
    ["a 500", new ApiError(500, "internal")],
    ["a 503", new ApiError(503, "unavailable")],
    ["a timeout (408)", new ApiError(408, "timed out")],
    ["a network failure", new TypeError("fetch failed")],
  ])("serves the last good read on %s within the window", async (_label, err) => {
    await getServerForView("smp", alice, ok("running"), now);
    t += 30_000;
    const r = await getServerForView("smp", alice, fail(err), now);
    expect(r).toEqual({ server: srv("running"), staleSince: 1_000_000 });
  });

  it("rethrows a transient failure when nothing was cached (first visit)", async () => {
    const err = new ApiError(503, "unavailable");
    await expect(getServerForView("smp", alice, fail(err), now)).rejects.toBe(err);
  });

  it("rethrows a 404 even when a fresh entry exists", async () => {
    await getServerForView("smp", alice, ok("running"), now);
    const err = new ApiError(404, "not found");
    await expect(getServerForView("smp", alice, fail(err), now)).rejects.toBe(err);
  });

  it("a 404 drops the entry, so a later 5xx rethrows", async () => {
    await getServerForView("smp", alice, ok("running"), now);
    const notFound = new ApiError(404, "x");
    await expect(getServerForView("smp", alice, fail(notFound), now)).rejects.toBe(notFound);
    const unavailable = new ApiError(503, "x");
    await expect(getServerForView("smp", alice, fail(unavailable), now)).rejects.toBe(unavailable);
  });

  it("rethrows a 403", async () => {
    await getServerForView("smp", alice, ok("running"), now);
    const err = new ApiError(403, "forbidden");
    await expect(getServerForView("smp", alice, fail(err), now)).rejects.toBe(err);
  });

  it("rethrows a 429", async () => {
    await getServerForView("smp", alice, ok("running"), now);
    const err = new ApiError(429, "slow down");
    await expect(getServerForView("smp", alice, fail(err), now)).rejects.toBe(err);
  });

  it("rethrows after 60 s and drops the entry", async () => {
    await getServerForView("smp", alice, ok("running"), now);
    t += STALE_WINDOW_MS + 1;
    const err = new ApiError(503, "unavailable");
    await expect(getServerForView("smp", alice, fail(err), now)).rejects.toBe(err);
    t -= STALE_WINDOW_MS; // even back inside the old window, the dropped entry is gone
    await expect(getServerForView("smp", alice, fail(err), now)).rejects.toBe(err);
  });

  it("serves exactly at the 60 s edge", async () => {
    await getServerForView("smp", alice, ok("running"), now);
    t += STALE_WINDOW_MS;
    const r = await getServerForView("smp", alice, fail(new ApiError(503, "x")), now);
    expect(r.staleSince).toBe(1_000_000);
  });

  it("misses for another user", async () => {
    await getServerForView("smp", alice, ok("running"), now);
    const err = new ApiError(503, "unavailable");
    await expect(getServerForView("smp", bob, fail(err), now)).rejects.toBe(err);
  });

  it("misses for another account", async () => {
    await getServerForView("smp", alice, ok("running"), now);
    const err = new ApiError(503, "unavailable");
    await expect(getServerForView("smp", other, fail(err), now)).rejects.toBe(err);
  });

  it("a later success refreshes the entry", async () => {
    await getServerForView("smp", alice, ok("starting"), now);
    t += 10_000;
    await getServerForView("smp", alice, ok("running"), now);
    t += 10_000;
    const r = await getServerForView("smp", alice, fail(new ApiError(502, "x")), now);
    expect(r).toEqual({ server: srv("running"), staleSince: 1_010_000 });
  });

  it(`evicts the oldest entry past ${STALE_CAPACITY}`, async () => {
    for (let i = 0; i <= STALE_CAPACITY; i++) {
      await getServerForView(`s${i}`, alice, ok(`v${i}`), now);
    }
    const err = new ApiError(503, "unavailable");
    await expect(getServerForView("s0", alice, fail(err), now)).rejects.toBe(err);
    const newest = await getServerForView(`s${STALE_CAPACITY}`, alice, fail(err), now);
    expect(newest.server).toEqual(srv(`v${STALE_CAPACITY}`));
  });
});
