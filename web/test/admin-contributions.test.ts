import { describe, it, expect, vi, beforeEach } from "vitest";

// Same mocking convention as test/admin-promo.test.ts / test/earn.test.ts:
// stub the server-only boundary, the session, the api module, and every
// Next.js primitive actions.ts pulls in transitively.
vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  // Default session is a non-admin "user" — individual tests override via
  // mockResolvedValueOnce, mirroring admin-promo.test.ts's convention.
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "member",
  })),
}));
vi.mock("@/lib/api", () => ({
  adminReviewContribution: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
}));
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

import { reviewContributionAction } from "@/app/actions";
import { adminReviewContribution, ApiError } from "@/lib/api";
import { requireSession } from "@/lib/session";

function fd(fields: Record<string, string>): FormData {
  const f = new FormData();
  for (const [k, v] of Object.entries(fields)) f.set(k, v);
  return f;
}

const adminSession = {
  accountId: "admin-acc", email: "admin@test.com", role: "admin", emailVerified: true,
  sessionEpoch: 0, userId: "u-admin", memberRole: "member",
};

describe("reviewContributionAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("rejects a non-admin session without calling the api (defense in depth: server actions are public POST endpoints)", async () => {
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve" }));
    expect(r).toBe("Admin only");
    expect(adminReviewContribution).not.toHaveBeenCalled();
  });

  it("refuses without an id", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    const r = await reviewContributionAction("", fd({ decision: "approve" }));
    expect(r).toBe("Missing contribution id");
    expect(adminReviewContribution).not.toHaveBeenCalled();
  });

  it("refuses a reject with no reason", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "reject" }));
    expect(r).toBe("Reject needs a reason");
    expect(adminReviewContribution).not.toHaveBeenCalled();
  });

  it("approve happy path: blank amount sends rewardMicros=0 (the API's own 'use the reserved amount' sentinel)", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    (adminReviewContribution as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve" }));
    expect(r).toBe("Approved and credited");
    expect(adminReviewContribution).toHaveBeenCalledWith(
      { account: "admin-acc", userId: "u-admin" }, "c1", true, 0, "",
    );
  });

  it("approve with an explicit dollar amount converts USD to micros", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    (adminReviewContribution as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve", amountUsd: "3.50" }));
    expect(r).toBe("Approved and credited");
    expect(adminReviewContribution).toHaveBeenCalledWith(
      { account: "admin-acc", userId: "u-admin" }, "c1", true, 3_500_000, "",
    );
  });

  // Fix-round-1/5, Important 2: a naive `amountUsdRaw ? Math.round(...) : 0`
  // truthy-checks the STRING, so a literal "0" (non-empty) survived that
  // check, converted to micros 0, and the API read THAT 0 as "pay the full
  // reserved amount" — the opposite of what a reviewer typing "0" meant.
  // These four cases must all be refused locally, before adminReviewContribution
  // is ever called, never silently coerced into the full-payout sentinel.
  it("refuses a literal '0' amount rather than silently paying the full reserved amount", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve", amountUsd: "0" }));
    expect(r).toBe("Enter a valid amount");
    expect(adminReviewContribution).not.toHaveBeenCalled();
  });

  it("refuses a negative amount", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve", amountUsd: "-5" }));
    expect(r).toBe("Enter a valid amount");
    expect(adminReviewContribution).not.toHaveBeenCalled();
  });

  // Number("abc") = NaN; JSON.stringify(NaN) serializes to `null`, which
  // protojson would also read as the unset/zero field — same silent-max-payout
  // hole as the literal "0" case above, one layer downstream.
  it("refuses non-numeric garbage instead of letting it round-trip to the zero sentinel", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve", amountUsd: "abc" }));
    expect(r).toBe("Enter a valid amount");
    expect(adminReviewContribution).not.toHaveBeenCalled();
  });

  // Number("1e400") = Infinity — Number.isFinite is what actually catches
  // this (a truthy-string or even a bare NaN check would both miss it).
  it("refuses a non-finite amount (e.g. 1e400 -> Infinity)", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve", amountUsd: "1e400" }));
    expect(r).toBe("Enter a valid amount");
    expect(adminReviewContribution).not.toHaveBeenCalled();
  });

  it("reject happy path sends the reason and approve=false", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    (adminReviewContribution as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "reject", reason: "Broken link" }));
    expect(r).toBe("Rejected");
    expect(adminReviewContribution).toHaveBeenCalledWith(
      { account: "admin-acc", userId: "u-admin" }, "c1", false, 0, "Broken link",
    );
  });

  it("maps PermissionDenied (403) to an Admin-only message", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    (adminReviewContribution as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(403, "not admin"));
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve" }));
    expect(r).toBe("Admin only");
  });

  it("maps NotFound (404) to a not-found message", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    (adminReviewContribution as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(404, "contribution not found"));
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve" }));
    expect(r).toBe("Contribution not found");
  });

  // grpc-gateway's default HTTP error mapping (runtime.DefaultHTTPErrorHandler,
  // same convention already documented at submitContributionAction/
  // setServerPlanAction elsewhere in this file) sends BOTH InvalidArgument
  // and FailedPrecondition to HTTP 400 — there is no 412 anywhere in this
  // stack. "contribution is not pending" is AdminReviewContribution's
  // FailedPrecondition for an already-reviewed row (internal/api/
  // contribution_admin.go); verified live against that source rather than
  // assumed, since a prior plan draft guessed 412 for this exact case.
  it("maps FailedPrecondition (400, 'already reviewed') to the backend's own message — not a fabricated 412 branch", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    (adminReviewContribution as ReturnType<typeof vi.fn>).mockRejectedValue(
      new ApiError(400, JSON.stringify({ code: 9, message: "contribution is not pending" })),
    );
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve" }));
    expect(r).toBe("contribution is not pending");
  });

  it("maps InvalidArgument (400, reward over the reserved bound) to the backend's own message", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    (adminReviewContribution as ReturnType<typeof vi.fn>).mockRejectedValue(
      new ApiError(400, JSON.stringify({ code: 3, message: "reward must be 0 (meaning the reserved amount) or between 1 and the reserved amount" })),
    );
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve", amountUsd: "999" }));
    expect(r).toBe("reward must be 0 (meaning the reserved amount) or between 1 and the reserved amount");
  });

  it("falls back to a generic message when the 400 body isn't the expected JSON shape", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    (adminReviewContribution as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(400, "not json"));
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve" }));
    expect(r).toBe("Could not review");
  });

  it("falls back to a generic message on an unrecognized failure", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(adminSession);
    (adminReviewContribution as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("boom"));
    const r = await reviewContributionAction("", fd({ id: "c1", decision: "approve" }));
    expect(r).toBe("Could not review");
  });
});
