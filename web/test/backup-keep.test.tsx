import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor, act } from "@testing-library/react";
import type { Backup } from "@/lib/api";

// R-N4 B9: Keep. The owner keeps up to 3 backups out of rotation; a kept one
// can't be deleted until it is unkept; everyone sees which are kept. The API
// decides (owner only, the limit, the backup space) and the panel says its
// refusals in its words.

vi.mock("server-only", () => ({}));

describe("setBackupKept (api client)", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("POSTs the wanted state to :set-kept and maps keptAt both ways", async () => {
    const { setBackupKept, listBackups } = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
    const f = vi.fn().mockResolvedValue({
      ok: true, status: 200,
      json: async () => ({ id: "b1", serverId: "s1", createdAt: "t", sizeBytes: "5", kind: "auto", keptAt: "2026-09-26T10:00:00Z" }),
      text: async () => "",
    });
    vi.stubGlobal("fetch", f);
    const b = await setBackupKept("s1", "b1", true, { account: "acc1", userId: "u1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/backups/b1:set-kept");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ kept: true });
    expect(b.keptAt).toBe("2026-09-26T10:00:00Z");

    const l = vi.fn().mockResolvedValue({
      ok: true, status: 200,
      json: async () => ({ backups: [{ id: "b1", serverId: "s1", createdAt: "t", sizeBytes: "5" }] }),
      text: async () => "",
    });
    vi.stubGlobal("fetch", l);
    expect((await listBackups("s1", { account: "acc1", userId: "u1" }))[0].keptAt).toBeUndefined();
  });
});

describe("backup Keep actions", () => {
  const api = {
    getServer: vi.fn(async () => ({ id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "hibernated" })),
    setBackupKept: vi.fn(),
    deleteBackup: vi.fn(),
    adminListServers: vi.fn(async () => []),
    ApiError: class ApiError extends Error { constructor(public status: number, msg = "") { super(msg); } },
  };
  beforeEach(() => {
    vi.resetModules();
    vi.clearAllMocks();
    vi.doMock("@/lib/session", () => ({
      requireSession: vi.fn(async () => ({ accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1" })),
    }));
    vi.doMock("@/lib/api", () => api);
    vi.doMock("next/cache", () => ({ revalidatePath: vi.fn() }));
    vi.doMock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
    vi.doMock("next/navigation", () => ({ redirect: vi.fn(), useRouter: () => ({ refresh: vi.fn() }) }));
  });
  afterEach(() => {
    for (const m of ["@/lib/session", "@/lib/api", "next/cache", "next/headers", "next/navigation"]) vi.doUnmock(m);
  });

  it("keeps and unkeeps through the API", async () => {
    api.setBackupKept.mockResolvedValue({ id: "b1" });
    const { setBackupKeptAction } = await import("@/app/actions");
    expect(await setBackupKeptAction("s1", "b1", true)).toEqual({});
    expect(await setBackupKeptAction("s1", "b1", false)).toEqual({});
    expect(api.setBackupKept.mock.calls.map(c => c[2])).toEqual([true, false]);
  });

  it("passes the API's refusals through in its words", async () => {
    const { setBackupKeptAction } = await import("@/app/actions");
    for (const [status, message] of [
      [400, "this server already keeps 3 backups, the most it can — unkeep one first"],
      [403, "owner only"],
    ] as const) {
      api.setBackupKept.mockRejectedValueOnce(new api.ApiError(status, JSON.stringify({ code: 9, message })));
      expect((await setBackupKeptAction("s1", "b1", true)).error).toBe(message);
    }
    api.setBackupKept.mockRejectedValueOnce(new Error("socket hang up"));
    expect((await setBackupKeptAction("s1", "b1", false)).error).toBe("Could not unkeep the backup");
  });

  it("says why a kept backup was not deleted", async () => {
    api.deleteBackup.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 9, message: "this backup is kept — unkeep it first to delete it" })));
    const { deleteBackupAction } = await import("@/app/actions");
    expect((await deleteBackupAction("s1", "b1")).error).toBe("this backup is kept — unkeep it first to delete it");
    api.deleteBackup.mockRejectedValueOnce(new api.ApiError(503, JSON.stringify({ code: 14, message: "the server's backups are being updated — try again in a moment" })));
    expect((await deleteBackupAction("s1", "b1")).error).toBe("the server's backups are being updated — try again in a moment");
    api.deleteBackup.mockRejectedValueOnce(new api.ApiError(404, JSON.stringify({ code: 5, message: "delete backup: backup not found" })));
    expect((await deleteBackupAction("s1", "b1")).error).toBe("delete backup: backup not found");
    api.deleteBackup.mockRejectedValueOnce(new api.ApiError(500, JSON.stringify({ code: 13, message: "internal error" })));
    expect((await deleteBackupAction("s1", "b1")).error).toBe("Delete failed");
  });
});

describe("Backups: Keep", () => {
  const actions = {
    createBackupAction: vi.fn(),
    restoreBackupAction: vi.fn(),
    deleteBackupAction: vi.fn(),
    setBackupKeptAction: vi.fn(async () => ({})),
  };
  beforeEach(() => {
    vi.resetModules();
    vi.clearAllMocks();
    vi.doMock("@/app/actions", () => actions);
  });
  afterEach(() => vi.doUnmock("@/app/actions"));

  const rows: Backup[] = [
    { id: "b2", serverId: "s1", createdAt: "2026-09-26T08:00:00Z", sizeBytes: 1 << 20, kind: "auto", keptAt: "2026-09-26T09:00:00Z" },
    { id: "b1", serverId: "s1", createdAt: "2026-09-25T08:00:00Z", sizeBytes: 1 << 20, kind: "auto" },
  ];

  async function show(canKeep: boolean, backups = rows) {
    const { Backups } = await import("@/components/Backups");
    const { ConfirmProvider } = await import("@/components/ui");
    render(<ConfirmProvider><Backups id="s1" backups={backups} running={false} canKeep={canKeep} /></ConfirmProvider>);
  }

  it("marks the kept backup and keeps it from being deleted", async () => {
    await show(true);
    expect(screen.getAllByText("Kept")).toHaveLength(1);
    const deletes = screen.getAllByRole("button", { name: "Delete backup" });
    expect(deletes[0]).toBeDisabled();
    expect(deletes[0]).toHaveAttribute("title", "Kept. Unkeep it first to delete it");
    expect(deletes[1]).toBeEnabled();
  });

  it("keeps a backup at a click and says what that means", async () => {
    await show(true);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Keep" }));
    });
    await waitFor(() => expect(screen.getByText("Kept. It stays until you unkeep it or the server is deleted.")).toBeInTheDocument());
    expect(actions.setBackupKeptAction).toHaveBeenCalledWith("s1", "b1", true);
  });

  it("asks before unkeeping, and warns it can go at the next backup", async () => {
    await show(true);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Unkeep" }));
    });
    expect(await screen.findByText(/next daily, manual or scheduled backup deletes it/)).toBeInTheDocument();
    expect(screen.queryByText(/hourly clean-up/)).toBeNull();
    expect(actions.setBackupKeptAction).not.toHaveBeenCalled();
    const dialog = screen.getByRole("dialog");
    await act(async () => {
      fireEvent.click(Array.from(dialog.querySelectorAll("button")).find(b => b.textContent === "Unkeep")!);
    });
    await waitFor(() => expect(actions.setBackupKeptAction).toHaveBeenCalledWith("s1", "b2", false));
    await waitFor(() => expect(screen.getByText("Unkept. It's back in the normal rotation.")).toBeInTheDocument());
  });

  it("warns a kept snapshot goes at the hourly clean-up once past its 72 hours, not at a backup", async () => {
    await show(true, [{ id: "p1", serverId: "s1", createdAt: "2026-09-20T08:00:00Z", sizeBytes: 1 << 20, kind: "preop", reason: "restore", keptAt: "2026-09-21T09:00:00Z" }]);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Unkeep" }));
    });
    expect(await screen.findByText(/if this one is older, the next hourly clean-up deletes it/)).toBeInTheDocument();
    expect(screen.queryByText(/scheduled backup deletes it/)).toBeNull();
  });

  it("shows the API's refusal", async () => {
    actions.setBackupKeptAction.mockResolvedValueOnce({ error: "this server already keeps 3 backups, the most it can — unkeep one first" });
    await show(true);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Keep" }));
    });
    await waitFor(() => expect(screen.getByText(/already keeps 3 backups/)).toBeInTheDocument());
  });

  it("shows a member what is kept, without Keep or Unkeep", async () => {
    await show(false);
    expect(screen.getAllByText("Kept")).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Keep" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Unkeep" })).toBeNull();
    expect(screen.getAllByRole("button", { name: "Delete backup" })[0]).toHaveAttribute("title", "Kept by the account's owner. Only they can unkeep it");
  });
});
