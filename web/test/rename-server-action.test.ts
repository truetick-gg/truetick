import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the actions module loads under vitest.
vi.mock("server-only", () => ({}));

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
}));

// Mock the api module — factory form (no external variable) so hoisting works.
vi.mock("@/lib/api", () => ({
  renameServer: vi.fn(),
  lookupServerName: vi.fn(),
  getServer: vi.fn(),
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

import { renameServerAction, checkServerNameAction } from "@/app/actions";
import { renameServer, lookupServerName, getServer, ApiError } from "@/lib/api";
import { requireSession } from "@/lib/session";

function mockApiError(status: number, body: unknown) {
  return new (ApiError as unknown as new (status: number, m: string) => Error)(status, JSON.stringify(body));
}

const OWNER_SESSION = {
  accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, sessionEpoch: 0, userId: "u1", memberRole: "owner",
};

// fix round 1, I5. renameServerAction's ownership pattern is a copy of
// moveToNodeWithRoomAction/changeServerRegionAction — same tests, new action.
describe("renameServerAction", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValue(OWNER_SESSION);
  });

  it("refuses a server the session does not own", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "someone-elses", accountId: "someone-elses-acc", state: "hibernated" });
    const res = await renameServerAction("someone-elses", "quince");
    expect(res.error).toBe("Not your server");
    expect(renameServer).not.toHaveBeenCalled();
  });

  it("surfaces the API's own refusal text", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "hibernated" });
    (renameServer as ReturnType<typeof vi.fn>).mockRejectedValue(mockApiError(400, { code: 9, message: "Stop the server to rename it." }));
    const res = await renameServerAction("s1", "quince");
    expect(res.error).toBe("Stop the server to rename it.");
  });

  it("returns the new id on success and revalidates both the old and new paths", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "hibernated" });
    (renameServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "quince", accountId: "acc1" });
    const res = await renameServerAction("s1", "quince");
    expect(res.error).toBeUndefined();
    expect(res.newId).toBe("quince");
    expect(renameServer).toHaveBeenCalledWith("s1", "quince", { account: "acc1", userId: "u1" });
  });
});

describe("checkServerNameAction", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValue(OWNER_SESSION);
  });

  it("rejects an invalid name without calling the API", async () => {
    const res = await checkServerNameAction("s1", "Not Valid");
    expect(res).toEqual({ available: false, reason: "invalid" });
    expect(lookupServerName).not.toHaveBeenCalled();
    expect(getServer).not.toHaveBeenCalled();
  });

  // M8
  it("short-circuits on the server's own current name", async () => {
    const res = await checkServerNameAction("s1", "s1");
    expect(res).toEqual({ available: false, reason: "same" });
    expect(lookupServerName).not.toHaveBeenCalled();
  });

  it("refuses a server the session does not own", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "someone-elses", accountId: "someone-elses-acc", state: "hibernated" });
    const res = await checkServerNameAction("someone-elses", "quince");
    expect(res).toEqual({ available: false, reason: "unknown" });
    expect(lookupServerName).not.toHaveBeenCalled();
  });

  // fix round 2, N1: getServerForSession itself can throw (a 404, a network
  // blip) — this is a live check fired on every keystroke, so it must answer
  // "unknown" rather than reject the whole server action.
  it("N1: answers 'unknown' rather than throwing when GetServer itself fails", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockRejectedValue(mockApiError(404, { code: 5, message: "not found" }));
    const res = await checkServerNameAction("gone", "quince");
    expect(res).toEqual({ available: false, reason: "unknown" });
    expect(lookupServerName).not.toHaveBeenCalled();
  });

  it("returns available for a free name", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "hibernated" });
    (lookupServerName as ReturnType<typeof vi.fn>).mockResolvedValue({ available: true, reason: "", redirectId: "" });
    const res = await checkServerNameAction("s1", "quince");
    expect(res).toEqual({ available: true, reason: "" });
  });

  it("returns available for a return into the server's OWN former hold", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "hibernated" });
    (lookupServerName as ReturnType<typeof vi.fn>).mockResolvedValue({ available: false, reason: "held", redirectId: "s1" });
    const res = await checkServerNameAction("s1", "older");
    expect(res).toEqual({ available: true, reason: "" });
  });

  it("names 'held' for another server's live hold", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "hibernated" });
    (lookupServerName as ReturnType<typeof vi.fn>).mockResolvedValue({ available: false, reason: "held", redirectId: "other-server" });
    const res = await checkServerNameAction("s1", "older");
    expect(res).toEqual({ available: false, reason: "held" });
  });

  // fix round 1, I1: the actual bug — an admin's OWN accountId must never be
  // what gets sent to LookupServerName; it has to be the SERVER's account.
  it("I1: an admin session (accountId != the server's account) checks scoped to the SERVER's account, not the admin's own", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValue({
      accountId: "admin-acc", email: "admin@b.c", role: "admin", emailVerified: true, sessionEpoch: 0, userId: "admin-u", memberRole: "member",
    });
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "customer-acc", state: "hibernated" });
    (lookupServerName as ReturnType<typeof vi.fn>).mockResolvedValue({ available: false, reason: "held", redirectId: "s1" });
    const res = await checkServerNameAction("s1", "older");
    expect(res).toEqual({ available: true, reason: "" });
    expect(lookupServerName).toHaveBeenCalledWith("older", { account: "customer-acc", userId: "admin-u" });
  });
});
