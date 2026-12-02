import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1",
  })),
}));
vi.mock("@/lib/api", () => ({
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "hibernated",
    properties: { pvp: "false" }, idleTimeoutMinutes: 25,
  })),
  setServerProperties: vi.fn(async () => ({})),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
}));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { setServerPropertiesAction } from "@/app/actions";
import { setServerProperties } from "@/lib/api";
import { requireSession } from "@/lib/session";

// SetServerProperties always writes idle_timeout_minutes (proto3 has no
// "absent" for it), so a Settings save that did not touch the sleep timer must
// not send the value the page loaded with: another tab or an API client may
// have changed it since. The form passes null for "unchanged"; the action then
// carries through what is stored right now.
describe("setServerPropertiesAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("keeps the stored sleep timer when the form did not change it", async () => {
    const r = await setServerPropertiesAction("s1", { difficulty: "hard" }, null);
    expect(r.error).toBeUndefined();
    expect(setServerProperties).toHaveBeenCalledWith("s1", { difficulty: "hard" }, 25, { account: "acc1", userId: "u1" });
  });

  it("sends a changed sleep timer as given", async () => {
    const r = await setServerPropertiesAction("s1", {}, 30);
    expect(r.error).toBeUndefined();
    expect(setServerProperties).toHaveBeenCalledWith("s1", {}, 30, { account: "acc1", userId: "u1" });
  });

  it("still refuses a sleep timer out of range", async () => {
    const r = await setServerPropertiesAction("s1", {}, 5000);
    expect(r.error).toBeTruthy();
    expect(setServerProperties).not.toHaveBeenCalled();
  });

  it("refuses a caller who does not own the server", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "acc2", email: "b@b.c", role: "user", emailVerified: true, userId: "u2",
    });
    const r = await setServerPropertiesAction("s1", { difficulty: "hard" }, null);
    expect(r.error).toBeTruthy();
    expect(setServerProperties).not.toHaveBeenCalled();
  });
});
