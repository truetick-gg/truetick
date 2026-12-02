import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock session — starts as non-owner "member"; individual tests override via mockResolvedValueOnce.
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "member",
  })),
}));

// Mock the api module — factory form (no external variable) so hoisting works.
vi.mock("@/lib/api", () => ({
  createApiKey: vi.fn(),
  revokeApiKey: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
}));

// Stub Next.js server primitives imported transitively by actions.ts.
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

import { createApiKeyAction, revokeApiKeyAction } from "@/app/actions";
import { createApiKey, revokeApiKey } from "@/lib/api";
import { requireSession } from "@/lib/session";

const ownerSession = {
  accountId: "acc-owner", email: "owner@test.com", role: "user", emailVerified: true,
  sessionEpoch: 0, userId: "u-owner", memberRole: "owner",
};

describe("createApiKeyAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("non-owner → {error: 'Owner only'} and createApiKey NOT called", async () => {
    // Default session is memberRole: "member"
    const r = await createApiKeyAction("my key", ["servers:read"]);
    expect(r.error).toBe("Owner only");
    expect(createApiKey).not.toHaveBeenCalled();
  });

  it("owner + empty name → error", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    const r = await createApiKeyAction("", ["servers:read"]);
    expect(r.error).toMatch(/name/i);
    expect(createApiKey).not.toHaveBeenCalled();
  });

  it("owner + no scopes → error", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    const r = await createApiKeyAction("my key", []);
    expect(r.error).toMatch(/scope/i);
    expect(createApiKey).not.toHaveBeenCalled();
  });

  it("owner + invalid scope → error", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    const r = await createApiKeyAction("my key", ["bad:scope"]);
    expect(r.error).toMatch(/scope/i);
    expect(createApiKey).not.toHaveBeenCalled();
  });

  it("owner + valid args → returns secret and calls createApiKey(accountId, name, scopes)", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    (createApiKey as ReturnType<typeof vi.fn>).mockResolvedValue({
      secret: "secret-value-abc",
      key: { id: "k1", name: "my key", prefix: "mk_abc", scopes: ["servers:read"], createdAtUnix: 0, lastUsedAtUnix: 0, revoked: false },
    });
    const r = await createApiKeyAction("my key", ["servers:read"]);
    expect(r.error).toBeUndefined();
    expect(r.secret).toBe("secret-value-abc");
    expect(createApiKey).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-owner" }, "my key", ["servers:read"]);
  });
});

describe("revokeApiKeyAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("non-owner → {error: 'Owner only'} and revokeApiKey NOT called", async () => {
    // Default session is memberRole: "member"
    const r = await revokeApiKeyAction("key-id-1");
    expect(r.error).toBe("Owner only");
    expect(revokeApiKey).not.toHaveBeenCalled();
  });

  it("owner + valid id → calls revokeApiKey and returns {}", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(ownerSession);
    (revokeApiKey as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await revokeApiKeyAction("key-id-1");
    expect(r.error).toBeUndefined();
    expect(revokeApiKey).toHaveBeenCalledWith({ account: "acc-owner", userId: "u-owner" }, "key-id-1");
  });
});
