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
  moveToNodeWithRoom: vi.fn(),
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

import { moveToNodeWithRoomAction } from "@/app/actions";
import { moveToNodeWithRoom, getServer, ApiError } from "@/lib/api";

function mockApi(status: number, body: unknown) {
  (moveToNodeWithRoom as ReturnType<typeof vi.fn>).mockRejectedValue(
    new (ApiError as unknown as new (status: number, m: string) => Error)(status, JSON.stringify(body)),
  );
}

// The ownership pattern this action must copy EXACTLY from startServerAction
// (panel-security hard rule: the API does NOT scope id-keyed ops by account —
// the panel enforces it via getServerForSession + ownsOrAdmin).
describe("moveToNodeWithRoomAction — ownership", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("refuses a server the session does not own", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "someone-elses", accountId: "someone-elses-acc", state: "hibernated" });
    const res = await moveToNodeWithRoomAction("someone-elses");
    expect(res.error).toBe("Not your server");
    expect(moveToNodeWithRoom).not.toHaveBeenCalled();
  });

  it("calls the RPC and revalidates for the owner", async () => {
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "hibernated" });
    (moveToNodeWithRoom as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "hibernated", moving: false });
    const res = await moveToNodeWithRoomAction("s1");
    expect(res.error).toBeUndefined();
    expect(moveToNodeWithRoom).toHaveBeenCalledWith("s1", { account: "acc1", userId: "u1" });
  });
});

// fix round 1, IMPORTANT 2: the RPC no longer answers every refusal with one
// generic sentence — ownerMoveResolve (internal/api/ownermove.go) returns a
// SPECIFIC reason per case, at DIFFERENT HTTP statuses depending on the grpc
// code the reason carries (grpc-gateway's default mapping, same one
// startServerAction/restartServerAction already rely on for 429):
//   FailedPrecondition (already moving, the cooldown, a hard blocker) -> 400
//   ResourceExhausted (not hibernated, the OWN node freed up, no target node
//     right now) -> 429
//   Internal (no Mover configured — an operator gap, not a customer race) -> 500
// So unlike startServerAction (which hard-codes ONE 429 sentence because ITS
// 429 always means the same thing — node at capacity), this action cannot
// hard-code by status: three of ownerMoveResolve's reasons share the 429 the
// old code used to mean one specific thing. It surfaces apiMessage(e)
// regardless of status (mirrors resizeServerAction), so every reason reads
// correctly no matter which code it travels on.
describe("moveToNodeWithRoomAction — surfaces the API's own message", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    (getServer as ReturnType<typeof vi.fn>).mockResolvedValue({ id: "s1", accountId: "acc1", state: "hibernated" });
  });

  it("surfaces the 'already moving' message (FailedPrecondition -> 400)", async () => {
    mockApi(400, { code: 9, message: "this server is already moving to another machine" });
    const res = await moveToNodeWithRoomAction("s1");
    expect(res.error).toBe("this server is already moving to another machine");
  });

  it("surfaces the 'own machine has room again' message when the offer no longer stands (ResourceExhausted -> 429)", async () => {
    mockApi(429, { code: 8, message: "this server's own machine has room again — no move is needed" });
    const res = await moveToNodeWithRoomAction("s1");
    expect(res.error).toContain("no move is needed");
  });

  it("surfaces the 'no node has room' message (ResourceExhausted -> 429)", async () => {
    mockApi(429, { code: 8, message: "no node in your region currently has room for this server — try again shortly" });
    const res = await moveToNodeWithRoomAction("s1");
    expect(res.error).toBe("no node in your region currently has room for this server — try again shortly");
  });

  it("surfaces the operator-misconfiguration message (Internal -> 500)", async () => {
    mockApi(500, { code: 13, message: "node move is not configured" });
    const res = await moveToNodeWithRoomAction("s1");
    expect(res.error).toBe("node move is not configured");
  });

  it("falls back to a generic message when the body carries no message", async () => {
    mockApi(400, "not json");
    const res = await moveToNodeWithRoomAction("s1");
    expect(res.error).toBeTruthy();
    expect(res.error).not.toContain("undefined");
  });
});
