import { describe, it, expect, vi, beforeEach } from "vitest";

// deleteServerAction used to swallow every API error into "Could not delete —
// try again in a moment". A delete the API REFUSES (a proxy that anchors a
// network, a server mid-move) never succeeds on retry, so the customer kept
// retrying (quince, 2026-10-30). Refusals now carry the API's own reason;
// only genuine failures keep the retry hint.

vi.mock("server-only", () => ({}));

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
}));

vi.mock("@/lib/api", () => ({
  deleteServer: vi.fn(),
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "hibernated",
  })),
  adminListServers: vi.fn(async () => []),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) { super(msg); }
  },
}));

vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn(), delete: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { deleteServerAction } from "@/app/actions";
import { deleteServer, ApiError } from "@/lib/api";
import { redirect } from "next/navigation";

const refuse = (status: number, message: string) =>
  (deleteServer as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
    new (ApiError as any)(status, JSON.stringify({ code: 9, message })),
  );

describe("deleteServerAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("a refusal (400 FailedPrecondition) shows the API's reason, not 'try again'", async () => {
    refuse(400, "this proxy anchors a network; delete the network first");
    const r = await deleteServerAction("s1");
    expect(r.error).toBe("this proxy anchors a network; delete the network first");
    expect(redirect).not.toHaveBeenCalled();
  });

  it("a 403 refusal shows the API's reason", async () => {
    refuse(403, "owner only");
    const r = await deleteServerAction("s1");
    expect(r.error).toBe("owner only");
  });

  it("a 5xx keeps the retry hint and never leaks the internal message", async () => {
    refuse(500, "internal error");
    const r = await deleteServerAction("s1");
    expect(r.error).toBe("Could not delete. Try again in a moment.");
  });

  it("a non-API failure keeps the retry hint", async () => {
    (deleteServer as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("fetch failed"));
    const r = await deleteServerAction("s1");
    expect(r.error).toBe("Could not delete. Try again in a moment.");
  });

  it("success redirects to the dashboard", async () => {
    (deleteServer as ReturnType<typeof vi.fn>).mockResolvedValueOnce(undefined);
    await deleteServerAction("s1");
    expect(redirect).toHaveBeenCalledWith("/dashboard");
  });
});
