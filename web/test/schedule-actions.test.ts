import { describe, it, expect, vi, beforeEach } from "vitest";

// `@/app/actions` imports `@/lib/api` which starts with `import "server-only"` —
// stub that guard so the module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock the session module.
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1",
  })),
}));

// Stub Schedule for API mock returns.
const stubSchedule = {
  id: "sch1", serverId: "s1", kind: "command", cronExpr: "0 * * * *",
  command: "say hello", enabled: true,
  nextRunAt: "2026-07-01T00:00:00Z", lastRunAt: "2026-06-30T00:00:00Z",
  lastStatus: "ok", lastError: "", createdAt: "2026-06-01T00:00:00Z",
};
const stubScheduleList = { schedules: [stubSchedule] };

// Mock the api module — track schedule call delegation.
// adminListServers is used in the admin-fallback path of getServerForSession.
const api = {
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
  })),
  listServerSchedules: vi.fn(async () => [stubSchedule]),
  createSchedule: vi.fn(async () => stubSchedule),
  deleteSchedule: vi.fn(async () => [stubSchedule]),
  setScheduleEnabled: vi.fn(async () => stubSchedule),
  runScheduleNow: vi.fn(async () => stubSchedule),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
};
vi.mock("@/lib/api", () => api);

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { requireSession } from "@/lib/session";

// ──────────────────────────────────────────────────────────────────────────────
// listSchedulesAction
// ──────────────────────────────────────────────────────────────────────────────
describe("listSchedulesAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to listServerSchedules for the owner with the server's accountId", async () => {
    const { listSchedulesAction } = await import("@/app/actions");
    const r = await listSchedulesAction("s1");
    expect(r.schedules).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.listServerSchedules).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call listServerSchedules", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { listSchedulesAction } = await import("@/app/actions");
    const r = await listSchedulesAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.listServerSchedules).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// createScheduleAction
// ──────────────────────────────────────────────────────────────────────────────
describe("createScheduleAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("(a) delegates to createSchedule for the owner with the server's accountId", async () => {
    const { createScheduleAction } = await import("@/app/actions");
    const r = await createScheduleAction("s1", "command", "0 * * * *", "say hello");
    expect(r.schedule).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.createSchedule).toHaveBeenCalledWith("s1", "command", "0 * * * *", "say hello", { account: "acc1", userId: "u1" });
  });

  it("(b) rejects non-owners and does not call createSchedule", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { createScheduleAction } = await import("@/app/actions");
    const r = await createScheduleAction("s1", "command", "0 * * * *", "say hello");
    expect(r.error).toBeTruthy();
    expect(api.createSchedule).not.toHaveBeenCalled();
  });

  it("(c) maps invalid cron api error to a friendly error string", async () => {
    api.createSchedule.mockRejectedValueOnce(new Error("invalid cron expression"));
    const { createScheduleAction } = await import("@/app/actions");
    const r = await createScheduleAction("s1", "command", "bad cron", "say hello");
    expect(r.error).toMatch(/invalid cron/i);
    expect(r.schedule).toBeUndefined();
  });

  it("(d) maps generic api error to a friendly error string", async () => {
    api.createSchedule.mockRejectedValueOnce(new Error("something broke"));
    const { createScheduleAction } = await import("@/app/actions");
    const r = await createScheduleAction("s1", "command", "0 * * * *", "say hello");
    expect(r.error).toBeTruthy();
    expect(r.schedule).toBeUndefined();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// deleteScheduleAction
// ──────────────────────────────────────────────────────────────────────────────
describe("deleteScheduleAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to deleteSchedule for the owner with the server's accountId", async () => {
    const { deleteScheduleAction } = await import("@/app/actions");
    const r = await deleteScheduleAction("s1", "sch1");
    expect(r.schedules).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.deleteSchedule).toHaveBeenCalledWith("s1", "sch1", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call deleteSchedule", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { deleteScheduleAction } = await import("@/app/actions");
    const r = await deleteScheduleAction("s1", "sch1");
    expect(r.error).toBeTruthy();
    expect(api.deleteSchedule).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// setScheduleEnabledAction
// ──────────────────────────────────────────────────────────────────────────────
describe("setScheduleEnabledAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to setScheduleEnabled for the owner with the server's accountId", async () => {
    const { setScheduleEnabledAction } = await import("@/app/actions");
    const r = await setScheduleEnabledAction("s1", "sch1", false);
    expect(r.schedule).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.setScheduleEnabled).toHaveBeenCalledWith("s1", "sch1", false, { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call setScheduleEnabled", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { setScheduleEnabledAction } = await import("@/app/actions");
    const r = await setScheduleEnabledAction("s1", "sch1", false);
    expect(r.error).toBeTruthy();
    expect(api.setScheduleEnabled).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// runScheduleNowAction
// ──────────────────────────────────────────────────────────────────────────────
describe("runScheduleNowAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to runScheduleNow for the owner with the server's accountId", async () => {
    const { runScheduleNowAction } = await import("@/app/actions");
    const r = await runScheduleNowAction("s1", "sch1");
    expect(r.schedule).toBeDefined();
    expect(r.error).toBeUndefined();
    expect(api.runScheduleNow).toHaveBeenCalledWith("s1", "sch1", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call runScheduleNow", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
    });
    const { runScheduleNowAction } = await import("@/app/actions");
    const r = await runScheduleNowAction("s1", "sch1");
    expect(r.error).toBeTruthy();
    expect(api.runScheduleNow).not.toHaveBeenCalled();
  });

  it("maps generic api error to a friendly error string", async () => {
    api.runScheduleNow.mockRejectedValueOnce(new Error("server not running"));
    const { runScheduleNowAction } = await import("@/app/actions");
    const r = await runScheduleNowAction("s1", "sch1");
    expect(r.error).toBeTruthy();
    expect(r.schedule).toBeUndefined();
  });
});
