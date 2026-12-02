import { describe, it, expect, vi, beforeEach } from "vitest";

// `@/app/actions` imports `@/lib/api` which starts with `import "server-only"` —
// stub that guard so the module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock the session module (pattern mirrors public-status-action.test.ts).
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1",
  })),
}));

// Mock the api module: control getServer so ownsOrAdmin resolves correctly,
// and track mutation calls. adminListServers is used in the admin-fallback
// path of getServerForSession — mock it to return empty so it doesn't throw.
const api = {
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
  })),
  renamePath: vi.fn(async () => {}),
  mkdir: vi.fn(async () => {}),
  copyPath: vi.fn(async () => {}),
  extractArchive: vi.fn(async () => ({ files: 3, dirs: 1, bytes: 99 })),
  createFile: vi.fn(async () => {}),
  writeFile: vi.fn(async () => {}),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
};
vi.mock("@/lib/api", () => api);

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { requireSession } from "@/lib/session";

describe("renameFileAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to renamePath for the owner with the server's accountId", async () => {
    const { renameFileAction } = await import("@/app/actions");
    const r = await renameFileAction("s1", "old/path.txt", "new/path.txt");
    expect(r.ok).toBe(true);
    expect(r.error).toBeUndefined();
    expect(api.renamePath).toHaveBeenCalledWith("s1", "old/path.txt", "new/path.txt", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call renamePath", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { renameFileAction } = await import("@/app/actions");
    const r = await renameFileAction("s1", "old.txt", "new.txt");
    expect(r.error).toBeTruthy();
    expect(api.renamePath).not.toHaveBeenCalled();
  });

  it("returns a friendly error when the api call fails", async () => {
    api.renamePath.mockRejectedValueOnce(new Error("network error"));
    const { renameFileAction } = await import("@/app/actions");
    const r = await renameFileAction("s1", "old.txt", "new.txt");
    expect(r.error).toMatch(/could not rename/i);
  });

  // 409 = files.ErrDestinationExists — internal/api/files.go's fileErr, two
  // distinct triggers: a directory on either side of a pre-existing
  // collision (the common case), or (Copy only) a plain file racing into a
  // destination believed absent. Before this, EVERY failure here — this one
  // included — collapsed to the generic "Could not rename", so the one time
  // the backend had something honest and specific to say, the owner never
  // saw it. The message text is deliberately cause-neutral (not "a folder is
  // on one side" — that would be false for the race trigger), matching
  // destinationExistsText verbatim. The live guard in
  // lib/useFileMutations.ts refuses the first trigger before the dialog can
  // be confirmed, but it reads a listing snapshot that can go stale (filter,
  // reload timing, the tenant's own server process changing the folder) and
  // cannot see the second trigger (a race) at all — this is the answer for
  // whichever gets past it.
  it("surfaces the API's own message for a 409 collision instead of the generic fallback", async () => {
    api.renamePath.mockRejectedValueOnce(
      new api.ApiError(409, JSON.stringify({ code: 6, message: "a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry." })),
    );
    const { renameFileAction } = await import("@/app/actions");
    const r = await renameFileAction("s1", "old.txt", "plugins");
    expect(r.error).toBe("a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry.");
  });
});

describe("mkdirAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to mkdir for the owner with the server's accountId", async () => {
    const { mkdirAction } = await import("@/app/actions");
    const r = await mkdirAction("s1", "backups/2026");
    expect(r.ok).toBe(true);
    expect(r.error).toBeUndefined();
    expect(api.mkdir).toHaveBeenCalledWith("s1", "backups/2026", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call mkdir", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { mkdirAction } = await import("@/app/actions");
    const r = await mkdirAction("s1", "somedir");
    expect(r.error).toBeTruthy();
    expect(api.mkdir).not.toHaveBeenCalled();
  });

  it("returns a friendly error when the api call fails", async () => {
    api.mkdir.mockRejectedValueOnce(new Error("boom"));
    const { mkdirAction } = await import("@/app/actions");
    const r = await mkdirAction("s1", "newdir");
    expect(r.error).toMatch(/could not create folder/i);
  });

  // I1 (whole-branch review): internal/files.FileStore.Mkdir now refuses a
  // taken final path the same way Create does (files.ErrDestinationExists ->
  // AlreadyExists -> 409), so this needs the same surfacing
  // renameFileAction/copyFileAction/createFileAction already do for their
  // own 409 — collapsing it to the generic "Could not create folder" would
  // say nothing about what actually went wrong (a stale listing, a race, or
  // a filter hiding the collision from the live nameTakenError guard).
  it("surfaces the API's own message for a 409 collision instead of the generic fallback", async () => {
    api.mkdir.mockRejectedValueOnce(
      new api.ApiError(409, JSON.stringify({ code: 6, message: "a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry." })),
    );
    const { mkdirAction } = await import("@/app/actions");
    const r = await mkdirAction("s1", "plugins");
    expect(r.error).toBe("a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry.");
  });
});

describe("copyFileAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to copyPath for the owner with the server's accountId", async () => {
    const { copyFileAction } = await import("@/app/actions");
    const r = await copyFileAction("s1", "src/file.txt", "dst/file.txt");
    expect(r.ok).toBe(true);
    expect(r.error).toBeUndefined();
    expect(api.copyPath).toHaveBeenCalledWith("s1", "src/file.txt", "dst/file.txt", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call copyPath", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { copyFileAction } = await import("@/app/actions");
    const r = await copyFileAction("s1", "src.txt", "dst.txt");
    expect(r.error).toBeTruthy();
    expect(api.copyPath).not.toHaveBeenCalled();
  });

  it("returns a friendly error when the api call fails", async () => {
    api.copyPath.mockRejectedValueOnce(new Error("disk full"));
    const { copyFileAction } = await import("@/app/actions");
    const r = await copyFileAction("s1", "src.txt", "dst.txt");
    expect(r.error).toMatch(/could not copy/i);
  });

  // Copy's half of renameFileAction's 409 test above — same
  // files.ErrDestinationExists source (either trigger — see the comment
  // there), same reason it must not collapse to the generic "Could not
  // copy".
  it("surfaces the API's own message for a 409 collision instead of the generic fallback", async () => {
    api.copyPath.mockRejectedValueOnce(
      new api.ApiError(409, JSON.stringify({ code: 6, message: "a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry." })),
    );
    const { copyFileAction } = await import("@/app/actions");
    const r = await copyFileAction("s1", "src.txt", "plugins");
    expect(r.error).toBe("a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry.");
  });
});

// S2b-2c Task 3: the panel's "New File" now calls the exclusive-create RPC
// (CreateFile) instead of writeFileAction — WriteFile overwrites in place,
// which is exactly the silent-truncation shape S2b-2b Task 1's live
// nameTakenError guard exists to prevent, and that live guard reads a
// listing snapshot that can be stale, raced, filtered, or bypassed by a
// caller that skips the panel entirely (S2b's premise, internal/api/files.go's
// own CreateFile doc comment). createFileAction is this call's ownership-
// checked, ownership + 409-mapped wrapper — same shape as
// renameFileAction/copyFileAction above, not writeFileAction's flatter
// "Could not save" catch-all.
describe("createFileAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to createFile for the owner with the server's accountId", async () => {
    const { createFileAction } = await import("@/app/actions");
    const r = await createFileAction("s1", "notes/todo.txt", "buy milk");
    expect(r.ok).toBe(true);
    expect(r.error).toBeUndefined();
    expect(api.createFile).toHaveBeenCalledWith("s1", "notes/todo.txt", "buy milk", { account: "acc1", userId: "u1" });
  });

  it("rejects non-owners and does not call createFile", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "other", email: "o@b.c", role: "user", emailVerified: true,
    });
    api.getServer.mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const { createFileAction } = await import("@/app/actions");
    const r = await createFileAction("s1", "todo.txt", "");
    expect(r.error).toBeTruthy();
    expect(api.createFile).not.toHaveBeenCalled();
  });

  it("returns a friendly error when the api call fails", async () => {
    api.createFile.mockRejectedValueOnce(new Error("network error"));
    const { createFileAction } = await import("@/app/actions");
    const r = await createFileAction("s1", "todo.txt", "");
    expect(r.error).toMatch(/could not create/i);
  });

  // The whole point of this task: a 409 here is files.ErrDestinationExists
  // (CreateFile's own AlreadyExists — internal/api/files.go), not a generic
  // save failure. Before this action existed, the only path "New File" had
  // was writeFileAction, which collapses everything that isn't its own 400
  // case to "Could not save" — the owner would see that flat text for a
  // collision the backend had something specific and honest to say about.
  // Mirrors renameFileAction/copyFileAction's own 409 test above verbatim.
  it("surfaces the API's own message for a 409 collision instead of a generic 'Could not save'", async () => {
    api.createFile.mockRejectedValueOnce(
      new api.ApiError(409, JSON.stringify({ code: 6, message: "a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry." })),
    );
    const { createFileAction } = await import("@/app/actions");
    const r = await createFileAction("s1", "server.properties", "");
    expect(r.error).toBe("a file or folder is already occupying this path — nothing was changed. Remove it first, or choose a different name, then retry.");
    expect(r.error).not.toMatch(/could not save/i);
  });

  // C1 (whole-branch review): every 400 this RPC can produce already carries
  // canonical, tenant-safe text (fileTooLargeText, invalidPathText,
  // nodeUpdatingText, ErrServerMovingBusyText, quotaExceededText —
  // internal/api/files.go) — surface it via apiMessage instead of bucketing
  // every 400 into the same "File too large or invalid path" guess. This
  // case (code 3, "file too large") happens to say almost the same thing as
  // the old bucket text, but it is now the API's OWN wording coming through,
  // not a client-side guess that happened to be right for this one cause.
  it("surfaces the API's own message for a 400 instead of the generic bucket text", async () => {
    api.createFile.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 3, message: "file too large" })));
    const { createFileAction } = await import("@/app/actions");
    const r = await createFileAction("s1", "huge.bin", "x".repeat(10));
    expect(r.error).toBe("file too large");
  });

  // The bug C1 actually found: grpc-gateway maps FailedPrecondition -> HTTP
  // 400 too (not just InvalidArgument) — internal/api/files.go's fileErr
  // returns FailedPrecondition/nodeUpdatingText for an old agent's
  // Unimplemented (control-plane ships before agents, docs/ops/deploy.md)
  // and for ErrServerMovingBusyText during a node move. Before this fix,
  // EVERY 400 collapsed to "File too large or invalid path", so an owner
  // hitting either mid-deploy was told their 0-byte New File was too large —
  // a claim with nothing to do with what actually happened.
  it("surfaces the node-updating FailedPrecondition text for a 400, not the file-too-large bucket", async () => {
    api.createFile.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 9, message: "this node is updating, try again shortly" })));
    const { createFileAction } = await import("@/app/actions");
    const r = await createFileAction("s1", "todo.txt", "x");
    expect(r.error).toBe("this node is updating, try again shortly");
    expect(r.error).not.toMatch(/too large/i);
  });

  // apiMessage returns undefined when the 400 body isn't the expected JSON
  // shape (or has no message) — the bucket text is still the honest fallback
  // for that case, not a blank error.
  it("falls back to the file-too-large bucket text when the 400 body has no parseable message", async () => {
    api.createFile.mockRejectedValueOnce(new api.ApiError(400, "not json"));
    const { createFileAction } = await import("@/app/actions");
    const r = await createFileAction("s1", "huge.bin", "x".repeat(10));
    expect(r.error).toBe("File too large or invalid path");
  });
});

// writeFileAction shares createFileAction's C1 bug (whole-branch review):
// grpc-gateway's FailedPrecondition -> 400 mapping means a Save mid-deploy
// (an old agent's Unimplemented, or a node move in flight) collapsed to the
// same "File too large or invalid path" guess as an actually-oversized edit.
describe("writeFileAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("delegates to writeFile for the owner with the server's accountId", async () => {
    const { writeFileAction } = await import("@/app/actions");
    const r = await writeFileAction("s1", "server.properties", "motd=hi");
    expect(r.ok).toBe(true);
    expect(r.error).toBeUndefined();
    expect(api.writeFile).toHaveBeenCalledWith("s1", "server.properties", "motd=hi", { account: "acc1", userId: "u1" });
  });

  it("returns a friendly error when the api call fails", async () => {
    api.writeFile.mockRejectedValueOnce(new Error("network error"));
    const { writeFileAction } = await import("@/app/actions");
    const r = await writeFileAction("s1", "server.properties", "x");
    expect(r.error).toMatch(/could not save/i);
  });

  it("surfaces the API's own message for a 400 instead of the generic bucket text", async () => {
    api.writeFile.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 3, message: "file too large" })));
    const { writeFileAction } = await import("@/app/actions");
    const r = await writeFileAction("s1", "server.properties", "x".repeat(10));
    expect(r.error).toBe("file too large");
  });

  it("surfaces the node-updating FailedPrecondition text for a 400, not the file-too-large bucket", async () => {
    api.writeFile.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 9, message: "this node is updating, try again shortly" })));
    const { writeFileAction } = await import("@/app/actions");
    const r = await writeFileAction("s1", "server.properties", "x");
    expect(r.error).toBe("this node is updating, try again shortly");
    expect(r.error).not.toMatch(/too large/i);
  });

  it("falls back to the file-too-large bucket text when the 400 body has no parseable message", async () => {
    api.writeFile.mockRejectedValueOnce(new api.ApiError(400, "not json"));
    const { writeFileAction } = await import("@/app/actions");
    const r = await writeFileAction("s1", "server.properties", "x");
    expect(r.error).toBe("File too large or invalid path");
  });
});

describe("extractArchiveAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("returns the RPC's own counts on success", async () => {
    const { extractArchiveAction } = await import("@/app/actions");
    const r = await extractArchiveAction("s1", "plugins/a.tar.gz", "plugins");
    expect(r).toEqual({ ok: true, files: 3, dirs: 1, bytes: 99 });
    expect(api.extractArchive).toHaveBeenCalledWith("s1", "plugins/a.tar.gz", "plugins", { account: "acc1", userId: "u1" });
  });

  it("surfaces the API's own refusal text for a 400", async () => {
    api.extractArchive.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 3, message: "the uploaded archive is corrupt" })));
    const { extractArchiveAction } = await import("@/app/actions");
    const r = await extractArchiveAction("s1", "a.tar.gz", "");
    expect(r).toEqual({ ok: false, error: "the uploaded archive is corrupt" });
  });

  // Whole-branch review, Important 4: the panel's own 120s abort raises
  // ApiError(408, "Request timed out - the operation may still be running")
  // from lib/api.ts, whose message is PLAIN TEXT, not a JSON body - so
  // apiMessage() returns undefined and the whole thing used to collapse into
  // "Could not extract". For an operation with no rollback whose node-side
  // budget (10 min) is five times the panel's (2 min), that is a flat false
  // statement: the extraction is very likely still running, and may well
  // finish. Reachable in normal use, not a corner case.
  it("says the request timed out and may still be running, instead of claiming it could not extract", async () => {
    api.extractArchive.mockRejectedValueOnce(new api.ApiError(408, "Request timed out — the operation may still be running"));
    const { extractArchiveAction } = await import("@/app/actions");
    const r = await extractArchiveAction("s1", "a.tar.gz", "plugins");
    expect(r.ok).toBe(false);
    expect((r as { error: string }).error).toMatch(/timed out/i);
    expect((r as { error: string }).error).toMatch(/may still be running/i);
    expect((r as { error: string }).error).not.toMatch(/could not extract/i);
  });

  it("still falls back to the generic text when the failure carries nothing readable", async () => {
    api.extractArchive.mockRejectedValueOnce(new Error("socket hang up"));
    const { extractArchiveAction } = await import("@/app/actions");
    const r = await extractArchiveAction("s1", "a.tar.gz", "plugins");
    expect(r).toEqual({ ok: false, error: "Could not extract" });
  });
});
