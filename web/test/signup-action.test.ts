import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock the session module — setSession() below writes a cookie via
// createSession, which needs a real-ish SESSION_SECRET; stub createSession
// so we don't need env plumbing for this action-focused test.
vi.mock("@/lib/session", () => ({
  createSession: vi.fn(() => "cookie-value"),
  COOKIE: "session",
  SESSION_TTL_MS: 1000 * 60 * 60,
  requireSession: vi.fn(),
  readSession: vi.fn(),
}));

// Mock the api module — factory form so hoisting works. Built via vi.hoisted
// so `api` is initialized during the hoisting phase itself (same phase
// vi.mock factories run in): this file has a STATIC top-level `import {
// signup } from "@/app/actions"` below, which forces the "@/lib/api" mock
// factory to run before this module's own top-level statements execute — a
// plain `const api = {...}` here would hit the TDZ (ReferenceError: Cannot
// access 'api' before initialization). Dynamic-import-per-test files (e.g.
// create-server-action.test.ts) don't have this problem and can use a plain
// const; this file keeps the static import other tests already relied on.
const api = vi.hoisted(() => ({
  login: vi.fn(),
  signup: vi.fn(async () => ({ accountId: "acc1", role: "user", emailVerified: false, userId: "u1" })),
  getUserSecurity: vi.fn(async () => ({ sessionEpoch: 0 })),
  // FIX 1 (free-funnel review): signup() resolves the free region server-side
  // via getFreeAvailability(), then joins via joinFreeWaitlist — both mocked
  // here so the auto-join tests below can assert on them directly.
  getFreeAvailability: vi.fn(async () => ({ regions: [{ region: "eu", freeSlotsTotal: 2, freeSlotsOpen: 0 }] })),
  joinFreeWaitlist: vi.fn(async () => undefined),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
}));
vi.mock("@/lib/api", () => api);

// Track trackServerEvent calls — this is the assertion target.
vi.mock("@/lib/analytics", () => ({ trackServerEvent: vi.fn() }));

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn(), delete: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
  peekRateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));

import { signup } from "@/app/actions";
import { trackServerEvent } from "@/lib/analytics";
import { redirect } from "next/navigation";
import { EMAIL_TAKEN, INVALID_EMAIL, PASSWORD_TOO_SHORT } from "@/lib/auth-errors";

function makeForm(fields: Record<string, string>): FormData {
  const fd = new FormData();
  for (const [k, v] of Object.entries(fields)) fd.append(k, v);
  return fd;
}

describe("signup() — free-intent tracking (Task A4)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("always tracks the base 'signup' event", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123" }));
    expect(trackServerEvent).toHaveBeenCalledWith("signup");
  });

  it("intent=free also tracks signup-from-free", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123", intent: "free" }));
    expect(trackServerEvent).toHaveBeenCalledWith("signup-from-free");
  });

  it("no intent field does NOT track signup-from-free", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123" }));
    expect(trackServerEvent).not.toHaveBeenCalledWith("signup-from-free");
  });

  it("an unrelated intent value does NOT track signup-from-free", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123", intent: "waitlist" }));
    expect(trackServerEvent).not.toHaveBeenCalledWith("signup-from-free");
  });
});

// FIX 1 (free-funnel review): /free's "Join the waitlist" CTA links to
// /signup?intent=free&waitlist=1 — previously waitlist=1 was read nowhere, so
// the visitor signed up onto NO waitlist despite the page's "we'll email you
// the moment a slot opens" promise. signup() must now actually enroll them.
describe("signup() — free waitlist auto-join (FIX 1)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    api.getFreeAvailability.mockResolvedValue({ regions: [{ region: "eu", freeSlotsTotal: 2, freeSlotsOpen: 0 }] });
    api.joinFreeWaitlist.mockResolvedValue(undefined);
  });

  it("intent=free & waitlist=1 -> joins the free waitlist for the resolved region and redirects to the create-server page", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123", intent: "free", waitlist: "1" }));
    expect(api.joinFreeWaitlist).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "eu");
    expect(redirect).toHaveBeenCalledWith("/dashboard/servers/new");
  });

  it("picks the region reporting real free capacity (freeSlotsTotal > 0), not just the first region in the list", async () => {
    api.getFreeAvailability.mockResolvedValue({
      regions: [
        { region: "na", freeSlotsTotal: 0, freeSlotsOpen: 0 },
        { region: "eu", freeSlotsTotal: 3, freeSlotsOpen: 1 },
      ],
    });
    await signup("", makeForm({ email: "a@b.c", password: "password123", intent: "free", waitlist: "1" }));
    expect(api.joinFreeWaitlist).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "eu");
  });

  it("falls back to eu when no region reports free capacity", async () => {
    api.getFreeAvailability.mockResolvedValue({ regions: [{ region: "na", freeSlotsTotal: 0, freeSlotsOpen: 0 }] });
    await signup("", makeForm({ email: "a@b.c", password: "password123", intent: "free", waitlist: "1" }));
    expect(api.joinFreeWaitlist).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "eu");
  });

  // UI/UX wave 1 (D): the free intent used to be dropped here — a /free
  // visitor landed on /dashboard and then on a create form defaulting to
  // Metered. It now opens the create form with Free already picked.
  it("intent=free without waitlist=1 does NOT join and opens the create form on the Free plan", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123", intent: "free" }));
    expect(api.joinFreeWaitlist).not.toHaveBeenCalled();
    expect(redirect).toHaveBeenCalledWith("/dashboard/servers/new?plan=free");
  });

  it("waitlist=1 without intent=free does NOT join (waitlist is only meaningful for the free funnel)", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123", waitlist: "1" }));
    expect(api.joinFreeWaitlist).not.toHaveBeenCalled();
    expect(redirect).toHaveBeenCalledWith("/dashboard");
  });

  it("a join failure does NOT break the signup — still redirects to the create-server page", async () => {
    api.joinFreeWaitlist.mockRejectedValueOnce(new Error("boom"));
    const spy = vi.spyOn(console, "error").mockImplementation(() => {});
    await signup("", makeForm({ email: "a@b.c", password: "password123", intent: "free", waitlist: "1" }));
    expect(redirect).toHaveBeenCalledWith("/dashboard/servers/new");
    spy.mockRestore();
  });
});

// Final-fix item 8: same guard as login() — an empty userId from the API
// must never be baked into a cookie, since session-edge.ts's
// decodeSessionPayload rejects u === "" and the user would just bounce back
// to /login with no error shown.
describe("signup() refuses to mint an unusable cookie (final-fix item 8)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("returns an error and never redirects to /dashboard when the API returns no user id", async () => {
    api.signup.mockResolvedValue({ accountId: "acc1", role: "user", emailVerified: false, userId: "" });
    const spy = vi.spyOn(console, "error").mockImplementation(() => {});
    const r = await signup("", makeForm({ email: "a@b.c", password: "password123" }));
    expect(typeof r).toBe("string");
    expect(redirect).not.toHaveBeenCalled();
    spy.mockRestore();
  });
});

// UI/UX wave 1 (C, D): truthful 400s, and a deep link that survives signup.
describe("signup() — errors and next", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    api.signup.mockResolvedValue({ accountId: "acc1", role: "user", emailVerified: false, userId: "u1" } as never);
  });

  it("an invalid email is reported as that, not as a short password", async () => {
    api.signup.mockRejectedValueOnce(new api.ApiError(400, '{"code":3,"message":"invalid email address"}'));
    expect(await signup("", makeForm({ email: "nope", password: "password123" }))).toBe(INVALID_EMAIL);
  });

  it("a short password is still reported as a short password", async () => {
    api.signup.mockRejectedValueOnce(new api.ApiError(400, '{"code":3,"message":"password must be at least 8 characters"}'));
    expect(await signup("", makeForm({ email: "a@b.c", password: "short" }))).toBe(PASSWORD_TOO_SHORT);
  });

  it("an already-registered email returns the string the form attaches links to", async () => {
    api.signup.mockRejectedValueOnce(new api.ApiError(409, "exists"));
    expect(await signup("", makeForm({ email: "a@b.c", password: "password123" }))).toBe(EMAIL_TAKEN);
  });

  it("redirects to a safe next after signup", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123", next: "/dashboard/servers/new?modpack=atm10" }));
    expect(redirect).toHaveBeenCalledWith("/dashboard/servers/new?modpack=atm10");
  });

  it("ignores an unsafe next", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123", next: "https://evil.example/x" }));
    expect(redirect).toHaveBeenCalledWith("/dashboard");
  });
});

describe("signup() — utm attribution (2026-10-10)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("forwards the form's utm fields to the API", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123", utm_source: "google", utm_medium: "cpc", utm_campaign: "test-2026-10" }));
    expect(api.signup).toHaveBeenCalledWith("a@b.c", "password123", undefined, undefined, { source: "google", medium: "cpc", campaign: "test-2026-10" });
  });

  it("an oversized value is sent empty, not cut into a valid one", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123", utm_source: "x".repeat(300), utm_campaign: "launch" }));
    expect(api.signup).toHaveBeenCalledWith("a@b.c", "password123", undefined, undefined, { source: "", medium: "", campaign: "launch" });
  });

  it("no utm fields forward as empty strings (the API stores nothing)", async () => {
    await signup("", makeForm({ email: "a@b.c", password: "password123" }));
    expect(api.signup).toHaveBeenCalledWith("a@b.c", "password123", undefined, undefined, { source: "", medium: "", campaign: "" });
  });
});
