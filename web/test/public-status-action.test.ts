import { describe, it, expect, vi, beforeEach } from "vitest";

// `@/app/actions` imports `@/lib/api` which starts with `import "server-only"` —
// stub that guard so the module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock the session module (pattern mirrors discord-actions.test.ts).
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1",
  })),
}));

// Mock the api module: control getServer so ownsOrAdmin resolves correctly,
// and track setPublicStatus calls. adminListServers is used in the admin-fallback
// path of getServerForSession — mock it to return empty so it doesn't throw.
vi.mock("@/lib/api", () => ({
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
  })),
  setPublicStatus: vi.fn(async () => ({})),
  enableSftp: vi.fn(async () => ({ password: "secret123", host: "sftp.example.com", port: 2222, username: "mc_s1" })),
  rotateSftpPassword: vi.fn(async () => ({ password: "newpass456", host: "sftp.example.com", port: 2222, username: "mc_s1" })),
  disableSftp: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped", sftpEnabled: false,
  })),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
}));

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { setPublicStatusAction, enableSftpAction, rotateSftpPasswordAction, disableSftpAction } from "@/app/actions";
import { setPublicStatus, enableSftp, rotateSftpPassword, disableSftp, getServer, ApiError } from "@/lib/api";
import { requireSession } from "@/lib/session";

describe("setPublicStatusAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("rejects when caller does not own the server", async () => {
    // Session belongs to acc2, server belongs to acc1 → ownsOrAdmin = false.
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc2", email: "b@b.c", role: "user", emailVerified: true,
    });
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const r = await setPublicStatusAction("s1", true, false);
    expect(r.error).toBeTruthy();
    expect(setPublicStatus).not.toHaveBeenCalled();
  });

  it("calls the API for an owner", async () => {
    // Default session: accountId acc1, same as server.accountId acc1 → ownsOrAdmin = true.
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const r = await setPublicStatusAction("s1", true, true);
    expect(r.error).toBeUndefined();
    expect(setPublicStatus).toHaveBeenCalledWith("s1", true, true, { account: "acc1", userId: "u1" });
  });

  it("returns a friendly error when the API call fails", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    (setPublicStatus as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("network error"));
    const r = await setPublicStatusAction("s1", false, false);
    expect(r.error).toMatch(/could not update public status/i);
  });
});

describe("enableSftpAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("returns the one-time password for the owner", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const r = await enableSftpAction("s1");
    expect(r.error).toBeUndefined();
    expect(r.password).toBe("secret123");
    expect(r.host).toBe("sftp.example.com");
    expect(r.port).toBe(2222);
    expect(r.username).toBe("mc_s1");
    expect(enableSftp).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("rejects a non-owner", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc2", email: "b@b.c", role: "user", emailVerified: true,
    });
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const r = await enableSftpAction("s1");
    expect(r.error).toBeTruthy();
    expect(enableSftp).not.toHaveBeenCalled();
  });

  it("surfaces the backend's owner-only refusal on 403 instead of the generic fallback", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    (enableSftp as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(403, JSON.stringify({ message: "owner only" })));
    const r = await enableSftpAction("s1");
    expect(r.error).toBe("owner only");
  });
});

describe("rotateSftpPasswordAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("returns the new password fields for the owner", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const r = await rotateSftpPasswordAction("s1");
    expect(r.error).toBeUndefined();
    expect(r.password).toBe("newpass456");
    expect(r.host).toBe("sftp.example.com");
    expect(r.port).toBe(2222);
    expect(r.username).toBe("mc_s1");
    expect(rotateSftpPassword).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("rejects a non-owner", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc2", email: "b@b.c", role: "user", emailVerified: true,
    });
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const r = await rotateSftpPasswordAction("s1");
    expect(r.error).toBeTruthy();
    expect(rotateSftpPassword).not.toHaveBeenCalled();
  });

  it("surfaces the backend's owner-only refusal on 403 instead of the generic fallback", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    (rotateSftpPassword as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(403, JSON.stringify({ message: "owner only" })));
    const r = await rotateSftpPasswordAction("s1");
    expect(r.error).toBe("owner only");
  });
});

describe("disableSftpAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("disables SFTP for the owner", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    const r = await disableSftpAction("s1");
    expect(r.error).toBeUndefined();
    expect(disableSftp).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });

  it("surfaces the backend's owner-only refusal on 403 instead of the generic fallback", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "stopped",
    });
    (disableSftp as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(403, JSON.stringify({ message: "owner only" })));
    const r = await disableSftpAction("s1");
    expect(r.error).toBe("owner only");
  });
});
