import { describe, it, expect, vi } from "vitest";
import { verifyBannerNeeded } from "@/lib/verifyBanner";

// UI/UX audit 2026-09-23, item F: the cookie carries emailVerified from login
// time, so someone who clicked the verify link on their phone kept seeing
// "Verify your email" on their desktop until the cookie expired. When the
// cookie says unverified, the live flag from UserSecurity decides.
const s = (emailVerified: boolean) => ({ userId: "u1", accountId: "acc1", emailVerified });

describe("verifyBannerNeeded", () => {
  it("never asks the API when the cookie already says verified", async () => {
    const probe = vi.fn();
    expect(await verifyBannerNeeded(s(true), probe)).toBe(false);
    expect(probe).not.toHaveBeenCalled();
  });

  it("hides the banner when the API says the user has verified since login", async () => {
    const probe = vi.fn(async () => ({ emailVerified: true }));
    expect(await verifyBannerNeeded(s(false), probe)).toBe(false);
    expect(probe).toHaveBeenCalledWith("u1", "acc1");
  });

  it("keeps the banner when the API says still unverified", async () => {
    expect(await verifyBannerNeeded(s(false), async () => ({ emailVerified: false }))).toBe(true);
  });

  it("keeps the banner when an older API doesn't report the field", async () => {
    expect(await verifyBannerNeeded(s(false), async () => ({}))).toBe(true);
  });

  it("keeps the banner when the API can't be read (never hides it on a guess)", async () => {
    expect(await verifyBannerNeeded(s(false), async () => { throw new Error("down"); })).toBe(true);
  });
});
