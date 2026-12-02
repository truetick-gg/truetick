// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach } from "vitest";
import { render } from "@testing-library/react";

// Task 10 honesty defect (sibling of test/profile-page-wallet-denied.test.ts's
// balance fix): profile/page.tsx must classify getDiscordLinkStatus()'s
// failure before handing it to ProfileRail — discordDenied=true ONLY for a
// genuine ApiError(403) (GetDiscordLinkStatus is member-gated; a "limited"
// member, ADR-0077, is refused every time). Any other error must come
// through as discordDenied=false ("unknown"), and discordLinked must be
// `null`, never the old code's fabricated `false` — that told a denied
// caller their Discord was NOT linked, which may be false (rule 5: never
// state a cause, or a state, we haven't established).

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
  getDiscordLinkStatus: vi.fn(),
  listServers: vi.fn(async () => []),
  getWallet: vi.fn(async () => ({ accountId: "acc1", balanceMicros: 0 })),
  getReferralInfo: vi.fn(async () => ({ code: "", invitedCount: 0, earnedMicros: 0 })),
  listAppTokens: vi.fn(async () => []),
};
vi.mock("@/lib/api", () => api);

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "limited@x.com", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "limited",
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

describe("profile/page.tsx classifies getDiscordLinkStatus failures (task 10)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    railProps.length = 0;
  });

  it("a confirmed 403 sets discordDenied=true and discordLinked=null (never a fabricated false)", async () => {
    api.getDiscordLinkStatus.mockRejectedValue(new ApiError(403, "this member has access to specific servers only"));
    const { default: ProfilePage } = await import("@/app/dashboard/profile/page");
    render(await ProfilePage());
    expect(railProps[0].discordLinked).toBeNull();
    expect(railProps[0].discordDenied).toBe(true);
  });

  it("a 408 timeout sets discordDenied=false (unknown, not denied)", async () => {
    api.getDiscordLinkStatus.mockRejectedValue(new ApiError(408, "Request timed out"));
    const { default: ProfilePage } = await import("@/app/dashboard/profile/page");
    render(await ProfilePage());
    expect(railProps[0].discordLinked).toBeNull();
    expect(railProps[0].discordDenied).toBe(false);
  });

  it("a generic connection error sets discordDenied=false", async () => {
    api.getDiscordLinkStatus.mockRejectedValue(new Error("fetch failed"));
    const { default: ProfilePage } = await import("@/app/dashboard/profile/page");
    render(await ProfilePage());
    expect(railProps[0].discordLinked).toBeNull();
    expect(railProps[0].discordDenied).toBe(false);
  });

  it("success carries the real linked state and discordDenied=false", async () => {
    api.getDiscordLinkStatus.mockResolvedValue({ linked: true });
    const { default: ProfilePage } = await import("@/app/dashboard/profile/page");
    render(await ProfilePage());
    expect(railProps[0].discordLinked).toBe(true);
    expect(railProps[0].discordDenied).toBe(false);
  });
});
