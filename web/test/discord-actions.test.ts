import { describe, it, expect, vi, beforeEach } from "vitest";

// `@/app/actions` -> `@/lib/api` -> `import "server-only"`, which throws outside
// a server context. Stub it so the action module imports under vitest, then mock
// the boundaries (api/session/ratelimit/clientip/next-cache) the actions call.
vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({ accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1" })),
}));
vi.mock("@/lib/clientip", () => ({ clientIp: vi.fn(async () => "1.2.3.4") }));
vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
  peekRateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));
const api = {
  createDiscordLinkCode: vi.fn(),
  unlinkDiscord: vi.fn(),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) { super(msg); }
  },
};
vi.mock("@/lib/api", () => api);
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));

describe("discord actions", () => {
  beforeEach(() => vi.clearAllMocks());

  it("returns a minted code scoped to the session account", async () => {
    api.createDiscordLinkCode.mockResolvedValue({ code: "ABCD-2345", expiresInSeconds: 600 });
    const { createDiscordLinkCodeAction } = await import("@/app/actions");
    const r = await createDiscordLinkCodeAction();
    expect(r.code).toBe("ABCD-2345");
    expect(r.expiresInSeconds).toBe(600);
    expect(api.createDiscordLinkCode).toHaveBeenCalledWith({ account: "acc1", userId: "u1" });
  });

  it("rate-limits code generation per-IP", async () => {
    const rl = await import("@/lib/ratelimit");
    (rl.rateLimit as ReturnType<typeof vi.fn>).mockReturnValueOnce({ ok: false, retryAfterMs: 1000 });
    const { createDiscordLinkCodeAction } = await import("@/app/actions");
    const r = await createDiscordLinkCodeAction();
    expect(r.error).toMatch(/wait/i);
    expect(api.createDiscordLinkCode).not.toHaveBeenCalled();
  });

  it("returns a friendly error when minting fails", async () => {
    api.createDiscordLinkCode.mockRejectedValue(new Error("boom"));
    const { createDiscordLinkCodeAction } = await import("@/app/actions");
    const r = await createDiscordLinkCodeAction();
    expect(r.error).toMatch(/could not create/i);
  });

  // A "limited" member (ADR-0077) gets a PERMANENT refusal here (the API's
  // requireMemberOf(..., "member") 403s them) — not a transient blip, so the
  // generic "try again shortly" text would be a false promise. The action
  // must surface the API's own message instead, same as the member actions
  // (setMemberServersAction et al. in web/test/member-scope-actions.test.ts).
  it("surfaces the backend's honest refusal text on ApiError instead of a generic retry message", async () => {
    api.createDiscordLinkCode.mockRejectedValue(
      new api.ApiError(403, JSON.stringify({ message: "this member has access to specific servers only" })),
    );
    const { createDiscordLinkCodeAction } = await import("@/app/actions");
    const r = await createDiscordLinkCodeAction();
    expect(r.error).toBe("this member has access to specific servers only");
  });

  it("unlinks the session account and revalidates the profile", async () => {
    api.unlinkDiscord.mockResolvedValue(undefined);
    const cache = await import("next/cache");
    const { unlinkDiscordAction } = await import("@/app/actions");
    const r = await unlinkDiscordAction();
    expect(r.error).toBeUndefined();
    expect(api.unlinkDiscord).toHaveBeenCalledWith({ account: "acc1", userId: "u1" });
    expect(cache.revalidatePath).toHaveBeenCalledWith("/dashboard/profile");
  });

  it("returns a friendly error when unlink fails", async () => {
    api.unlinkDiscord.mockRejectedValue(new Error("boom"));
    const { unlinkDiscordAction } = await import("@/app/actions");
    const r = await unlinkDiscordAction();
    expect(r.error).toMatch(/could not unlink/i);
  });

  it("surfaces the backend's honest refusal text on ApiError instead of a generic retry message", async () => {
    api.unlinkDiscord.mockRejectedValue(
      new api.ApiError(403, JSON.stringify({ message: "this member has access to specific servers only" })),
    );
    const { unlinkDiscordAction } = await import("@/app/actions");
    const r = await unlinkDiscordAction();
    expect(r.error).toBe("this member has access to specific servers only");
  });
});
