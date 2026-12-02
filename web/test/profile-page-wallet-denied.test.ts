// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach } from "vitest";
import { render } from "@testing-library/react";

// Item 2 of the member-gate final fix wave, page-level wiring: profile/page.tsx
// must classify getWallet()'s failure before handing it to ProfileRail —
// balanceDenied=true ONLY for a genuine ApiError(403); a 408 timeout or any
// other error must come through as balanceDenied=false ("unknown"), never
// asserted as a permission denial (rule 5).

vi.mock("server-only", () => ({}));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn(), delete: vi.fn() })) }));
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => { throw new Error(`redirect:${to}`); }),
  notFound: vi.fn(() => { throw new Error("notFound"); }),
}));

class ApiError extends Error {
  constructor(public status: number, msg: string) {
    super(msg);
  }
}

const api = {
  ApiError,
  getDiscordLinkStatus: vi.fn(async () => ({ linked: false })),
  listServers: vi.fn(async () => []),
  getWallet: vi.fn(),
  getReferralInfo: vi.fn(async () => ({ code: "", invitedCount: 0, earnedMicros: 0 })),
  listAppTokens: vi.fn(async () => []),
};
vi.mock("@/lib/api", () => api);

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "owner@x.com", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
}));

// Capture props passed to ProfileRail without rendering the full client tree.
const railProps: any[] = [];
vi.mock("@/components/profile/ProfileRail", () => ({
  ProfileRail: (props: any) => {
    railProps.push(props);
    return null;
  },
}));

describe("profile/page.tsx classifies getWallet failures (final-fix item 2)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    railProps.length = 0;
  });

  it("a confirmed 403 sets balanceDenied=true", async () => {
    api.getWallet.mockRejectedValue(new ApiError(403, "owner only"));
    const { default: ProfilePage } = await import("@/app/dashboard/profile/page");
    render(await ProfilePage());
    expect(railProps[0].balanceMicros).toBeNull();
    expect(railProps[0].balanceDenied).toBe(true);
  });

  it("a 408 timeout sets balanceDenied=false (unknown, not denied)", async () => {
    api.getWallet.mockRejectedValue(new ApiError(408, "Request timed out"));
    const { default: ProfilePage } = await import("@/app/dashboard/profile/page");
    render(await ProfilePage());
    expect(railProps[0].balanceMicros).toBeNull();
    expect(railProps[0].balanceDenied).toBe(false);
  });

  it("a generic connection error sets balanceDenied=false", async () => {
    api.getWallet.mockRejectedValue(new Error("fetch failed"));
    const { default: ProfilePage } = await import("@/app/dashboard/profile/page");
    render(await ProfilePage());
    expect(railProps[0].balanceMicros).toBeNull();
    expect(railProps[0].balanceDenied).toBe(false);
  });

  it("success carries the real balance and balanceDenied=false", async () => {
    api.getWallet.mockResolvedValue({ accountId: "acc1", balanceMicros: 7_000_000 });
    const { default: ProfilePage } = await import("@/app/dashboard/profile/page");
    render(await ProfilePage());
    expect(railProps[0].balanceMicros).toBe(7_000_000);
    expect(railProps[0].balanceDenied).toBe(false);
  });
});
