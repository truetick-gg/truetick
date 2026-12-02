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
  restartServer: vi.fn(),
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

import { restartServerAction } from "@/app/actions";
import { restartServer, getServer, ApiError } from "@/lib/api";

// Task 5 review finding 3: restartServerAction hard-coded "Restart needs a
// running server" for EVERY HTTP 400, ignoring apiMessage(e) — so during a
// node move (RestartServer's cascade maps lifecycle.ErrServerMoving to
// FailedPrecondition/400 with an honest, different message), the client was
// told the server "needs a running server", which is a lie: the server WAS
// running, it's mid-move. startServerAction already has the correct pattern
// (surface apiMessage(e), generic fallback only when the body carries no
// message) — restartServerAction must match it.
describe("restartServerAction", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "running" });
  });

  it("surfaces the control-plane's honest 'moving' message instead of the generic restart text", async () => {
    // internal/lifecycle/controller.go: ErrServerMovingText (updated for
    // ADR-0083 — a rename holds the same latch a move does, so the message
    // now covers both).
    const backendMsg = "this server is being moved or renamed — starting will be available again once that finishes";
    (restartServer as ReturnType<typeof vi.fn>).mockRejectedValue(
      new (ApiError as unknown as new (status: number, m: string) => Error)(400, JSON.stringify({ code: 9, message: backendMsg })),
    );
    const r = await restartServerAction("s1");
    expect(r.error).toBe(backendMsg);
    // The old hardcoded text must NOT be what the caller sees for this case —
    // that was the actual bug (a wrong, misleading message).
    expect(r.error).not.toBe("Restart needs a running server");
  });

  it("still surfaces the real 'not running' message for the state-check 400", async () => {
    // Even the ORIGINAL case this hardcoded text covered must keep working —
    // it should now come from the API's own message, not a copy in web/.
    const backendMsg = "restart needs a running server";
    (restartServer as ReturnType<typeof vi.fn>).mockRejectedValue(
      new (ApiError as unknown as new (status: number, m: string) => Error)(400, JSON.stringify({ code: 9, message: backendMsg })),
    );
    const r = await restartServerAction("s1");
    expect(r.error).toBe(backendMsg);
  });

  it("falls back to a generic message when the 400 body carries no message", async () => {
    (restartServer as ReturnType<typeof vi.fn>).mockRejectedValue(
      new (ApiError as unknown as new (status: number, m: string) => Error)(400, "not json"),
    );
    const r = await restartServerAction("s1");
    expect(r.error).toBeTruthy();
  });

  it("keeps the at-capacity 429 copy", async () => {
    (restartServer as ReturnType<typeof vi.fn>).mockRejectedValue(
      new (ApiError as unknown as new (status: number, m: string) => Error)(429, JSON.stringify({ code: 8, message: "node at capacity" })),
    );
    const r = await restartServerAction("s1");
    expect(r.error).toBe("At capacity — we don't oversell. Try again shortly.");
  });
});
