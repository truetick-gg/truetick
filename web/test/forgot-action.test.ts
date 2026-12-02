import { describe, it, expect, vi, beforeEach } from "vitest";

// Important-finding regression test: requestReset's anti-enumeration property
// (identical neutral result on EVERY branch — IP-limited, email-limited,
// unknown email, backend error, or real success) was previously only checked
// by reading the source and by UI-component tests that mock the action away
// entirely. This exercises the REAL action across all five branches so a
// future edit that leaks email existence (e.g. an early return with a
// different string, or a re-thrown error) fails a test, not just a code review.

vi.mock("server-only", () => ({}));
const cookieStore = { get: vi.fn(), set: vi.fn(), delete: vi.fn() };
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => cookieStore) }));
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => {
    throw new Error(`redirect:${to}`);
  }),
  notFound: vi.fn(() => {
    throw new Error("notFound");
  }),
}));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));

const api = {
  requestPasswordReset: vi.fn(async () => undefined),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) {
      super(msg);
    }
  },
};
vi.mock("@/lib/api", () => api);
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));

// Controllable limiter: ipBlocked simulates the per-IP `forgot:<ip>` bucket
// being full; emailBlocked simulates the per-email `forgot:email:<addr>`
// bucket being full. The email-key check must come first (more specific
// prefix) since it also starts with "forgot:".
let ipBlocked = false;
let emailBlocked = false;
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn((key: string) => {
    if (key.startsWith("forgot:email:")) return { ok: !emailBlocked, retryAfterMs: 0 };
    if (key.startsWith("forgot:")) return { ok: !ipBlocked, retryAfterMs: 0 };
    return { ok: true, retryAfterMs: 0 };
  }),
  peekRateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));

const NEUTRAL = "If that email exists, we've sent a reset link.";

function forgotForm(email: string) {
  const f = new FormData();
  f.set("email", email);
  return f;
}

describe("requestReset (anti-enumeration)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    ipBlocked = false;
    emailBlocked = false;
    api.requestPasswordReset.mockResolvedValue(undefined);
  });

  it("returns the neutral result when the per-IP limit is exceeded, without calling the backend", async () => {
    ipBlocked = true;
    const { requestReset } = await import("@/app/actions");
    const r = await requestReset(undefined, forgotForm("victim@x.com"));
    expect(r).toBe(NEUTRAL);
    expect(api.requestPasswordReset).not.toHaveBeenCalled();
  });

  it("returns the neutral result when the per-email limit is exceeded (IP ok), without calling the backend", async () => {
    emailBlocked = true;
    const { requestReset } = await import("@/app/actions");
    const r = await requestReset(undefined, forgotForm("victim@x.com"));
    expect(r).toBe(NEUTRAL);
    expect(api.requestPasswordReset).not.toHaveBeenCalled();
  });

  it("returns the neutral result for an unknown email (backend resolves normally — it can't tell either)", async () => {
    api.requestPasswordReset.mockResolvedValue(undefined);
    const { requestReset } = await import("@/app/actions");
    const r = await requestReset(undefined, forgotForm("unknown@x.com"));
    expect(r).toBe(NEUTRAL);
    expect(api.requestPasswordReset).toHaveBeenCalledWith("unknown@x.com");
  });

  it("returns the neutral result even when requestPasswordReset throws (transport/backend error swallowed)", async () => {
    api.requestPasswordReset.mockRejectedValue(new Error("ECONNRESET"));
    const { requestReset } = await import("@/app/actions");
    const r = await requestReset(undefined, forgotForm("victim@x.com"));
    expect(r).toBe(NEUTRAL);
    expect(api.requestPasswordReset).toHaveBeenCalledWith("victim@x.com");
  });

  it("returns the neutral result on the happy path (known email, reset actually queued)", async () => {
    api.requestPasswordReset.mockResolvedValue(undefined);
    const { requestReset } = await import("@/app/actions");
    const r = await requestReset(undefined, forgotForm("victim@x.com"));
    expect(r).toBe(NEUTRAL);
    expect(api.requestPasswordReset).toHaveBeenCalledWith("victim@x.com");
  });

  it("all five branches return the IDENTICAL string constant", async () => {
    const { requestReset } = await import("@/app/actions");

    ipBlocked = true;
    emailBlocked = false;
    const rIp = await requestReset(undefined, forgotForm("victim@x.com"));

    ipBlocked = false;
    emailBlocked = true;
    const rEmail = await requestReset(undefined, forgotForm("victim@x.com"));

    ipBlocked = false;
    emailBlocked = false;
    api.requestPasswordReset.mockResolvedValue(undefined);
    const rUnknown = await requestReset(undefined, forgotForm("unknown@x.com"));

    api.requestPasswordReset.mockRejectedValue(new Error("boom"));
    const rError = await requestReset(undefined, forgotForm("victim@x.com"));

    api.requestPasswordReset.mockResolvedValue(undefined);
    const rHappy = await requestReset(undefined, forgotForm("victim@x.com"));

    expect(new Set([rIp, rEmail, rUnknown, rError, rHappy])).toEqual(new Set([NEUTRAL]));
  });
});
