import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  readSession: vi.fn(() => null),
}));
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
  peekRateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));
const api = {
  submitSupportRequest: vi.fn(),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) { super(msg); }
  },
};
vi.mock("@/lib/api", () => api);
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({
  cookies: vi.fn(async () => ({ get: () => undefined, delete: () => {} })),
  headers: vi.fn(async () => new Headers()),
}));

function form(fields: Record<string, string>): FormData {
  const f = new FormData();
  for (const [k, v] of Object.entries(fields)) f.set(k, v);
  return f;
}

describe("submitSupport", () => {
  beforeEach(() => vi.clearAllMocks());

  it("relays a valid anonymous message with the client IP and empty account", async () => {
    api.submitSupportRequest.mockResolvedValue(undefined);
    const { submitSupport } = await import("@/app/actions");
    const r = await submitSupport(form({ email: "u@e.com", message: "hi", page: "/pricing" }));
    expect(r.ok).toBe(true);
    expect(api.submitSupportRequest).toHaveBeenCalledWith({
      email: "u@e.com", message: "hi", page: "/pricing", accountId: "", clientIp: "1.2.3.4",
    }, ""); // anonymous — no session, so no acting user either
  });

  it("attaches the session account when logged in", async () => {
    const session = await import("@/lib/session");
    (session.readSession as ReturnType<typeof vi.fn>).mockReturnValue({ accountId: "acc1", email: "a@b.c", userId: "u1" });
    api.submitSupportRequest.mockResolvedValue(undefined);
    const { submitSupport } = await import("@/app/actions");
    await submitSupport(form({ email: "a@b.c", message: "help", page: "/dashboard" }));
    expect(api.submitSupportRequest).toHaveBeenCalledWith(
      expect.objectContaining({ accountId: "acc1" }),
      "u1", // the acting user, not left optional/omitted
    );
  });

  it("silently drops honeypot submissions without calling the API", async () => {
    const { submitSupport } = await import("@/app/actions");
    const r = await submitSupport(form({ email: "u@e.com", message: "hi", website: "spam.example" }));
    expect(r.ok).toBe(true); // pretend success — bots learn nothing
    expect(api.submitSupportRequest).not.toHaveBeenCalled();
  });

  it("rejects malformed email and empty message client-side", async () => {
    const { submitSupport } = await import("@/app/actions");
    expect((await submitSupport(form({ email: "nope", message: "hi" }))).error).toMatch(/email/i);
    expect((await submitSupport(form({ email: "u@e.com", message: "  " }))).error).toMatch(/message/i);
    expect(api.submitSupportRequest).not.toHaveBeenCalled();
  });

  it("rate-limits per IP before calling the API", async () => {
    const rl = await import("@/lib/ratelimit");
    (rl.rateLimit as ReturnType<typeof vi.fn>).mockReturnValueOnce({ ok: false, retryAfterMs: 1000 });
    const { submitSupport } = await import("@/app/actions");
    const r = await submitSupport(form({ email: "u@e.com", message: "hi" }));
    expect(r.error).toMatch(/too many/i);
    expect(api.submitSupportRequest).not.toHaveBeenCalled();
  });

  it("maps FailedPrecondition to the Discord fallback copy", async () => {
    api.submitSupportRequest.mockRejectedValue(new api.ApiError(400, '{"message":"email channel is not configured"}'));
    const { submitSupport } = await import("@/app/actions");
    const r = await submitSupport(form({ email: "u@e.com", message: "hi" }));
    expect(r.error).toMatch(/discord/i);
  });

  it("maps 429 and unknown failures to friendly errors", async () => {
    api.submitSupportRequest.mockRejectedValue(new api.ApiError(429, "rate"));
    const { submitSupport } = await import("@/app/actions");
    expect((await submitSupport(form({ email: "u@e.com", message: "hi" }))).error).toMatch(/too many/i);
    api.submitSupportRequest.mockRejectedValue(new Error("boom"));
    expect((await submitSupport(form({ email: "u@e.com", message: "hi" }))).error).toMatch(/could not send/i);
  });
});
