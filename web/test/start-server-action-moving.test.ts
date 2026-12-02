import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
}));

// Mock the api module — factory form (no external variable) so hoisting works.
vi.mock("@/lib/api", () => ({
  startServer: vi.fn(),
  getServer: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
}));

vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn(), delete: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
  peekRateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));
vi.mock("@/lib/analytics", () => ({ trackServerEvent: vi.fn() }));
vi.mock("@/lib/paddle", () => ({ isPaddleConfigured: vi.fn(() => false) }));
vi.mock("@/lib/motd", () => ({ validateMotd: vi.fn(() => null) }));
vi.mock("@/lib/hostname", () => ({ parseLabel: vi.fn((s: string) => s), serverHostname: vi.fn((l: string) => l) }));

import { startServerAction } from "@/app/actions";
import { startServer, getServer, ApiError } from "@/lib/api";

// The control-plane maps lifecycle.ErrServerMoving to FailedPrecondition
// (grpc-gateway HTTP 400) with an honest, ETA-free message — the single
// source of truth is the Go constant lifecycle.ErrServerMovingText
// (internal/lifecycle/controller.go); this file cannot import that constant
// across the language boundary, so BACKEND_MOVING_MESSAGE below is a
// hand-copied mirror of it. Keep the two in sync by hand if either changes —
// there is no automated cross-language check for this (task 5 review finding
// 7/8: a Go-side text change can't turn THIS specific test red, because it
// mocks the API boundary; what this test DOES catch is a regression in
// startServerAction's OWN plumbing — e.g. reverting to a hardcoded fallback
// the way restartServerAction did (task 5 review finding 3, see
// restart-server-action.test.ts) would turn this red).
//
// ADR-0083: a rename holds the same latch a move does, so the Go text now
// says "moved or renamed" rather than naming only a move.
const BACKEND_MOVING_MESSAGE =
  "this server is being moved or renamed — starting will be available again once that finishes";

describe("startServerAction — moving deny reason", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "hibernated" });
  });

  it("surfaces the control-plane's honest 'moving' message with no invented ETA", async () => {
    (startServer as ReturnType<typeof vi.fn>).mockRejectedValue(
      new (ApiError as unknown as new (status: number, m: string) => Error)(400, JSON.stringify({ code: 9, message: BACKEND_MOVING_MESSAGE })),
    );
    const r = await startServerAction("s1");
    expect(r.error).toBe(BACKEND_MOVING_MESSAGE);
    assertNoInventedETA(r.error);
  });

  it("does not fall back to a generic message when the API returns a real one", async () => {
    // The specific bug class this test exists for: startServerAction must
    // forward the API's own text, not swallow it into a fixed fallback (the
    // restartServerAction bug — finding 3 — was exactly this).
    (startServer as ReturnType<typeof vi.fn>).mockRejectedValue(
      new (ApiError as unknown as new (status: number, m: string) => Error)(400, JSON.stringify({ code: 9, message: BACKEND_MOVING_MESSAGE })),
    );
    const r = await startServerAction("s1");
    expect(r.error).not.toBe("Could not start. Try again in a moment.");
  });
});

// assertNoInventedETA mirrors internal/api/admin_ops_freeze_test.go's Go-side
// helper of the same name and the same fix (task 5 review finding 4): the
// ORIGINAL check here (/\d/.test(...)) only caught a NUMERIC ETA and let the
// word-based "a few minutes" sail straight through — catch actual time-unit
// words too, not just optimistic-but-unquantified words like "shortly".
function assertNoInventedETA(msg: string | undefined) {
  const text = msg ?? "";
  expect(/\d/.test(text)).toBe(false);
  const lower = text.toLowerCase();
  for (const unit of ["minute", "hour", "second", "day", "week"]) {
    expect(lower.includes(unit)).toBe(false);
  }
}
