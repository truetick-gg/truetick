import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1",
  })),
}));
vi.mock("@/lib/api", () => ({
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
  })),
  resizeServerRam: vi.fn(async () => ({})),
  getResizeQuote: vi.fn(async () => ({
    ramMb: 8192, cpuCores: 1, hourlyMicros: 96000, dailyMicros: 800000,
    prorationMicros: 0, fits: true, allowed: true,
  })),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
}));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { resizeServerAction, getResizeQuoteAction } from "@/app/actions";
import { resizeServerRam, getResizeQuote, getServer, ApiError } from "@/lib/api";
import { requireSession } from "@/lib/session";

describe("resizeServerAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("rejects when caller does not own the server", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc2", email: "b@b.c", role: "user", emailVerified: true,
    });
    const r = await resizeServerAction("s1", 8192);
    expect(r.error).toBeTruthy();
    expect(resizeServerRam).not.toHaveBeenCalled();
  });

  it("calls the API for an owner", async () => {
    const r = await resizeServerAction("s1", 8192);
    expect(r.error).toBeUndefined();
    expect(resizeServerRam).toHaveBeenCalledWith("s1", 8192, { account: "acc1", userId: "u1" }, undefined);
  });

  it("threads expectedProrationMicros through to the API when given", async () => {
    const r = await resizeServerAction("s1", 8192, 200000);
    expect(r.error).toBeUndefined();
    expect(resizeServerRam).toHaveBeenCalledWith("s1", 8192, { account: "acc1", userId: "u1" }, 200000);
  });

  it("surfaces the backend's honest refusal text verbatim", async () => {
    (resizeServerRam as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new (ApiError as any)(400, JSON.stringify({
        message: "insufficient balance: this resize charges $0.20 for the rest of today — top up first",
      })),
    );
    const r = await resizeServerAction("s1", 8192);
    expect(r.error).toBe("insufficient balance: this resize charges $0.20 for the rest of today — top up first");
  });

  it("falls back to a friendly error on network failure", async () => {
    (resizeServerRam as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("network"));
    const r = await resizeServerAction("s1", 8192);
    expect(r.error).toBeTruthy();
  });
});

describe("getResizeQuoteAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("returns the quote for an owner", async () => {
    const r = await getResizeQuoteAction("s1", 8192);
    expect(r.error).toBeUndefined();
    expect(r.quote?.dailyMicros).toBe(800000);
    expect(getResizeQuote).toHaveBeenCalledWith("s1", 8192, { account: "acc1", userId: "u1" });
  });

  it("rejects a non-owner", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc2", email: "b@b.c", role: "user", emailVerified: true,
    });
    const r = await getResizeQuoteAction("s1", 8192);
    expect(r.error).toBeTruthy();
    expect(getResizeQuote).not.toHaveBeenCalled();
  });
});
