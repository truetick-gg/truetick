import { describe, it, expect, vi, beforeEach } from "vitest";

// Per-server member scope (ADR-0077, Task 8): createInviteAction grows a
// serverIds parameter for a "limited" invite's initial scope, and
// setMemberServersAction is the new owner-only action that replaces an
// existing limited member's scope wholesale.
//
// Mocking convention copied from test/network-actions.test.ts /
// test/admin-discount-action.test.ts (the brief's own mock snippet is a
// sketch — referencing outer `const foo = vi.fn()` from inside a vi.mock
// factory trips vitest's hoisting guard unless the name is "mock"-prefixed,
// and it omits the "server-only" stub that this repo's action tests always
// need): app/actions.ts imports @/lib/analytics and @/lib/api at module
// scope, and both `import "server-only"` — unmocked, that throws the moment
// @/app/actions is imported. Stubbing the "server-only" package itself
// covers every transitive importer, not just the ones under test.
vi.mock("server-only", () => ({}));

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc-1", email: "owner@x.y", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u-1", memberRole: "owner",
  })),
}));

vi.mock("@/lib/api", () => ({
  createInvite: vi.fn(),
  setMemberServers: vi.fn(),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) { super(msg); }
  },
}));

vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn(), delete: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

import { createInviteAction, setMemberServersAction } from "@/app/actions";
import { createInvite, setMemberServers, ApiError } from "@/lib/api";
import { requireSession } from "@/lib/session";
import { revalidatePath } from "next/cache";

const LIMITED_SESSION = {
  accountId: "acc-1", email: "m@x.y", role: "user", emailVerified: true,
  sessionEpoch: 0, userId: "u-1", memberRole: "limited",
};

describe("setMemberServersAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("passes the selected servers to the API", async () => {
    (setMemberServers as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await setMemberServersAction("u-2", ["srv-a"]);
    expect(r.error).toBeUndefined();
    expect(setMemberServers).toHaveBeenCalledWith({ account: "acc-1", userId: "u-1" }, "u-2", ["srv-a"]);
    expect(revalidatePath).toHaveBeenCalledWith("/dashboard/members");
  });

  it("passes an empty set through — clearing the scope is a valid replacement", async () => {
    (setMemberServers as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    const r = await setMemberServersAction("u-2", []);
    expect(r.error).toBeUndefined();
    expect(setMemberServers).toHaveBeenCalledWith({ account: "acc-1", userId: "u-1" }, "u-2", []);
  });

  it("refuses a non-owner before touching the API", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(LIMITED_SESSION);
    const r = await setMemberServersAction("u-2", ["srv-a"]);
    expect(r.error).toBe("Owner only");
    expect(setMemberServers).not.toHaveBeenCalled();
  });

  it("surfaces the backend's honest refusal text on ApiError (e.g. target is not a limited member)", async () => {
    (setMemberServers as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new (ApiError as any)(400, JSON.stringify({ message: "member is not limited" })),
    );
    const r = await setMemberServersAction("u-2", ["srv-a"]);
    expect(r.error).toBe("member is not limited");
  });

  it("falls back to a friendly error on a non-ApiError failure", async () => {
    (setMemberServers as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("network error"));
    const r = await setMemberServersAction("u-2", ["srv-a"]);
    expect(r.error).toBe("Could not update server access");
  });
});

describe("createInviteAction — per-server scope (ADR-0077)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("sends serverIds with a limited invite", async () => {
    (createInvite as ReturnType<typeof vi.fn>).mockResolvedValue({ token: "t" });
    const r = await createInviteAction("h@example.test", "limited", ["srv-a"]);
    expect(r.error).toBeUndefined();
    expect(r.token).toBe("t");
    expect(createInvite).toHaveBeenCalledWith({ account: "acc-1", userId: "u-1" }, "h@example.test", "limited", ["srv-a"]);
  });

  it("defaults serverIds to [] when the caller omits it (existing call sites keep compiling)", async () => {
    (createInvite as ReturnType<typeof vi.fn>).mockResolvedValue({ token: "t" });
    const r = await createInviteAction("h@example.test", "member");
    expect(r.error).toBeUndefined();
    expect(createInvite).toHaveBeenCalledWith({ account: "acc-1", userId: "u-1" }, "h@example.test", "member", []);
  });

  it("refuses a limited invite with no servers picked, without touching the API", async () => {
    const r = await createInviteAction("h@example.test", "limited", []);
    expect(r.error).toBe("Pick at least one server for a limited invite");
    expect(createInvite).not.toHaveBeenCalled();
  });

  it("refuses a non-owner before touching the API", async () => {
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce(LIMITED_SESSION);
    const r = await createInviteAction("h@example.test", "limited", ["srv-a"]);
    expect(r.error).toBe("Owner only");
    expect(createInvite).not.toHaveBeenCalled();
  });
});
