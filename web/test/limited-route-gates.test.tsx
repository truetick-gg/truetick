import { describe, it, expect, vi, beforeEach } from "vitest";

// Final fix wave, I2 + I3. Task 10 removed every LINK a "limited" member could
// use to reach a page their role is refused on — but two routes stayed open to
// a typed URL or an old bookmark, and neither failed honestly:
//
//   I2  /dashboard/servers/new rendered the whole create cockpit. Its
//       getAccountLimits call 403s for this role and the .catch substituted an
//       INVENTED 16384 MB ceiling, which drives the form's RAM picker
//       (ramOptions(maxRamMb ?? RAM_MAX)) — a fabricated number on screen,
//       behind a button CreateServer refuses anyway.
//   I3  /dashboard/earn caught only 404; the 403 this role actually gets was
//       rethrown into the error boundary.
//
// Both must answer notFound(), the idiom the four owner-only pages already use.
vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({
  notFound: vi.fn(() => { throw new Error("NEXT_NOT_FOUND"); }),
}));

const h = vi.hoisted(() => {
  class FakeApiError extends Error {
    status: number;
    constructor(status: number, m: string) { super(m); this.status = status; }
  }
  return {
    FakeApiError,
    session: {
      accountId: "acc1", email: "helper@x.y", role: "user", emailVerified: true,
      sessionEpoch: 0, userId: "u1", memberRole: "limited",
    },
  };
});

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => h.session),
  forceLogout: vi.fn(() => { throw new Error("FORCE_LOGOUT"); }),
}));
vi.mock("@/lib/caller", () => ({ callerOf: () => ({ accountId: "acc1", userId: "u1" }) }));
vi.mock("@/app/actions", () => ({
  createServerAction: vi.fn(), joinFreeWaitlistAction: vi.fn(), waitlistStatusAction: vi.fn(),
  submitContributionAction: vi.fn(),
}));
vi.mock("@/lib/api", () => ({
  ApiError: h.FakeApiError,
  getCapacity: vi.fn(async () => ({ maxServersPerAccount: 5, regions: [] })),
  listServers: vi.fn(async () => []),
  getRegions: vi.fn(async () => []),
  getMinecraftVersions: vi.fn(async () => ({ versions: ["1.21.1"], latest: "1.21.1" })),
  getAccountLimits: vi.fn(async () => { throw new h.FakeApiError(403, "permission denied"); }),
  getFreeUsage: vi.fn(async () => null),
  getEarnStatus: vi.fn(async () => { throw new h.FakeApiError(403, "permission denied"); }),
  listContributions: vi.fn(async () => []),
}));

import { notFound } from "next/navigation";
import { requireSession } from "@/lib/session";
import { getAccountLimits, getEarnStatus } from "@/lib/api";

// Earn and referral rewards ended on 2026-11-05 (lib/pricing UNPAID_CREDIT_ENDED).
// These tests cover those paths, which stay in place: run them with the switch
// off. The ended state is test/unpaid-credit-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), UNPAID_CREDIT_ENDED: false }));

beforeEach(() => {
  vi.clearAllMocks();
  h.session.memberRole = "limited";
});

describe("/dashboard/servers/new — closed to a limited member (I2)", () => {
  it("404s instead of rendering the cockpit, and never invents a RAM ceiling", async () => {
    const NewServer = (await import("@/app/dashboard/servers/new/page")).default;
    await expect(NewServer({ searchParams: Promise.resolve({}) })).rejects.toThrow("NEXT_NOT_FOUND");
    expect(notFound).toHaveBeenCalled();
    // The gate runs BEFORE the fetches: getAccountLimits is never called, so
    // the 16384 fallback behind its .catch can never reach the RAM picker.
    expect(getAccountLimits).not.toHaveBeenCalled();
  });

  it("leaves the page open for a plain member", async () => {
    h.session.memberRole = "member";
    (getAccountLimits as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      maxRamMb: 8192, maxServers: 5, discountBps: 0,
    });
    const NewServer = (await import("@/app/dashboard/servers/new/page")).default;
    await NewServer({ searchParams: Promise.resolve({}) });
    expect(notFound).not.toHaveBeenCalled();
    expect(requireSession).toHaveBeenCalled();
    expect(getAccountLimits).toHaveBeenCalled();
  });
});

describe("/dashboard/earn — 403 is notFound, not an error boundary (I3)", () => {
  it("404s a limited member who reaches the URL directly", async () => {
    const EarnPage = (await import("@/app/dashboard/earn/page")).default;
    await expect(EarnPage()).rejects.toThrow("NEXT_NOT_FOUND");
    expect(notFound).toHaveBeenCalled();
  });

  it("still logs out on 404 (no membership at all) rather than 404ing the page", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new h.FakeApiError(404, "account not found"));
    const EarnPage = (await import("@/app/dashboard/earn/page")).default;
    await expect(EarnPage()).rejects.toThrow("FORCE_LOGOUT");
    expect(notFound).not.toHaveBeenCalled();
  });

  it("still rethrows anything that is neither 403 nor 404", async () => {
    (getEarnStatus as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new h.FakeApiError(500, "boom"));
    const EarnPage = (await import("@/app/dashboard/earn/page")).default;
    await expect(EarnPage()).rejects.toThrow("boom");
    expect(notFound).not.toHaveBeenCalled();
  });
});
