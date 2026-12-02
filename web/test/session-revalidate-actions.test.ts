import { describe, it, expect, vi, beforeEach } from "vitest";
import type { getUserSecurity } from "@/lib/api";

// M-5: state-changing server actions must revalidate the session epoch, so a
// stolen/old cookie can't keep operating a victim's server after a password
// change. We exercise a representative mutation (startServerAction) end-to-end
// with the REAL requireSession and a mocked security probe.

vi.mock("server-only", () => ({}));

const cookieStore = { get: vi.fn(), delete: vi.fn(), set: vi.fn() };
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => cookieStore) }));

const RedirectError = class extends Error {};
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => {
    throw new RedirectError(`redirect:${to}`);
  }),
  notFound: vi.fn(() => {
    throw new Error("notFound");
  }),
}));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));

const api = {
  // Typed against the real signature so a mock literal missing memberRole
  // (a required key, string | undefined) is a compile error — see
  // session-revalidate.test.ts for the full rationale.
  getUserSecurity: vi.fn<typeof getUserSecurity>(),
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
  })),
  startServer: vi.fn(async () => ({})),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) {
      super(msg);
    }
  },
};
vi.mock("@/lib/api", () => api);

async function setCookie(epoch: number) {
  const { createSession } = await import("@/lib/session");
  cookieStore.get.mockReturnValue({ value: createSession("acc1", "a@x.com", "user", true, epoch, "u1") });
}

describe("server mutations revalidate the session (M-5)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("blocks a state-changing action when the cookie's epoch is stale", async () => {
    await setCookie(100);
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 101, memberRole: "member" }); // pw changed elsewhere
    const { startServerAction } = await import("@/app/actions");
    await expect(startServerAction("s1")).rejects.toThrow(/redirect:\/login/);
    expect(api.startServer).not.toHaveBeenCalled();
    expect(cookieStore.delete).toHaveBeenCalled();
  });

  it("allows the action when the epoch still matches", async () => {
    await setCookie(100);
    api.getUserSecurity.mockResolvedValue({ role: "user", sessionEpoch: 100, memberRole: "member" });
    const { startServerAction } = await import("@/app/actions");
    const r = await startServerAction("s1");
    expect(r.error).toBeUndefined();
    expect(api.startServer).toHaveBeenCalled();
  });
});
