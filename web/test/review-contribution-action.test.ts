import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));

const session = { accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "member" };
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => session),
  canSeeAdminArea: (role: string) => role === "admin" || role === "staff",
  canOpenAdminShell: (role: string) => role === "admin" || role === "staff" || role === "reviewer",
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

function form(fields: Record<string, string>): FormData {
  const fd = new FormData();
  for (const [k, v] of Object.entries(fields)) fd.set(k, v);
  return fd;
}

describe("reviewContributionAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("lets a reviewer decide", async () => {
    vi.mocked(requireSession).mockResolvedValueOnce({ ...session, role: "reviewer" });
    const r = await reviewContributionAction("", form({ id: "c1", decision: "approve" }));
    expect(adminReviewContribution).toHaveBeenCalledWith(expect.anything(), "c1", true, 0, "");
    expect(r).toBe("Approved and credited");
  });

  it("refuses staff — reading the queue is not deciding on it", async () => {
    vi.mocked(requireSession).mockResolvedValueOnce({ ...session, role: "staff" });
    const r = await reviewContributionAction("", form({ id: "c1", decision: "approve" }));
    expect(adminReviewContribution).not.toHaveBeenCalled();
    expect(r).toBe("Admin only");
  });

  it("refuses a plain user", async () => {
    const r = await reviewContributionAction("", form({ id: "c1", decision: "approve" }));
    expect(adminReviewContribution).not.toHaveBeenCalled();
    expect(r).toBe("Admin only");
  });

  // A reviewer's 403 has two possible causes (their own account's submission,
  // or a role revoked mid-flight) and the action cannot tell them apart, so
  // the message names neither.
  it("does not guess why the API refused a reviewer", async () => {
    vi.mocked(requireSession).mockResolvedValueOnce({ ...session, role: "reviewer" });
    vi.mocked(adminReviewContribution).mockRejectedValueOnce(new ApiError(403, "cannot review your own account's submission"));
    const r = await reviewContributionAction("", form({ id: "c1", decision: "approve" }));
    expect(r).toBe("You can't review this submission");
  });

  it("keeps the old message for an admin's 403", async () => {
    vi.mocked(requireSession).mockResolvedValueOnce({ ...session, role: "admin" });
    vi.mocked(adminReviewContribution).mockRejectedValueOnce(new ApiError(403, "admin only"));
    const r = await reviewContributionAction("", form({ id: "c1", decision: "approve" }));
    expect(r).toBe("Admin only");
  });
});
