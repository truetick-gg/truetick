import { describe, it, expect, vi, beforeEach } from "vitest";

// `@/app/actions` imports `@/lib/api` which starts with `import "server-only"` —
// stub that guard so the module loads under vitest (pattern mirrors
// file-mutation-actions.test.ts).
vi.mock("server-only", () => ({}));

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
  })),
}));

// Mock the api module: control getServer so ownedServer() resolves, and track
// createBackup/restoreBackup calls. adminListServers is used in the
// admin-fallback path of getServerForSession — mock it to return empty so it
// doesn't throw.
const api = {
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
  })),
  createBackup: vi.fn(async () => ({ id: "b1", serverId: "s1", createdAt: "2026-08-04T00:00:00Z", sizeBytes: 0 })),
  restoreBackup: vi.fn(async () => {}),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg = "") { super(msg); } },
};
vi.mock("@/lib/api", () => api);

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { requireSession } from "@/lib/session";

describe("createBackupAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("rejects non-owners and does not call createBackup", async () => {
    // Pattern mirrors file-mutation-actions.test.ts:47-58. ownedServer()
    // throws a plain Error (not ApiError) for a non-owner, so the rejection
    // must land in the generic fallback below — never in the pending or
    // apiMessage branches, which are gated on `e instanceof ApiError`.
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { createBackupAction } = await import("@/app/actions");

    const res = await createBackupAction("s1");
    expect(res.pending).toBeUndefined();
    // Generic fallback text, NOT anything apiMessage() could have produced —
    // pins that a non-owner can never reach the apiMessage-derived wording.
    expect(res.error).toBe("Backup failed");
    expect(api.createBackup).not.toHaveBeenCalled();
  });

  it("reports pending rather than failure when the snapshot outlives the request", async () => {
    api.createBackup.mockRejectedValueOnce(
      new api.ApiError(504, "backup still running; it will appear in the backup list when it finishes")
    );
    const { createBackupAction } = await import("@/app/actions");

    const res = await createBackupAction("s1");
    expect(res.pending).toBe(true);
    expect(res.error).toBeUndefined();
  });

  it("still reports a real failure as an error", async () => {
    api.createBackup.mockRejectedValueOnce(new api.ApiError(500, "internal error"));
    const { createBackupAction } = await import("@/app/actions");

    const res = await createBackupAction("s1");
    expect(res.error).toBeTruthy();
    expect(res.pending).toBeUndefined();
  });

  it("surfaces the API's own wording when a backup/restore is already running, instead of a false 'Backup failed'", async () => {
    api.createBackup.mockRejectedValueOnce(
      new api.ApiError(400, JSON.stringify({ code: 9, message: "a backup or restore is already running for this server" }))
    );
    const { createBackupAction } = await import("@/app/actions");

    const res = await createBackupAction("s1");
    expect(res.error).toBe("a backup or restore is already running for this server");
    expect(res.pending).toBeUndefined();
  });
});

describe("restoreBackupAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("rejects non-owners and does not call restoreBackup", async () => {
    // Same shape as createBackupAction's non-owner test above and
    // file-mutation-actions.test.ts:47-58. ownedServer()'s plain Error
    // can't satisfy `e instanceof ApiError`, so it must fall through past
    // BOTH the 400 (apiMessage) and 504 (pending) branches.
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { restoreBackupAction } = await import("@/app/actions");

    const res = await restoreBackupAction("s1", "b1");
    expect(res.pending).toBeUndefined();
    // Generic fallback, NOT "Stop the server first" (the 400-branch text)
    // and NOT apiMessage-derived wording — pins that a non-owner never
    // reaches either of those branches.
    expect(res.error).toBe("Restore failed");
    expect(api.restoreBackup).not.toHaveBeenCalled();
  });

  it("reports pending rather than failure when the restore outlives the request", async () => {
    api.restoreBackup.mockRejectedValueOnce(
      new api.ApiError(504, "restore still running; the server will be usable once it finishes")
    );
    const { restoreBackupAction } = await import("@/app/actions");

    const res = await restoreBackupAction("s1", "b1");
    expect(res.pending).toBe(true);
    expect(res.error).toBeUndefined();
  });

  it("still tells the user to stop the server when that's the real reason (existing 400 branch)", async () => {
    api.restoreBackup.mockRejectedValueOnce(new api.ApiError(400, ""));
    const { restoreBackupAction } = await import("@/app/actions");

    const res = await restoreBackupAction("s1", "b1");
    expect(res.error).toBe("Stop the server first");
    expect(res.pending).toBeUndefined();
  });

  it("surfaces the API's own wording when a backup/restore is already running, not the unrelated 'stop the server' text", async () => {
    api.restoreBackup.mockRejectedValueOnce(
      new api.ApiError(400, JSON.stringify({ code: 9, message: "a backup or restore is already running for this server" }))
    );
    const { restoreBackupAction } = await import("@/app/actions");

    const res = await restoreBackupAction("s1", "b1");
    expect(res.error).toBe("a backup or restore is already running for this server");
  });

  it("still reports a real failure as an error", async () => {
    api.restoreBackup.mockRejectedValueOnce(new api.ApiError(500, "internal error"));
    const { restoreBackupAction } = await import("@/app/actions");

    const res = await restoreBackupAction("s1", "b1");
    expect(res.error).toBeTruthy();
    expect(res.pending).toBeUndefined();
  });
});
