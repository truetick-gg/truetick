import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock session — starts as non-admin "user"; individual tests override via mockResolvedValueOnce.
// canSeeAdminArea is re-implemented rather than imported from the real module (the
// action is read-only and gated on it, per admin/servers/[id]'s AdminLogTail — see
// the comment on adminServerLogsAction) so this test proves the action calls the
// predicate by NAME, catching a future re-inlining of `s.role !== "admin"` here.
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({ accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "member" })),
  canSeeAdminArea: (role: string) => role === "admin" || role === "staff",
}));

// Mock the api module — factory form (no external variable) so hoisting works.
vi.mock("@/lib/api", () => ({
  adminGetServerLogs: vi.fn(),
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

import { adminServerLogsAction } from "@/app/actions";
import { adminGetServerLogs } from "@/lib/api";
import { requireSession } from "@/lib/session";

describe("adminServerLogsAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("rejects non-admin", async () => {
    // Default session mock already returns role: "user"
    const r = await adminServerLogsAction("srv1", "");
    expect(r).toEqual({ error: "Not allowed" });
    expect(adminGetServerLogs).not.toHaveBeenCalled();
  });

  it("degrades to error on a transient backend failure instead of throwing", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "admin-acc", email: "admin@test.com", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-admin", memberRole: "member",
    });
    (adminGetServerLogs as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("boom"));
    const r = await adminServerLogsAction("srv1", "cursor1");
    expect(r).toEqual({ error: "Could not load logs" });
  });

  it("admin returns logs from adminGetServerLogs scoped to the admin's own session account", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "admin-acc", email: "admin@test.com", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "u-admin", memberRole: "member",
    });
    (adminGetServerLogs as ReturnType<typeof vi.fn>).mockResolvedValue({ lines: ["hello"], cursor: "c2", containerMissing: false });
    const r = await adminServerLogsAction("srv1", "cursor1");
    expect(r).toEqual({ lines: ["hello"], cursor: "c2", containerMissing: false });
    expect(adminGetServerLogs).toHaveBeenCalledWith("srv1", "cursor1", { account: "admin-acc", userId: "u-admin" });
  });

  // Read-only action, backend gated on requireStaff (AdminGetServerLogs) — staff
  // must reach it, or admin/servers/[id]'s AdminLogTail (rendered for staff by
  // design) polls forever with no signal. This is the assertion that would have
  // caught Important-1 from the whole-branch review.
  it("staff returns logs from adminGetServerLogs scoped to staff's own session account", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "staff-acc", email: "staff@test.com", role: "staff", emailVerified: true, sessionEpoch: 0, userId: "u-staff", memberRole: "member",
    });
    (adminGetServerLogs as ReturnType<typeof vi.fn>).mockResolvedValue({ lines: ["hi"], cursor: "c3", containerMissing: false });
    const r = await adminServerLogsAction("srv1", "cursor1");
    expect(r).toEqual({ lines: ["hi"], cursor: "c3", containerMissing: false });
    expect(adminGetServerLogs).toHaveBeenCalledWith("srv1", "cursor1", { account: "staff-acc", userId: "u-staff" });
  });
});
