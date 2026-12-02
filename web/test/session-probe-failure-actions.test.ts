import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import type { getUserSecurity } from "@/lib/api";

// pnl-02: the server page's background polls — Console (getServerLogsAction,
// every 3 s) and Players (getServerPlayersAction, every 5 s) — logged the
// owner out whenever the session probe itself failed (a control-plane restart
// on a deploy, a timeout): revalidate() deleted the cookie on ANY probe error,
// and that Set-Cookie went out even when the action swallowed the redirect.
// Now a probe that can't be read throws SessionCheckUnavailable and keeps the
// cookie: polls answer { error } and keep their last state, a mutation still
// refuses to run (fail closed), and a DEFINITIVE verdict (epoch moved) still
// ends the session. Real requireSession, mocked probe.

vi.mock("server-only", () => ({}));

const cookieStore = { get: vi.fn(), delete: vi.fn(), set: vi.fn() };
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => cookieStore) }));

const RedirectError = class extends Error {};
vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => {
    throw new RedirectError(`redirect:${to}`);
  }),
  notFound: vi.fn(() => {
    throw new Error("notFound");
  }),
}));
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));

const api = {
  // Typed against the real signature (memberRole is a required key).
  getUserSecurity: vi.fn<typeof getUserSecurity>(),
  getServer: vi.fn(async () => ({
    id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "running",
  })),
  adminListServers: vi.fn(async () => []),
  getServerLogs: vi.fn(async () => ({ lines: ["[Server thread/INFO]: Done"], cursor: "c1" })),
  getServerPlayers: vi.fn(async () => ({
    whitelist: [], ops: [], banned: [], bannedIps: [], online: [], whitelistEnforced: false, running: true,
  })),
  adminGetServerLogs: vi.fn(async () => ({ lines: [], cursor: "" })),
  startServer: vi.fn(async () => ({})),
  stopServer: vi.fn(async () => ({})),
  restartServer: vi.fn(async () => ({})),
  listMyAccounts: vi.fn(async () => [{ accountId: "acc2", name: "friends", role: "member", frozen: false }]),
  resendVerification: vi.fn(async () => undefined),
  acceptInvite: vi.fn(async () => ({ accountId: "acc2", role: "member" })),
  ApiError: class ApiError extends Error {
    constructor(public status: number, msg: string) {
      super(msg);
    }
  },
};
vi.mock("@/lib/api", () => api);

async function setCookie(epoch: number, role = "user") {
  const { createSession } = await import("@/lib/session");
  cookieStore.get.mockReturnValue({ value: createSession("acc1", "a@x.com", role, true, epoch, "u1", "owner") });
}
// The deploy case: controlplane is being recreated, 127.0.0.1:8080 refuses.
const probeDown = () => api.getUserSecurity.mockRejectedValue(new TypeError("fetch failed"));
const probeOk = (epoch: number, role = "user") =>
  api.getUserSecurity.mockResolvedValue({ role, sessionEpoch: epoch, memberRole: "owner" });

describe("background polls survive a session probe that cannot be read (pnl-02)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("Console poll: answers { error } and keeps the cookie", async () => {
    await setCookie(100);
    probeDown();
    const { getServerLogsAction } = await import("@/app/actions");
    const r = await getServerLogsAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.getServerLogs).not.toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  it("Players poll: resolves with { error } instead of throwing, and keeps the cookie", async () => {
    await setCookie(100);
    probeDown();
    const { getServerPlayersAction } = await import("@/app/actions");
    const r = await getServerPlayersAction("s1");
    expect(r.error).toBeTruthy();
    expect(r.lists).toBeUndefined();
    expect(api.getServerPlayers).not.toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  // The server lookup sat outside the try too: a 5xx from GetServer rejected
  // the poller's tick() instead of answering { error }.
  it("Players poll: a failed server lookup resolves with { error } instead of rejecting", async () => {
    await setCookie(100);
    probeOk(100);
    api.getServer.mockRejectedValueOnce(new api.ApiError(500, "internal error"));
    const { getServerPlayersAction } = await import("@/app/actions");
    const r = await getServerPlayersAction("s1");
    expect(r.error).toBeTruthy();
    expect(api.getServerPlayers).not.toHaveBeenCalled();
  });

  it("Players poll: a stale epoch still ends the session (definitive verdict)", async () => {
    await setCookie(100);
    probeOk(101); // password changed on another device
    const { getServerPlayersAction } = await import("@/app/actions");
    await expect(getServerPlayersAction("s1")).rejects.toThrow(/redirect:\/login/);
    expect(cookieStore.delete).toHaveBeenCalled();
    expect(api.getServerPlayers).not.toHaveBeenCalled();
  });

  // AdminLogTail documents this action as never throwing ({ error } on any
  // transient failure) — a probe that can't be read is one.
  it("admin log poll: answers { error } and keeps the cookie", async () => {
    await setCookie(100, "admin");
    probeDown();
    const { adminServerLogsAction } = await import("@/app/actions");
    const r = await adminServerLogsAction("s1", "");
    expect(r.error).toBeTruthy();
    expect(api.adminGetServerLogs).not.toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });
});

// Start/Stop/Restart still fail closed (nothing runs) — but they now ANSWER
// { error } instead of throwing. They are clicked from the server page, which
// during an outage keeps showing the last good read (lib/serverViewCache.ts)
// with unsaved Settings / editor text on it; a throw sent the whole page to
// app/dashboard/error.tsx and unmounted that work (whole-branch review of the
// stale fallback, finding I2). ServerControls shows the error inline.
describe("power actions fail closed without throwing when the probe cannot be read", () => {
  beforeEach(() => vi.clearAllMocks());

  it.each([
    ["startServerAction", "startServer"],
    ["stopServerAction", "stopServer"],
    ["restartServerAction", "restartServer"],
  ] as const)("%s answers the session-check error, runs nothing, keeps the cookie", async (action, apiFn) => {
    await setCookie(100);
    probeDown();
    const actions = await import("@/app/actions");
    const { SESSION_CHECK_MESSAGE } = await import("@/lib/session-check");
    await expect(actions[action]("s1")).resolves.toEqual({ error: SESSION_CHECK_MESSAGE });
    expect(api[apiFn]).not.toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });
});

describe("power actions answer an error when the server read fails transiently", () => {
  beforeEach(() => { vi.clearAllMocks(); vi.spyOn(console, "error").mockImplementation(() => {}); });
  afterEach(() => { vi.mocked(console.error).mockRestore(); });

  it.each([
    ["startServerAction", "startServer"],
    ["stopServerAction", "stopServer"],
    ["restartServerAction", "restartServer"],
  ] as const)("%s: a 503 on the server read is an inline error, not a throw", async (action, apiFn) => {
    await setCookie(100);
    probeOk(100);
    api.getServer.mockRejectedValueOnce(new api.ApiError(503, "unavailable"));
    const actions = await import("@/app/actions");
    await expect(actions[action]("s1")).resolves.toEqual({ error: "Can't reach TrueTick right now. Try again in a moment." });
    expect(api[apiFn]).not.toHaveBeenCalled();
  });
});

// These three are called from OUTSIDE app/dashboard/error.tsx: AccountMenu
// (the navbar) and ResendVerifyControl (the verify banner) render in the
// dashboard LAYOUT, AcceptInvite on /invite. A thrown SessionCheckUnavailable
// would take the whole panel down to the root boundary; each caller already
// renders { error } inline, so that is what they answer — still refusing.
describe("actions called from outside the dashboard error boundary answer { error }", () => {
  beforeEach(() => vi.clearAllMocks());

  it("switchAccountAction: switches nothing, keeps the cookie", async () => {
    await setCookie(100);
    probeDown();
    const { switchAccountAction } = await import("@/app/actions");
    const { SESSION_CHECK_MESSAGE } = await import("@/lib/session-check");
    const r = await switchAccountAction("acc2");
    expect(r.error).toBe(SESSION_CHECK_MESSAGE);
    expect(api.listMyAccounts).not.toHaveBeenCalled();
    expect(cookieStore.set).not.toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  it("switchAccountAction: a stale epoch still ends the session", async () => {
    await setCookie(100);
    probeOk(101);
    const { switchAccountAction } = await import("@/app/actions");
    await expect(switchAccountAction("acc2")).rejects.toThrow(/redirect:\/login/);
    expect(cookieStore.set).not.toHaveBeenCalled();
    expect(cookieStore.delete).toHaveBeenCalled();
  });

  it("resendVerificationAction: sends nothing, keeps the cookie", async () => {
    await setCookie(100);
    probeDown();
    const { resendVerificationAction } = await import("@/app/actions");
    const { SESSION_CHECK_MESSAGE } = await import("@/lib/session-check");
    const r = await resendVerificationAction();
    expect(r.error).toBe(SESSION_CHECK_MESSAGE);
    expect(r.ok).toBeUndefined();
    expect(api.resendVerification).not.toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });

  it("acceptInviteAction: accepts nothing, keeps the cookie", async () => {
    await setCookie(100);
    probeDown();
    const { acceptInviteAction } = await import("@/app/actions");
    const { SESSION_CHECK_MESSAGE } = await import("@/lib/session-check");
    const r = await acceptInviteAction("tok");
    expect(r.error).toBe(SESSION_CHECK_MESSAGE);
    expect(r.accountId).toBeUndefined();
    expect(api.acceptInvite).not.toHaveBeenCalled();
    expect(cookieStore.set).not.toHaveBeenCalled();
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });
});

// Call sites on the server page that cannot absorb a throw either:
// ServerSettings.handleSave awaits the three saves with no try (a throw left
// "Saving…" stuck and the edits unsaved, with no word why), and Databases /
// Schedules / Worlds read their first load with a bare .then (a throw left the
// tab on "Loading…"). Each already renders { error }.
describe("actions whose callers cannot absorb a throw answer { error }", () => {
  beforeEach(() => vi.clearAllMocks());

  it.each([
    ["setServerMotdAction (settings save)", async (a: typeof import("@/app/actions")) => a.setServerMotdAction("s1", "hello")],
    ["setServerPropertiesAction (settings save)", async (a: typeof import("@/app/actions")) => a.setServerPropertiesAction("s1", { pvp: "true" }, 0)],
    ["setServerAlertWebhookAction (settings save)", async (a: typeof import("@/app/actions")) => a.setServerAlertWebhookAction("s1", "")],
    ["getServerDatabaseAction (Databases' first load)", async (a: typeof import("@/app/actions")) => a.getServerDatabaseAction("s1")],
    ["listSchedulesAction (Schedules' first load)", async (a: typeof import("@/app/actions")) => a.listSchedulesAction("s1")],
    ["listServerWorldsAction (Worlds' first load)", async (a: typeof import("@/app/actions")) => a.listServerWorldsAction("s1")],
  ])("%s: answers the readable error, does nothing, keeps the cookie", async (_label, invoke) => {
    await setCookie(100);
    probeDown();
    const actions = await import("@/app/actions");
    const { SESSION_CHECK_MESSAGE } = await import("@/lib/session-check");
    const r = await invoke(actions);
    expect(r.error).toBe(SESSION_CHECK_MESSAGE);
    expect(api.getServer).not.toHaveBeenCalled(); // stopped at the session gate
    expect(cookieStore.delete).not.toHaveBeenCalled();
  });
});

// Review M2: the gate this branch rewrote (powerTarget) keeps every refusal —
// nothing here may reach the start/stop/restart API.
describe("power actions keep their refusals (powerTarget)", () => {
  beforeEach(() => vi.clearAllMocks());
  const ACTIONS = [
    ["startServerAction", "startServer"],
    ["stopServerAction", "stopServer"],
    ["restartServerAction", "restartServer"],
  ] as const;

  it.each(ACTIONS)("%s: another account's server is refused", async (action, apiFn) => {
    await setCookie(100);
    probeOk(100);
    api.getServer.mockResolvedValueOnce({ id: "s1", accountId: "someone-else", hostname: "h", container: "c", addr: "", state: "running" });
    const actions = await import("@/app/actions");
    await expect(actions[action]("s1")).resolves.toEqual({ error: "Not your server" });
    expect(api[apiFn]).not.toHaveBeenCalled();
  });

  it.each(ACTIONS)("%s: a 404 still throws (not an outage)", async (action, apiFn) => {
    await setCookie(100);
    probeOk(100);
    api.getServer.mockRejectedValueOnce(new api.ApiError(404, "not found"));
    const actions = await import("@/app/actions");
    await expect(actions[action]("s1")).rejects.toMatchObject({ status: 404 });
    expect(api[apiFn]).not.toHaveBeenCalled();
  });

  it.each(ACTIONS)("%s: a refused connection is the unreachable error", async (action, apiFn) => {
    await setCookie(100);
    probeOk(100);
    api.getServer.mockRejectedValueOnce(new TypeError("fetch failed"));
    const spy = vi.spyOn(console, "error").mockImplementation(() => {});
    const actions = await import("@/app/actions");
    await expect(actions[action]("s1")).resolves.toEqual({ error: "Can't reach TrueTick right now. Try again in a moment." });
    expect(api[apiFn]).not.toHaveBeenCalled();
    spy.mockRestore();
  });

  it("a bug in reading the server is not reported as an outage, and is logged", async () => {
    await setCookie(100);
    probeOk(100);
    api.getServer.mockRejectedValueOnce(new SyntaxError("Unexpected token < in JSON"));
    const spy = vi.spyOn(console, "error").mockImplementation(() => {});
    const { startServerAction } = await import("@/app/actions");
    await expect(startServerAction("s1")).resolves.toEqual({ error: "Couldn't load this server. Try again in a moment." });
    expect(spy).toHaveBeenCalled();
    expect(api.startServer).not.toHaveBeenCalled();
    spy.mockRestore();
  });
});
