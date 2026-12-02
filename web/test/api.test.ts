import { describe, it, expect, vi, afterEach } from "vitest";

// `lib/api` starts with `import "server-only"`, which throws outside a server
// context. Stub it so the module can be imported under vitest (per the plan).
vi.mock("server-only", () => ({}));

import { getServerMetrics, getPublicServerStatus, listServers, topUp, getWallet, listLedger, createServer, deleteServer, runCommand, listFiles, writeFile, createFile, listBackups, createBackup, getCapacity, getServerCapacity, getFleetStats, fits, freeSlots, adminListServers, adminListAccounts, adminGetServer, adminServerTimeline, adminServerMetrics, adminGetServerLogs, getRegions, getServer, renamePath, mkdir, copyPath, getServerPlayers, setWhitelistEntry, kickPlayer, listServerSchedules, createSchedule, deleteSchedule, setScheduleEnabled, getServerDatabase, createServerDatabase, listServerWorlds, setActiveWorld, deleteServerWorld, getFreeUsage, getFreeAvailability, listMyAccounts, adminResizeServerRam, adminServerPower, adminSetServerPlan, adminSetServerVersion, adminSetAccountFrozen, adminAnalytics, getServerBuild, getServerTickHistory, createNetwork, deleteNetwork, listNetworks, attachServerToNetwork, detachServerFromNetwork, attachProxyToNetwork, listAttachableProxies, setNetworkAuthMode, getAccountLimits, adminSetAccountMaxServers, statPath, getUserSecurity, getEarnStatus, listContributions, submitContribution, adminListContributions, adminReviewContribution } from "@/lib/api";

// Pull the headers object off a recorded fetch call so tests can assert which
// account the helper asserted via x-account-id.
function headers(call: any[]): Record<string, string> {
  return (call[1] as RequestInit).headers as Record<string, string>;
}

function mockFetch(status: number, body: unknown) {
  return vi.fn().mockResolvedValue({
    ok: status >= 200 && status < 300, status,
    json: async () => body, text: async () => JSON.stringify(body),
  });
}
afterEach(() => vi.restoreAllMocks());

describe("api client", () => {
  // Final-fix item 3: nothing pinned "the panel never sets x-actor-kind".
  // internal/api/caller.go's `if actorKind(ctx) == actorKindAccount { return
  // nil }` is an unconditional allow at ANY minRole on the shared service-key
  // path (which is the panel) — the server TRUSTS this header from the panel
  // exactly like x-account-id and x-user-id. One stray header in cp()'s block,
  // or a helper's `init.headers` accidentally carrying it (init is spread
  // AFTER the caller headers below, so it can override them), would silently
  // restore the exact "missing acting user = owner" bug this branch closed,
  // with every other test still green. cp() must never emit x-actor-kind for
  // a panel call — the panel always acts as a specific user, never as
  // "the whole account".
  it("never emits x-actor-kind for a scoped helper or for getUserSecurity", async () => {
    const f = mockFetch(200, { servers: [] });
    vi.stubGlobal("fetch", f);
    await listServers({ account: "acct1", userId: "user1" });
    const h = headers(f.mock.calls[0]);
    expect(h["x-actor-kind"]).toBeUndefined();

    const fu = mockFetch(200, { role: "user", sessionEpoch: "0", memberRole: "owner" });
    vi.stubGlobal("fetch", fu);
    await getUserSecurity("user1", "acct1");
    const hu = headers(fu.mock.calls[0]);
    expect(hu["x-actor-kind"]).toBeUndefined();
  });
  // cp()'s header block (this is what Task 4/5 depend on): x-user-id is
  // emitted whenever caller.userId is truthy, independent of x-account-id.
  // getUserSecurity is the one caller that runs with NO trusted account yet
  // (revalidate(), before an account context exists) — account: "" must never
  // emit x-account-id, while userId still must.
  it("emits x-user-id for a scoped helper, and omits x-account-id (but keeps x-user-id) for getUserSecurity's empty account", async () => {
    const f = mockFetch(200, { servers: [] });
    vi.stubGlobal("fetch", f);
    await listServers({ account: "acct1", userId: "user1" });
    const h = headers(f.mock.calls[0]);
    expect(h["x-account-id"]).toBe("acct1");
    expect(h["x-user-id"]).toBe("user1");

    const fu = mockFetch(200, { role: "user", sessionEpoch: "0", memberRole: "owner" });
    vi.stubGlobal("fetch", fu);
    await getUserSecurity("user1", "acct1");
    const hu = headers(fu.mock.calls[0]);
    expect(hu["x-account-id"]).toBeUndefined();
    expect(hu["x-user-id"]).toBe("user1");
    // accountId travels as a QUERY PARAMETER (UserSecurity is self-gated on
    // x-user-id, never on x-account-id / requireCaller).
    expect(fu.mock.calls[0][0] as string).toContain("account_id=acct1");
  });

  it("unwraps the servers array and scopes by account", async () => {
    const f = mockFetch(200, { servers: [{ id: "s1", state: "running" }] });
    vi.stubGlobal("fetch", f);
    const s = await listServers({ account: "acct1", userId: "user-1" });
    expect(s).toHaveLength(1);
    expect(s[0].id).toBe("s1");
    expect(f.mock.calls[0][0]).toContain("account_id=acct1");
  });
  it("posts amountMicros on top-up scoped to the account", async () => {
    const f = mockFetch(200, { accountId: "acct1", balanceMicros: 5_000_000 });
    vi.stubGlobal("fetch", f);
    const w = await topUp({ account: "acct1", userId: "user-1" }, 5_000_000);
    expect(w.balanceMicros).toBe(5_000_000);
    const call = f.mock.calls[0];
    expect(call[0]).toContain("/v1/accounts/acct1/wallet:topup");
    expect(JSON.parse((call[1] as RequestInit).body as string)).toEqual({ amountMicros: 5_000_000 });
  });
  it("throws on non-2xx", async () => {
    vi.stubGlobal("fetch", mockFetch(500, "boom"));
    await expect(listServers({ account: "acct1", userId: "user-1" })).rejects.toThrow();
  });
  it("coerces int64 string fields (proto3 JSON) to numbers", async () => {
    // proto3 JSON encodes int64 as a string — the client must return numbers.
    const fw = mockFetch(200, { accountId: "acct1", balanceMicros: "5000000" });
    vi.stubGlobal("fetch", fw);
    const w = await getWallet({ account: "acct1", userId: "user-1" });
    expect(w.balanceMicros).toBe(5_000_000);
    expect(typeof w.balanceMicros).toBe("number");
    expect(fw.mock.calls[0][0]).toContain("/v1/accounts/acct1/wallet");

    vi.stubGlobal("fetch", mockFetch(200, {
      entries: [{ id: "2", accountId: "acct1", ts: "t", amountMicros: "-300000", kind: "accrual" }],
    }));
    const l = await listLedger({ account: "acct1", userId: "user-1" });
    expect(l[0].amountMicros).toBe(-300_000);
    expect(l[0].id).toBe(2);
  });
  it("runCommand POSTs the command with prefer_console and returns output + delivery", async () => {
    const f = mockFetch(200, { output: "Set the time to 1000", delivery: "console" });
    vi.stubGlobal("fetch", f);
    const out = await runCommand("s1", "time set day", { account: "owner1", userId: "user-1" });
    expect(out).toEqual({ output: "Set the time to 1000", delivery: "console" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1:command");
    // prefer_console: true is the panel's opt-in — the public API/SDK/CLI/MCP
    // callers of this same endpoint omit it and keep the synchronous RCON reply.
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ command: "time set day", prefer_console: true });
  });
  it("createServer sends type/version and deleteServer DELETEs", async () => {
    const f = mockFetch(200, { id: "s1", state: "hibernated", accountId: "a", type: "PURPUR", version: "1.21.1" });
    vi.stubGlobal("fetch", f);
    await createServer({ id: "s1", hostname: "h", container: "mc_s1", addr: "", ramMb: 4096, accountId: "a", type: "PURPUR", version: "1.21.1" }, { account: "a", userId: "user-1" });
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.type).toBe("PURPUR");
    expect(body.version).toBe("1.21.1");

    const fd = mockFetch(200, {});
    vi.stubGlobal("fetch", fd);
    await deleteServer("s1", { account: "owner1", userId: "user-1" });
    expect(fd.mock.calls[0][0]).toContain("/v1/servers/s1");
    expect((fd.mock.calls[0][1] as RequestInit).method).toBe("DELETE");
  });
  it("listFiles GETs with path; writeFile POSTs base64 content", async () => {
    const fl = mockFetch(200, { entries: [{ name: "server.properties", isDir: false, size: "7" }] });
    vi.stubGlobal("fetch", fl);
    const es = await listFiles("s1", "world", { account: "owner1", userId: "user-1" });
    expect(es[0].name).toBe("server.properties");
    expect(fl.mock.calls[0][0]).toContain("/v1/servers/s1/files?path=world");

    const fw = mockFetch(200, {});
    vi.stubGlobal("fetch", fw);
    await writeFile("s1", "server.properties", "motd=hi", { account: "owner1", userId: "user-1" });
    const body = JSON.parse((fw.mock.calls[0][1] as RequestInit).body as string);
    expect(body.path).toBe("server.properties");
    expect(Buffer.from(body.content, "base64").toString()).toBe("motd=hi");
  });
  it("carries modTime and reads an absent one as 0", async () => {
    // proto3 JSON drops zero-valued fields, and a node older than the S1
    // rollout sends no mod_time at all. Both must land on 0 — the panel
    // renders that as "—", never as 1970.
    const f = mockFetch(200, { entries: [
      { name: "a.txt", size: "3", modTime: "1700000000" },
      { name: "b.txt", size: "4" },
    ] });
    vi.stubGlobal("fetch", f);
    const es = await listFiles("s1", "", { account: "acct1", userId: "user-1" });
    expect(es[0].modTime).toBe(1700000000);
    expect(es[1].modTime).toBe(0);
  });
  it("converts StatPath int64 strings to numbers and keeps truncated", async () => {
    // proto3 JSON encodes int64 as a STRING; a raw pass-through would put
    // "12" into arithmetic and render "12 files, 3 folders, NaN".
    const f = mockFetch(200, { files: "12", dirs: "3", bytes: "4096", truncated: true });
    vi.stubGlobal("fetch", f);
    const s = await statPath("s1", "plugins", { account: "acct1", userId: "user-1" });
    expect(s).toEqual({ files: 12, dirs: 3, bytes: 4096, truncated: true });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/file/stat?path=plugins");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
  });
  it("reads an absent count as 0, not NaN", async () => {
    // A node that answered with an empty subtree omits zero-valued fields
    // entirely (proto3 JSON drops defaults).
    const f = mockFetch(200, {});
    vi.stubGlobal("fetch", f);
    expect(await statPath("s1", "", { account: "acct1", userId: "user-1" })).toEqual({ files: 0, dirs: 0, bytes: 0, truncated: false });
  });
  it("getCapacity coerces fields; fits/freeSlots compute", async () => {
    const f = mockFetch(200, { coresUsable: 13, coresUsed: 12, ramUsableMb: "100000", ramUsedMb: "8192", activeServers: 12, cpusPerServer: 1 });
    vi.stubGlobal("fetch", f);
    const cap = await getCapacity({ account: "acct1", userId: "user-1" });
    expect(cap.ramUsableMb).toBe(100000);
    expect(cap.coresUsed).toBe(12);
    expect(fits(cap, 2048)).toBe(true);   // 12+1<=13 and 8192+2048<=100000
    const full = { ...cap, coresUsed: 13 };
    expect(fits(full, 2048)).toBe(false);  // 13+1 > 13 cores
    const ramFull = { ...cap, ramUsedMb: 99000 };
    expect(fits(ramFull, 2048)).toBe(false); // 99000+2048 > 100000 ram
    expect(freeSlots(cap)).toBe(1);          // floor((13-12)/1)
  });
  // Fix-round-1 (task-9 review, Critical): getCapacity used to omit the
  // account entirely, so the control-plane's per-account cap override
  // (accounts.max_servers) was never reachable from the panel — an
  // overridden account's own "New server" page showed the global default
  // cap instead of its own, higher one. This is the regression test for
  // exactly that hole: it fails red if the header is ever dropped again,
  // where the Go test suite cannot catch it (Go tests inject the account
  // straight into gRPC metadata and never exercise this fetch at all).
  it("getCapacity asserts the caller's account via x-account-id", async () => {
    const f = mockFetch(200, { coresUsable: 5, coresUsed: 0, maxServersPerAccount: 8 });
    vi.stubGlobal("fetch", f);
    const cap = await getCapacity({ account: "acc-net", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/capacity");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acc-net");
    expect(cap.maxServersPerAccount).toBe(8);
  });
  // The Start gate must ask the node the SERVER lives on, not the control node
  // (prod incident 2026-08-12: a server on eu-3 was told "at capacity" because
  // na-1 was full). The route is server-scoped, so it carries x-account-id.
  it("getServerCapacity hits the server-scoped route and asserts the owner", async () => {
    const f = mockFetch(200, { coresUsable: 6.5, coresUsed: 4, ramUsableMb: "59488", ramUsedMb: "43008", activeServers: 2, cpusPerServer: 1, cpuTiers: [{ ramMb: "16384", cpus: 2 }] });
    vi.stubGlobal("fetch", f);
    const cap = await getServerCapacity("true", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/true/capacity");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(cap.coresUsed).toBe(4);
    expect(cap.ramUsedMb).toBe(43008);
    // The incident's real numbers: 16 GB costs 2 cores, and 4+2 <= 6.5 on eu-3.
    expect(fits(cap, 16384)).toBe(true);
    // ...while the control node's numbers that day (5.0/6.5) refuse it — which
    // is exactly what the owner was shown.
    expect(fits({ ...cap, coresUsed: 5, ramUsedMb: 40960 }, 16384)).toBe(false);
  });
  it("getFleetStats coerces fields", async () => {
    const f = mockFetch(200, { activeServers: 2, liveSamples: 2, avgTps: 19.5, minTps: 19, coresUsable: 5, coresUsed: 2, cpusPerServer: 1 });
    vi.stubGlobal("fetch", f);
    const s = await getFleetStats();
    expect(s.avgTps).toBe(19.5);
    expect(s.activeServers).toBe(2);
    expect(f.mock.calls[0][0]).toContain("/v1/fleet-stats");
  });
  it("createBackup POSTs; listBackups maps fields", async () => {
    const fc = mockFetch(200, { id: "b1", serverId: "s1", createdAt: "2026-06-06T00:00:00Z", sizeBytes: "1024" });
    vi.stubGlobal("fetch", fc);
    const b = await createBackup("s1", { account: "owner1", userId: "user-1" });
    expect(b.id).toBe("b1");
    expect(b.sizeBytes).toBe(1024);
    expect(fc.mock.calls[0][0]).toContain("/v1/servers/s1/backups");

    const fl = mockFetch(200, { backups: [
      { id: "b2", serverId: "s1", createdAt: "t", sizeBytes: "1024", kind: "preop", reason: "version-change" },
      { id: "b1", serverId: "s1", createdAt: "t", sizeBytes: "1024", kind: "auto" },
    ] });
    vi.stubGlobal("fetch", fl);
    const list = await listBackups("s1", { account: "owner1", userId: "user-1" });
    expect(list).toHaveLength(2);
    expect(list[0].sizeBytes).toBe(1024);
    // Backup kind (R-N4 B1): the mapper must carry it, or the panel's label
    // never shows — proto3 JSON omits an empty reason, so it stays undefined.
    expect(list[0].kind).toBe("preop");
    expect(list[0].reason).toBe("version-change");
    expect(list[1].kind).toBe("auto");
    expect(list[1].reason).toBeUndefined();
  });

  // Task 5: GetServerBuild — the panel's honest-build display.
  it("getServerBuild GETs /v1/servers/{id}/build scoped to the owner account", async () => {
    const f = mockFetch(200, { installedBuild: "132", latestBuild: "141", updateAvailable: true });
    vi.stubGlobal("fetch", f);
    const b = await getServerBuild("s1", { account: "owner1", userId: "user-1" });
    expect(b.installedBuild).toBe("132");
    expect(b.latestBuild).toBe("141");
    expect(b.updateAvailable).toBe(true);
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/build");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
  });

  // Honesty invariant: grpc-gateway's proto3 JSON omits zero-value fields
  // (empty string, false) entirely. A vendor-unknown response arrives as just
  // {installedBuild: "132"} — the client must default the missing fields to
  // "" / false, never invent a claim from their absence.
  it("getServerBuild defaults latestBuild/updateAvailable to empty/false when omitted (vendor unknown)", async () => {
    const f = mockFetch(200, { installedBuild: "132" });
    vi.stubGlobal("fetch", f);
    const b = await getServerBuild("s1", { account: "owner1", userId: "user-1" });
    expect(b.installedBuild).toBe("132");
    expect(b.latestBuild).toBe("");
    expect(b.updateAvailable).toBe(false);
  });

  // getServerTickHistory (Task 7/10) — mirrors getServerMetrics' own
  // per-field test above (this file's convention for a mapper carrying a
  // silent-drop risk): every field on the wire gets its own assertion so a
  // regression in any one of them can't hide behind the others passing.
  it("getServerTickHistory GETs /v1/servers/{id}/tick-history?hours=N scoped to the owner, and maps every TickMinute field", async () => {
    const f = mockFetch(200, {
      hours: 24,
      minutes: [
        { minute: "2026-07-31T18:00:00Z", tps: 19.8, msptMean: 11.2, msptP95: 13.5, players: 3, lagging: true, samples: 12 },
      ],
    });
    vi.stubGlobal("fetch", f);
    const h = await getServerTickHistory("s1", 24, { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/tick-history?hours=24");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(h.hours).toBe(24);
    expect(h.minutes).toHaveLength(1);
    const m = h.minutes[0];
    expect(m.minute).toBe("2026-07-31T18:00:00Z");
    expect(m.tps).toBe(19.8);
    expect(m.msptMean).toBe(11.2);
    expect(m.msptP95).toBe(13.5);
    expect(m.players).toBe(3);
    expect(m.lagging).toBe(true);
    expect(m.samples).toBe(12);
  });

  // The one line load-bearing between an absent tail and a fabricated zero
  // (see api.ts's TickMinute doc, and TickChart's whole reason for
  // being): a NULL/omitted msptP95 must map to `undefined`, never to `num()`
  // coercing it to 0 — a chart plotting that 0 would draw a perfectly smooth
  // minute where the core reported nothing at all.
  it("getServerTickHistory maps a NULL msptP95 to undefined, never to a fabricated 0", async () => {
    const f = mockFetch(200, {
      hours: 24,
      minutes: [
        { minute: "2026-07-31T18:00:00Z", tps: 19.8, msptMean: 11.2, msptP95: null, players: 3, lagging: false, samples: 12 },
      ],
    });
    vi.stubGlobal("fetch", f);
    const h = await getServerTickHistory("s1", 24, { account: "owner1", userId: "user-1" });
    expect(h.minutes[0].msptP95).toBeUndefined();
  });

  // x-account-id is how the API verifies the caller (account-scoping hardening).
  it("server-scoped helper sends x-account-id = the OWNER account", async () => {
    // runCommand is server-scoped: the panel passes the SERVER OWNER's account so
    // both a normal owner and an admin override satisfy x-account-id == owner.
    const f = mockFetch(200, { output: "ok" });
    vi.stubGlobal("fetch", f);
    await runCommand("s1", "list", { account: "owner-acct", userId: "user-1" });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner-acct");
  });
  it("account-scoped helper sends x-account-id = the account being operated on", async () => {
    const f = mockFetch(200, { accountId: "acct1", balanceMicros: "0" });
    vi.stubGlobal("fetch", f);
    await getWallet({ account: "acct1", userId: "user-1" });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
  });
  it("admin helper sends x-account-id = the admin's session account (API checks role)", async () => {
    const f = mockFetch(200, { servers: [] });
    vi.stubGlobal("fetch", f);
    await adminListServers({ account: "admin-acct", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/admin/servers");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin-acct");
  });
  it("adminListServers maps live tick metrics and defaults them when absent", async () => {
    const f = mockFetch(200, { servers: [
      { server: { id: "a", hostname: "h1", state: "running", updatedAt: "2026-07-10T00:00:00Z" }, ownerEmail: "u@x", tps: 12.4, mspt: 55, players: 2, live: true, statsTs: "2026-07-10T00:00:00Z" },
      { server: { id: "b", hostname: "h2", state: "running" }, ownerEmail: "" },
    ] });
    vi.stubGlobal("fetch", f);
    const rows = await adminListServers({ account: "admin1", userId: "user-1" });
    expect(rows[0].live).toBe(true);
    expect(rows[0].tps).toBe(12.4);
    expect(rows[0].mspt).toBe(55);
    expect(rows[0].players).toBe(2);
    expect(rows[0].server.updatedAt).toBe("2026-07-10T00:00:00Z");
    expect(rows[0].statsTs).toBe("2026-07-10T00:00:00Z");
    expect(rows[1].live).toBe(false);
    expect(rows[1].tps).toBe(0);
    expect(rows[1].mspt).toBe(0);
    expect(rows[1].players).toBe(0);
    expect(rows[1].server.updatedAt).toBeUndefined();
  });
  it("adminGetServer maps a single AdminServer row", async () => {
    const f = mockFetch(200, {
      server: { id: "s1", hostname: "h1", state: "running" }, ownerEmail: "u@x",
      tps: 19.9, mspt: 50, players: 3, live: true, statsTs: "2026-07-11T00:00:00Z",
    });
    vi.stubGlobal("fetch", f);
    const row = await adminGetServer("s1", { account: "admin1", userId: "user-1" });
    expect(row.server.id).toBe("s1");
    expect(row.ownerEmail).toBe("u@x");
    expect(row.tps).toBe(19.9);
    expect(row.live).toBe(true);
    expect(f.mock.calls[0][0]).toContain("/v1/admin/servers/s1");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
  });
  // AdminGetServer on the Go side (internal/api/admin_forensics.go) fills
  // tps_source, but this mapper used to drop it, so the one field that tells a
  // core-reported zero from "never measured" never reached the detail page —
  // which then had no way not to print a fabricated 0.0. A dropped field is
  // silent in TS (reading it off an untyped `any` just yields undefined), so
  // it needs its own assertion instead of being implied by the row above.
  it("adminGetServer carries tpsSource — the page cannot gate on it otherwise", async () => {
    const f = mockFetch(200, {
      server: { id: "s1", hostname: "h1", state: "running" }, ownerEmail: "u@x",
      tps: 0, mspt: 3, players: 2, live: true, tpsSource: "TPS_SOURCE_UNSPECIFIED",
    });
    vi.stubGlobal("fetch", f);
    const row = await adminGetServer("s1", { account: "admin1", userId: "user-1" });
    expect(row.tpsSource).toBe("TPS_SOURCE_UNSPECIFIED");
    expect(row.live).toBe(true);
  });
  // Per-POINT tps_source. The Go side fills it on every MetricSample
  // (metrics.go / publicstatus.go / admin_forensics.go), but both series
  // mappers used to drop it, so nothing downstream could tell an unmeasured
  // point from a real zero — which is precisely what a sparkline needs to
  // know before plotting. Same silent-drop class as adminGetServer above,
  // twice more.
  it("getServerMetrics carries tpsSource on every series point", async () => {
    const f = mockFetch(200, {
      tps: 19.9, mspt: 8, players: 2, live: true, tpsSource: "TPS_SOURCE_CORE",
      series: [
        { tps: 19.9, mspt: 8, players: 2, ts: "t1", tpsSource: "TPS_SOURCE_CORE" },
        { tps: 0, mspt: 3, players: 0, ts: "t2", tpsSource: "TPS_SOURCE_UNSPECIFIED" },
      ],
    });
    vi.stubGlobal("fetch", f);
    const m = await getServerMetrics("s1", { account: "acct1", userId: "user-1" });
    expect(m.series[0].tpsSource).toBe("TPS_SOURCE_CORE");
    expect(m.series[1].tpsSource).toBe("TPS_SOURCE_UNSPECIFIED");
  });
  it("getPublicServerStatus carries tpsSource on every series point", async () => {
    const f = mockFetch(200, {
      displayLabel: "survival", state: "running", live: true,
      tps: 19.9, mspt: 8, players: 2, tpsSource: "TPS_SOURCE_MEASURED",
      series: [
        { tps: 0, mspt: 3, players: 0, ts: "t1", tpsSource: "TPS_SOURCE_UNSPECIFIED" },
        { tps: 19.7, mspt: 8, players: 2, ts: "t2", tpsSource: "TPS_SOURCE_MEASURED" },
      ],
    });
    vi.stubGlobal("fetch", f);
    const s = await getPublicServerStatus("survival-x1");
    expect(s.series[0].tpsSource).toBe("TPS_SOURCE_UNSPECIFIED");
    expect(s.series[1].tpsSource).toBe("TPS_SOURCE_MEASURED");
  });
  // wakesOnJoin is the only basis for "starts when a player joins" on a
  // public surface: an older control plane that doesn't send it must read as
  // false (say nothing), never as a promise.
  it("getPublicServerStatus reads wakesOnJoin, and a missing field as false", async () => {
    vi.stubGlobal("fetch", mockFetch(200, { state: "sleeping", live: false, series: [], wakesOnJoin: true }));
    expect((await getPublicServerStatus("a-x1")).wakesOnJoin).toBe(true);
    vi.stubGlobal("fetch", mockFetch(200, { state: "sleeping", live: false, series: [] }));
    expect((await getPublicServerStatus("a-x1")).wakesOnJoin).toBe(false);
    vi.stubGlobal("fetch", mockFetch(200, { state: "sleeping", live: false, series: [], wakesOnJoin: "yes" }));
    expect((await getPublicServerStatus("a-x1")).wakesOnJoin).toBe(false);
  });
  // targetTps/msptP95/tickStatus (honest-tick-metrics Task 4) ride alongside
  // tps/mspt/tpsSource through every one of these mappers — same silent-drop
  // risk as the tpsSource tests above: a dropped field reads as `undefined`
  // on an untyped `any` payload, so it needs its own assertion per mapper.
  it("getServerMetrics carries targetTps/msptP95/tickStatus, latest and per series point", async () => {
    const f = mockFetch(200, {
      tps: 17.55, mspt: 54.3, players: 20, live: true, tpsSource: "TPS_SOURCE_MEASURED",
      targetTps: 20, msptP95: 59.6, tickStatus: "lagging",
      series: [
        { tps: 17.55, mspt: 54.3, players: 20, ts: "t1", targetTps: 20, msptP95: 59.6, tickStatus: "lagging" },
      ],
    });
    vi.stubGlobal("fetch", f);
    const m = await getServerMetrics("s1", { account: "acct1", userId: "user-1" });
    expect(m.targetTps).toBe(20);
    expect(m.msptP95).toBe(59.6);
    expect(m.tickStatus).toBe("lagging");
    expect(m.series[0].targetTps).toBe(20);
    expect(m.series[0].msptP95).toBe(59.6);
    expect(m.series[0].tickStatus).toBe("lagging");
  });
  it("adminGetServer carries targetTps/msptP95/tickStatus", async () => {
    const f = mockFetch(200, {
      server: { id: "s1", hostname: "h1", state: "running" }, ownerEmail: "u@x",
      tps: 17.55, mspt: 54.3, players: 20, live: true,
      targetTps: 20, msptP95: 59.6, tickStatus: "lagging",
    });
    vi.stubGlobal("fetch", f);
    const row = await adminGetServer("s1", { account: "admin1", userId: "user-1" });
    expect(row.targetTps).toBe(20);
    expect(row.msptP95).toBe(59.6);
    expect(row.tickStatus).toBe("lagging");
  });
  it("adminListServers carries targetTps/msptP95/tickStatus", async () => {
    const f = mockFetch(200, { servers: [
      { server: { id: "a", hostname: "h1", state: "running" }, ownerEmail: "u@x",
        tps: 17.55, mspt: 54.3, players: 20, live: true, targetTps: 20, msptP95: 59.6, tickStatus: "lagging" },
    ] });
    vi.stubGlobal("fetch", f);
    const rows = await adminListServers({ account: "admin1", userId: "user-1" });
    expect(rows[0].targetTps).toBe(20);
    expect(rows[0].msptP95).toBe(59.6);
    expect(rows[0].tickStatus).toBe("lagging");
  });
  it("getPublicServerStatus carries targetTps/msptP95/tickStatus, latest and per series point", async () => {
    const f = mockFetch(200, {
      displayLabel: "survival", state: "running", live: true,
      tps: 17.55, mspt: 54.3, players: 20, targetTps: 20, msptP95: 59.6, tickStatus: "lagging",
      series: [
        { tps: 17.55, mspt: 54.3, players: 20, ts: "t1", targetTps: 20, msptP95: 59.6, tickStatus: "lagging" },
      ],
    });
    vi.stubGlobal("fetch", f);
    const s = await getPublicServerStatus("survival-x1");
    expect(s.targetTps).toBe(20);
    expect(s.msptP95).toBe(59.6);
    expect(s.tickStatus).toBe("lagging");
    expect(s.series[0].targetTps).toBe(20);
    expect(s.series[0].msptP95).toBe(59.6);
    expect(s.series[0].tickStatus).toBe("lagging");
  });
  // The absence case: a legacy control-plane build (or a resource-only
  // sample before any tick data landed) sends no target_tps/mspt_p95/
  // tick_status at all. num()/?? "" must default these to the honest zero
  // value (0/""), not `undefined` leaking through or a fabricated non-zero.
  it("getServerMetrics defaults targetTps/msptP95/tickStatus to zero-value when absent", async () => {
    const f = mockFetch(200, { tps: 0, mspt: 3, players: 2, live: true });
    vi.stubGlobal("fetch", f);
    const m = await getServerMetrics("s1", { account: "acct1", userId: "user-1" });
    expect(m.targetTps).toBe(0);
    expect(m.msptP95).toBe(0);
    expect(m.tickStatus).toBe("");
  });
  // Same absence case as above, but for the three other call sites that map
  // these fields — each is a SEPARATE mapper function, and the optional TS
  // fields (kept optional for pre-existing-fixture compat, like tpsSource)
  // gave no compiler help catching a mapper that forgot to default one of
  // them: an untyped `any` payload missing the field, read through an
  // optional property, silently yields `undefined` rather than a type error.
  it("getPublicServerStatus defaults targetTps/msptP95/tickStatus to zero-value when absent", async () => {
    const f = mockFetch(200, { displayLabel: "x", state: "running", live: true, tps: 0, mspt: 3, players: 2 });
    vi.stubGlobal("fetch", f);
    const s = await getPublicServerStatus("survival-x1");
    expect(s.targetTps).toBe(0);
    expect(s.msptP95).toBe(0);
    expect(s.tickStatus).toBe("");
  });
  it("adminListServers defaults targetTps/msptP95/tickStatus to zero-value when absent", async () => {
    const f = mockFetch(200, { servers: [
      { server: { id: "a", hostname: "h1", state: "running" }, ownerEmail: "u@x", tps: 0, mspt: 3, players: 2, live: true },
    ] });
    vi.stubGlobal("fetch", f);
    const rows = await adminListServers({ account: "admin1", userId: "user-1" });
    expect(rows[0].targetTps).toBe(0);
    expect(rows[0].msptP95).toBe(0);
    expect(rows[0].tickStatus).toBe("");
  });
  it("adminGetServer defaults targetTps/msptP95/tickStatus to zero-value when absent", async () => {
    const f = mockFetch(200, {
      server: { id: "s1", hostname: "h1", state: "running" }, ownerEmail: "u@x",
      tps: 0, mspt: 3, players: 2, live: true,
    });
    vi.stubGlobal("fetch", f);
    const row = await adminGetServer("s1", { account: "admin1", userId: "user-1" });
    expect(row.targetTps).toBe(0);
    expect(row.msptP95).toBe(0);
    expect(row.tickStatus).toBe("");
  });
  // headlineTps/headlineWindowSeconds (honest-tick-metrics Task 7/9): only
  // toMetrics carries these (getServerMetrics and adminServerMetrics share
  // it) — the admin-forensics/public-status mappers above have no headline
  // fields on the wire at all, so they get no equivalent test.
  it("getServerMetrics carries headlineTps/headlineWindowSeconds", async () => {
    const f = mockFetch(200, {
      tps: 17.55, mspt: 54.3, players: 20, live: true, tpsSource: "TPS_SOURCE_MEASURED",
      headlineTps: 17.6, headlineWindowSeconds: 45,
    });
    vi.stubGlobal("fetch", f);
    const m = await getServerMetrics("s1", { account: "acct1", userId: "user-1" });
    expect(m.headlineTps).toBe(17.6);
    expect(m.headlineWindowSeconds).toBe(45);
  });
  // The absence case: no headline yet (startup gap or a healthy paused-empty
  // world — see rate.go's HeadlineTPS doc) sends headline_window_seconds ==
  // 0, the self-describing sentinel. num() must default a MISSING field the
  // same honest way, not leak `undefined` through the optional TS field.
  it("getServerMetrics defaults headlineTps/headlineWindowSeconds to zero-value when absent", async () => {
    const f = mockFetch(200, { tps: 0, mspt: 3, players: 2, live: true });
    vi.stubGlobal("fetch", f);
    const m = await getServerMetrics("s1", { account: "acct1", userId: "user-1" });
    expect(m.headlineTps).toBe(0);
    expect(m.headlineWindowSeconds).toBe(0);
  });
  it("adminServerTimeline maps entries and scopes to the admin account", async () => {
    const f = mockFetch(200, { entries: [
      { ts: "2026-07-11T10:00:00Z", source: "system", kind: "state.running", detail: "", actor: "" },
      { ts: "2026-07-11T09:00:00Z", source: "user", kind: "power.stop", detail: "", actor: "u1" },
    ] });
    vi.stubGlobal("fetch", f);
    const rows = await adminServerTimeline("srv1", { account: "admin1", userId: "user-1" });
    expect(rows).toHaveLength(2);
    expect(rows[0].source).toBe("system");
    expect(rows[1].actor).toBe("u1");
    expect(f.mock.calls[0][0]).toContain("/v1/admin/servers/srv1/timeline");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
  });
  it("adminServerMetrics reuses the owner-side ServerMetrics mapping", async () => {
    const f = mockFetch(200, { tps: 19.8, mspt: 48, players: 1, live: true, memUsedMb: "512", memLimitMb: "1024", heapUsedMb: "384", heapMaxMb: "800" });
    vi.stubGlobal("fetch", f);
    const m = await adminServerMetrics("s1", { account: "admin1", userId: "user-1" });
    expect(m.tps).toBe(19.8);
    expect(m.memUsedMb).toBe(512);
    expect(m.heapUsedMb).toBe(384);
    expect(m.heapMaxMb).toBe(800);
    expect(f.mock.calls[0][0]).toContain("/v1/admin/servers/s1/metrics");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
  });
  it("adminGetServerLogs maps lines and containerMissing default", async () => {
    const f = mockFetch(200, { lines: ["a", "b"], cursor: "c1" });
    vi.stubGlobal("fetch", f);
    const r = await adminGetServerLogs("srv1", "", { account: "admin1", userId: "user-1" });
    expect(r.lines).toEqual(["a", "b"]);
    expect(r.containerMissing).toBe(false);
  });
  it("adminListAccounts maps emailVerified and frozen/frozenReason", async () => {
    const f = mockFetch(200, { accounts: [
      { accountId: "a1", email: "a@x", balanceMicros: "0", serversCount: "1", emailVerified: true, frozen: true, frozenReason: "tos violation" },
      { accountId: "a2", email: "b@x", balanceMicros: "0", serversCount: "0" },
    ] });
    vi.stubGlobal("fetch", f);
    const rows = await adminListAccounts({ account: "admin1", userId: "user-1" });
    expect(rows[0].emailVerified).toBe(true);
    expect(rows[1].emailVerified).toBe(false);
    expect(rows[0].frozen).toBe(true);
    expect(rows[0].frozenReason).toBe("tos violation");
    expect(rows[1].frozen).toBe(false);
    expect(rows[1].frozenReason).toBe("");
  });

  // ── admin ops: resize/power/plan/version/freeze (admin-ops, slice 3, Task 7) ──
  it("adminResizeServerRam POSTs ramMb to :resize-ram scoped to the admin account", async () => {
    const f = mockFetch(200, { id: "s1", state: "running", ramMb: "4096" });
    vi.stubGlobal("fetch", f);
    const srv = await adminResizeServerRam("s1", 4096, { account: "admin1", userId: "user-1" });
    expect(srv.ramMb).toBe(4096);
    expect(f.mock.calls[0][0]).toContain("/v1/admin/servers/s1:resize-ram");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ ramMb: 4096 });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
  });
  it("adminServerPower POSTs the action to :power scoped to the admin account", async () => {
    const f = mockFetch(200, { id: "s1", state: "stopping" });
    vi.stubGlobal("fetch", f);
    const srv = await adminServerPower("s1", "stop", { account: "admin1", userId: "user-1" });
    expect(srv.state).toBe("stopping");
    expect(f.mock.calls[0][0]).toContain("/v1/admin/servers/s1:power");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ action: "stop" });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
  });
  it("adminSetServerPlan POSTs plan to :set-plan scoped to the admin account", async () => {
    const f = mockFetch(200, { id: "s1", plan: "flat" });
    vi.stubGlobal("fetch", f);
    const srv = await adminSetServerPlan("s1", "flat", { account: "admin1", userId: "user-1" });
    expect(srv.plan).toBe("flat");
    expect(f.mock.calls[0][0]).toContain("/v1/admin/servers/s1:set-plan");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ plan: "flat" });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
  });
  it("adminSetServerVersion POSTs type+version to :set-version scoped to the admin account", async () => {
    const f = mockFetch(200, { id: "s1", type: "PAPER", version: "1.21.1" });
    vi.stubGlobal("fetch", f);
    const srv = await adminSetServerVersion("s1", "PAPER", "1.21.1", { account: "admin1", userId: "user-1" });
    expect(srv.version).toBe("1.21.1");
    expect(f.mock.calls[0][0]).toContain("/v1/admin/servers/s1:set-version");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ type: "PAPER", version: "1.21.1" });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
  });
  it("adminSetAccountFrozen POSTs frozen+reason to :set-frozen and coerces serversStopped", async () => {
    const f = mockFetch(200, { frozen: true, serversStopped: 2 });
    vi.stubGlobal("fetch", f);
    const r = await adminSetAccountFrozen("acc1", true, "chargeback", { account: "admin1", userId: "user-1" });
    expect(r).toEqual({ frozen: true, serversStopped: 2 });
    expect(f.mock.calls[0][0]).toContain("/v1/admin/accounts/acc1:set-frozen");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ frozen: true, reason: "chargeback" });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
  });
  it("adminSetAccountFrozen coerces a stringified serversStopped (proto3 int)", async () => {
    vi.stubGlobal("fetch", mockFetch(200, { frozen: false, serversStopped: "0" }));
    const r = await adminSetAccountFrozen("acc1", false, "", { account: "admin1", userId: "user-1" });
    expect(r).toEqual({ frozen: false, serversStopped: 0 });
  });

  it("getRegions fetches /v1/regions and maps Region[] with nested Capacity coerced", async () => {
    const f = mockFetch(200, {
      regions: [{
        region: "na", label: "North America (Canada)", available: true, freeAvailable: true,
        capacity: {
          coresUsable: 4, coresUsed: 0, ramUsableMb: "8192", ramUsedMb: "0",
          activeServers: 0, cpusPerServer: "1", maxServersPerAccount: 5,
          diskFreeMb: "100000", diskTotalMb: "200000",
          cpuTiers: [{ ramMb: "2048", cpus: "0.5" }],
        },
      }],
    });
    vi.stubGlobal("fetch", f);
    const regions = await getRegions();
    expect(f.mock.calls[0][0]).toContain("/v1/regions");
    expect(regions).toHaveLength(1);
    const r = regions[0];
    expect(r.region).toBe("na");
    expect(r.label).toBe("North America (Canada)");
    expect(r.available).toBe(true);
    expect(r.freeAvailable).toBe(true);
    // Capacity fields coerced to numbers
    expect(r.capacity.ramUsableMb).toBe(8192);
    expect(r.capacity.coresUsable).toBe(4);
    expect(r.capacity.cpuTiers).toHaveLength(1);
    expect(r.capacity.cpuTiers[0].ramMb).toBe(2048);
    expect(r.capacity.cpuTiers[0].cpus).toBe(0.5);
  });

  it("getRegions defaults freeAvailable to false when the field is missing", async () => {
    const f = mockFetch(200, {
      regions: [{ region: "eu", label: "Europe", available: true, capacity: {} }],
    });
    vi.stubGlobal("fetch", f);
    const regions = await getRegions();
    expect(regions[0].freeAvailable).toBe(false);
  });

  it("getRegions returns empty array when regions field missing", async () => {
    vi.stubGlobal("fetch", mockFetch(200, {}));
    const regions = await getRegions();
    expect(regions).toEqual([]);
  });

  it("getFreeAvailability fetches /v1/free-availability and maps RegionFreeSlots[] coerced", async () => {
    const f = mockFetch(200, {
      regions: [{ region: "eu", freeSlotsTotal: "2", freeSlotsOpen: "1", wakeSlots: "2" }],
    });
    vi.stubGlobal("fetch", f);
    const avail = await getFreeAvailability();
    expect(f.mock.calls[0][0]).toContain("/v1/free-availability");
    expect(avail.regions).toHaveLength(1);
    const r = avail.regions[0];
    expect(r.region).toBe("eu");
    // Coerced from strings (defensive against proto3 JSON's int64 string encoding).
    expect(r.freeSlotsTotal).toBe(2);
    expect(r.freeSlotsOpen).toBe(1);
    expect(r.wakeSlots).toBe(2);
  });

  it("getFreeAvailability defaults wakeSlots to 0 when the field is absent (existence cap without a wake-concurrency answer)", async () => {
    const f = mockFetch(200, {
      regions: [{ region: "eu", freeSlotsTotal: "2", freeSlotsOpen: "1" }],
    });
    vi.stubGlobal("fetch", f);
    const avail = await getFreeAvailability();
    expect(avail.regions[0].wakeSlots).toBe(0);
  });

  it("getFreeAvailability returns empty regions array when field missing", async () => {
    vi.stubGlobal("fetch", mockFetch(200, {}));
    const avail = await getFreeAvailability();
    expect(avail.regions).toEqual([]);
  });

  // The landing's Free card reads this beside HeroLive; cp() is no-store, so the
  // caller's short budget has to reach the abort signal, not cp()'s 20s default.
  it("getFreeAvailability forwards a caller's timeout to the abort signal", async () => {
    vi.stubGlobal("fetch", mockFetch(200, { regions: [] }));
    const timeout = vi.spyOn(AbortSignal, "timeout");
    try {
      await getFreeAvailability(1_500);
      expect(timeout).toHaveBeenCalledWith(1_500);
    } finally {
      timeout.mockRestore();
    }
  });

  it("getFreeUsage fetches /v1/accounts/{id}/free-usage scoped to the account, coercing int64 strings", async () => {
    const f = mockFetch(200, { grantSeconds: "72000", usedSeconds: "1200" });
    vi.stubGlobal("fetch", f);
    const usage = await getFreeUsage({ account: "acct1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/accounts/acct1/free-usage");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    expect(usage.grantSeconds).toBe(72000);
    expect(usage.usedSeconds).toBe(1200);
  });

  it("getEarnStatus fetches /v1/earn scoped to the account, coercing int64 strings and passing sentinels through as-is", async () => {
    const f = mockFetch(200, {
      postMicros: "5000000", videoMicros: "-1", modpackMicros: "10000000",
      accountCapMicros: "-1", accountUsedMicros: "0",
      programPaused: false, monthlySubmissionsLeft: -1,
    });
    vi.stubGlobal("fetch", f);
    const status = await getEarnStatus({ account: "acct1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/earn?account_id=acct1");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    // The -1 "off" sentinels must survive num() unchanged — they are config
    // state, not arithmetic inputs, and getEarnStatus must never clamp them.
    expect(status).toEqual({
      postMicros: 5_000_000, videoMicros: -1, modpackMicros: 10_000_000,
      accountCapMicros: -1, accountUsedMicros: 0,
      programPaused: false, monthlySubmissionsLeft: -1,
    });
  });

  it("listContributions fetches /v1/contributions scoped to the account and unwraps the list", async () => {
    const f = mockFetch(200, {
      contributions: [
        { id: "c1", kind: "post", url: "https://x.test/a", note: "n", status: "pending", rewardMicros: "5000000", rejectReason: "", createdAtUnix: "1700000000" },
      ],
    });
    vi.stubGlobal("fetch", f);
    const rows = await listContributions({ account: "acct1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/contributions?account_id=acct1");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    expect(rows).toEqual([{
      id: "c1", kind: "post", url: "https://x.test/a", note: "n", status: "pending",
      rewardMicros: 5_000_000, rejectReason: "", createdAtUnix: 1_700_000_000,
    }]);
  });

  it("listContributions returns an empty array when the field is missing (honest empty state, not a crash)", async () => {
    vi.stubGlobal("fetch", mockFetch(200, {}));
    expect(await listContributions({ account: "acct1", userId: "user-1" })).toEqual([]);
  });

  it("submitContribution POSTs accountId from the caller plus the form's actual disclosure answer, not a hardcoded value", async () => {
    const f = mockFetch(200, { id: "c2", kind: "video", url: "https://x.test/b", note: "", status: "pending", rewardMicros: "20000000", createdAtUnix: "1700000001" });
    vi.stubGlobal("fetch", f);
    const c = await submitContribution({ account: "acct1", userId: "user-1" }, "video", "https://x.test/b", "", false);
    expect(f.mock.calls[0][0]).toContain("/v1/contributions");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body).toEqual({ accountId: "acct1", kind: "video", url: "https://x.test/b", note: "", disclosureConfirmed: false });
    expect(c.id).toBe("c2");
    expect(c.rewardMicros).toBe(20_000_000);
  });

  // Admin contribution review queue (Task 9). Mirrors listContributions'
  // account-scoped mapper above, plus the two admin-only fields: accountId
  // (populated only on this listing — Contribution.account_id, proto comment
  // "populated on the admin listing only") and the program-wide cap/used
  // totals AdminListContributions always returns, even for an empty queue.
  it("adminListContributions GETs /v1/admin/contributions?limit=100 scoped to the admin account and unwraps every field, including accountId and the program totals", async () => {
    const f = mockFetch(200, {
      contributions: [
        { id: "c1", kind: "post", url: "https://x.test/a", note: "n", status: "pending", rewardMicros: "5000000", rejectReason: "", createdAtUnix: "1700000000", accountId: "acct7" },
      ],
      programCapMicros: "300000000", programUsedMicros: "250000000",
    });
    vi.stubGlobal("fetch", f);
    const q = await adminListContributions({ account: "admin1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/admin/contributions?limit=100");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
    expect(q.contributions).toEqual([{
      id: "c1", kind: "post", url: "https://x.test/a", note: "n", status: "pending",
      rewardMicros: 5_000_000, rejectReason: "", createdAtUnix: 1_700_000_000, accountId: "acct7",
    }]);
    expect(q.programCapMicros).toBe(300_000_000);
    expect(q.programUsedMicros).toBe(250_000_000);
    // No accountHistory on the wire (an old control-plane, or a queue whose
    // accounts genuinely have nothing) must still hand the page an array —
    // the page iterates it unconditionally.
    expect(q.accountHistory).toEqual([]);
  });

  // accountHistory carries the queued accounts' earlier submissions, mapped
  // exactly like `contributions` (int64s are proto3 JSON strings there too) and
  // carrying accountId, which is what the page groups by. Spec §10: this is the
  // compensating control for a dedup key that any unrecognized query parameter
  // defeats, so dropping or mis-mapping it silently disarms the review.
  it("adminListContributions unwraps accountHistory with the same coercion, accountId included", async () => {
    const f = mockFetch(200, {
      contributions: [
        { id: "c1", kind: "post", url: "https://x.test/a", note: "", status: "pending", rewardMicros: "5000000", createdAtUnix: "1700000000", accountId: "acct7" },
      ],
      accountHistory: [
        { id: "old1", kind: "video", url: "https://x.test/v", note: "", status: "approved", rewardMicros: "30000000", createdAtUnix: "1600000000", accountId: "acct7" },
      ],
      programCapMicros: "300000000", programUsedMicros: "0",
    });
    vi.stubGlobal("fetch", f);
    const q = await adminListContributions({ account: "admin1", userId: "user-1" });
    expect(q.accountHistory).toEqual([{
      id: "old1", kind: "video", url: "https://x.test/v", note: "", status: "approved",
      rewardMicros: 30_000_000, rejectReason: "", createdAtUnix: 1_600_000_000, accountId: "acct7",
    }]);
  });

  // programCapMicros carries the -1 "program switched off" sentinel through
  // unchanged (same convention as getEarnStatus's accountCapMicros test
  // above) — the panel must render this in words, never as a negative
  // dollar figure, so the client must not clamp or invent a value here.
  it("adminListContributions passes a negative programCapMicros sentinel through as-is", async () => {
    const f = mockFetch(200, { contributions: [], programCapMicros: "-1", programUsedMicros: "0" });
    vi.stubGlobal("fetch", f);
    const q = await adminListContributions({ account: "admin1", userId: "user-1" });
    expect(q.programCapMicros).toBe(-1);
    expect(q.contributions).toEqual([]);
  });

  it("adminReviewContribution POSTs id/approve/rewardMicros/reason to :review scoped to the admin account", async () => {
    const f = mockFetch(200, { id: "c1", kind: "post", status: "approved", rewardMicros: "5000000" });
    vi.stubGlobal("fetch", f);
    await adminReviewContribution({ account: "admin1", userId: "user-1" }, "c1", true, 5_000_000, "");
    expect(f.mock.calls[0][0]).toContain("/v1/admin/contributions/c1:review");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({
      id: "c1", approve: true, rewardMicros: 5_000_000, reason: "",
    });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
  });

  it("createServer includes region in POST body when provided", async () => {
    const f = mockFetch(200, { id: "s2", state: "hibernated", accountId: "a" });
    vi.stubGlobal("fetch", f);
    await createServer({
      id: "s2", hostname: "h", container: "mc_s2", addr: "", ramMb: 4096,
      accountId: "a", type: "PAPER", version: "1.21.1", region: "eu",
    }, { account: "a", userId: "user-1" });
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.region).toBe("eu");
  });

  it("toServer maps region and nodeLabel via getServer", async () => {
    const f = mockFetch(200, {
      id: "s3", state: "running", hostname: "h", container: "mc_s3", addr: "1.2.3.4:25565",
      accountId: "a", region: "eu", nodeLabel: "EU (France)",
    });
    vi.stubGlobal("fetch", f);
    const s = await getServer("s3", { account: "a", userId: "user-1" });
    expect(s.region).toBe("eu");
    expect(s.nodeLabel).toBe("EU (France)");
  });

  it("toServer maps disk usage/quota fields", async () => {
    const f = mockFetch(200, {
      id: "s1", hostname: "h", container: "c", addr: "127.0.0.1:25565", state: "running",
      ramMb: "8192", diskUsageMb: "12345", diskUsageKnown: true,
      diskQuotaEffectiveMb: "25600", diskQuotaOverrideMb: "0",
    });
    vi.stubGlobal("fetch", f);
    const s = await getServer("s1", { account: "acct1", userId: "user-1" });
    expect(s.diskUsageMb).toBe(12345);
    expect(s.diskUsageKnown).toBe(true);
    expect(s.diskQuotaEffectiveMb).toBe(25600);
    expect(s.diskQuotaOverrideMb).toBe(0);
  });

  it("maps bedrockCrossplay from the API", async () => {
    vi.stubGlobal("fetch", mockFetch(200, { id: "s1", state: "hibernated", accountId: "a", bedrockCrossplay: true }));
    expect((await getServer("s1", { account: "a", userId: "user-1" })).bedrockCrossplay).toBe(true);

    vi.stubGlobal("fetch", mockFetch(200, { id: "s1", state: "hibernated", accountId: "a" }));
    expect((await getServer("s1", { account: "a", userId: "user-1" })).bedrockCrossplay).toBe(false);
  });

  it("renamePath POSTs to :rename with from/to and owner account header", async () => {
    const f = mockFetch(200, {});
    vi.stubGlobal("fetch", f);
    await renamePath("s1", "old/path.txt", "new/path.txt", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/file:rename");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.from).toBe("old/path.txt");
    expect(body.to).toBe("new/path.txt");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
  });

  it("mkdir POSTs to :mkdir with path and owner account header", async () => {
    const f = mockFetch(200, {});
    vi.stubGlobal("fetch", f);
    await mkdir("s1", "backups/2026", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/file:mkdir");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.path).toBe("backups/2026");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
  });

  // I2 (whole-branch review): createFile had no REST-surface test of its
  // own — mkdir/renamePath/copyPath/writeFile above all pin their URL,
  // method, body encoding, and account header, but nothing here imported
  // createFile at all, so swapping its URL from /file:create to /file (i.e.
  // silently making "New File" call the SAME endpoint writeFile does, back
  // to the exact silent-truncation shape S2b-2c's CreateFile RPC exists to
  // stop) would have kept every one of the 1711 tests green.
  it("createFile POSTs to :create (not the writeFile /file endpoint) with base64 content and owner account header", async () => {
    const f = mockFetch(200, {});
    vi.stubGlobal("fetch", f);
    await createFile("s1", "notes/todo.txt", "buy milk", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/file:create");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.path).toBe("notes/todo.txt");
    expect(Buffer.from(body.content, "base64").toString()).toBe("buy milk");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
  });

  it("copyPath POSTs to :copy with from/to and owner account header", async () => {
    const f = mockFetch(200, {});
    vi.stubGlobal("fetch", f);
    await copyPath("s1", "src/file.txt", "dst/file.txt", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/file:copy");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.from).toBe("src/file.txt");
    expect(body.to).toBe("dst/file.txt");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
  });

  // ── player management ──────────────────────────────────────────────────────

  it("getServerPlayers GETs /v1/servers/{id}/players and maps lists + owner account header", async () => {
    const f = mockFetch(200, {
      whitelist: [{ uuid: "uuid1", name: "Steve" }],
      ops: [{ uuid: "uuid2", name: "Alex", level: "4", bypassesPlayerLimit: true }],
      banned: [],
      bannedIps: [{ ip: "1.2.3.4", created: "t", source: "Server", expires: "Forever", reason: "Spam" }],
      online: ["Steve"],
      whitelistEnforced: true,
      running: true,
    });
    vi.stubGlobal("fetch", f);
    const lists = await getServerPlayers("s1", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/players");
    expect((f.mock.calls[0][1] as RequestInit | undefined)?.method).toBeUndefined(); // GET
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(lists.whitelist).toHaveLength(1);
    expect(lists.whitelist[0].name).toBe("Steve");
    expect(lists.ops[0].level).toBe(4); // coerced from string
    expect(lists.ops[0].bypassesPlayerLimit).toBe(true);
    expect(lists.bannedIps[0].ip).toBe("1.2.3.4");
    expect(lists.online).toEqual(["Steve"]);
    expect(lists.whitelistEnforced).toBe(true);
    expect(lists.running).toBe(true);
    // Missing arrays default to []
    expect(lists.banned).toEqual([]);
  });

  // The claimed online count crosses the wire in its own fields — it is NOT
  // len(online), because a server can truncate its own name list (ADR-0048).
  // toPlayerLists builds the result field by field, so a field added to the proto
  // and to the TS type still arrives undefined until it is mapped HERE. Every
  // component test mocks the action and constructs PlayerLists by hand, so none of
  // them exercises this mapper — that is how the gap shipped once already.
  it("getServerPlayers carries the server's claimed online count, not the name count", async () => {
    const f = mockFetch(200, {
      whitelist: [], ops: [], banned: [], bannedIps: [],
      online: ["bot", "bot2"],
      whitelistEnforced: false, running: true,
      onlineCount: 63, onlineCountKnown: true,
    });
    vi.stubGlobal("fetch", f);
    const lists = await getServerPlayers("s1", { account: "owner1", userId: "user-1" });
    expect(lists.onlineCount).toBe(63);
    expect(lists.onlineCountKnown).toBe(true);
    expect(lists.online).toEqual(["bot", "bot2"]); // names stay exactly what the server sent
  });

  // grpc-gateway omits zero/false, so an absent count must read as "not known"
  // rather than a fabricated "0 online".
  it("getServerPlayers treats an omitted count as unknown, not zero", async () => {
    const f = mockFetch(200, {
      whitelist: [], ops: [], banned: [], bannedIps: [], online: [],
      whitelistEnforced: false, running: true,
    });
    vi.stubGlobal("fetch", f);
    const lists = await getServerPlayers("s1", { account: "owner1", userId: "user-1" });
    expect(lists.onlineCountKnown).toBe(false);
  });

  it("setWhitelistEntry POSTs to :set-whitelist-entry with name/allowed and returns PlayerLists", async () => {
    const f = mockFetch(200, {
      whitelist: [{ uuid: "uuid1", name: "Steve" }],
      ops: [], banned: [], bannedIps: [], online: ["Steve"],
      whitelistEnforced: false, running: true,
    });
    vi.stubGlobal("fetch", f);
    const lists = await setWhitelistEntry("s1", "Steve", true, { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1:set-whitelist-entry");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.name).toBe("Steve");
    expect(body.allowed).toBe(true);
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(lists.whitelist[0].name).toBe("Steve");
  });

  it("kickPlayer POSTs to :kick-player with name/reason and owner account header", async () => {
    const f = mockFetch(200, {
      whitelist: [], ops: [], banned: [], bannedIps: [], online: [],
      whitelistEnforced: false, running: true,
    });
    vi.stubGlobal("fetch", f);
    const lists = await kickPlayer("s1", "Griefer", "Griefing", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1:kick-player");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.name).toBe("Griefer");
    expect(body.reason).toBe("Griefing");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(lists.online).toEqual([]);
  });

  // ── scheduled tasks ────────────────────────────────────────────────────────

  it("createSchedule POSTs to /v1/servers/{id}/schedules with kind/cronExpr/command and owner account header", async () => {
    const raw = {
      id: "sch1", serverId: "s1", kind: "command", cronExpr: "0 * * * *",
      command: "say hello", enabled: true,
      nextRunAt: "", lastRunAt: "", lastStatus: "ok", lastError: "", createdAt: "2026-06-01T00:00:00Z",
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const s = await createSchedule("s1", "command", "0 * * * *", "say hello", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/schedules");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.kind).toBe("command");
    expect(body.cronExpr).toBe("0 * * * *");
    expect(body.command).toBe("say hello");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(s.id).toBe("sch1");
    expect(s.enabled).toBe(true);
  });

  it("deleteSchedule POSTs to :delete-schedule with scheduleId and returns Schedule[]", async () => {
    const raw = {
      schedules: [{ id: "sch1", serverId: "s1", kind: "command", cronExpr: "0 * * * *",
        command: "say hello", enabled: true, nextRunAt: "", lastRunAt: "",
        lastStatus: "ok", lastError: "", createdAt: "2026-06-01T00:00:00Z" }],
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const list = await deleteSchedule("s1", "sch1", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1:delete-schedule");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.scheduleId).toBe("sch1");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(list).toHaveLength(1);
    expect(list[0].id).toBe("sch1");
  });

  it("setScheduleEnabled POSTs to :set-schedule-enabled with scheduleId/enabled and returns Schedule", async () => {
    const raw = {
      id: "sch1", serverId: "s1", kind: "command", cronExpr: "0 * * * *",
      command: "say hello", enabled: false,
      nextRunAt: "", lastRunAt: "", lastStatus: "ok", lastError: "", createdAt: "2026-06-01T00:00:00Z",
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const s = await setScheduleEnabled("s1", "sch1", false, { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1:set-schedule-enabled");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.scheduleId).toBe("sch1");
    expect(body.enabled).toBe(false);
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(s.enabled).toBe(false);
  });

  it("listServerSchedules GETs /v1/servers/{id}/schedules and maps Schedule[]", async () => {
    const raw = {
      schedules: [{ id: "sch2", serverId: "s1", kind: "command", cronExpr: "*/5 * * * *",
        command: "weather clear", enabled: true, nextRunAt: "", lastRunAt: "",
        lastStatus: "", lastError: "", createdAt: "2026-06-01T00:00:00Z" }],
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const list = await listServerSchedules("s1", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/schedules");
    expect((f.mock.calls[0][1] as RequestInit | undefined)?.method).toBeUndefined(); // GET
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(list).toHaveLength(1);
    expect(list[0].cronExpr).toBe("*/5 * * * *");
    expect(list[0].command).toBe("weather clear");
  });

  // ── per-server database ────────────────────────────────────────────────────

  it("getServerDatabase GETs /v1/servers/{id}/database and maps all fields", async () => {
    const raw = {
      serverId: "s1", dbName: "mcdb_s1", dbUser: "mcuser_s1",
      dbPassword: "secret", host: "127.0.0.1", port: "3306", present: true,
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const db = await getServerDatabase("s1", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/database");
    expect((f.mock.calls[0][1] as RequestInit | undefined)?.method).toBeUndefined(); // GET
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(db.serverId).toBe("s1");
    expect(db.dbName).toBe("mcdb_s1");
    expect(db.dbUser).toBe("mcuser_s1");
    expect(db.dbPassword).toBe("secret");
    expect(db.host).toBe("127.0.0.1");
    expect(db.port).toBe(3306); // coerced from string
    expect(typeof db.port).toBe("number");
    expect(db.present).toBe(true);
  });

  it("createServerDatabase POSTs to :create-database with empty body and owner account header", async () => {
    const raw = {
      serverId: "s1", dbName: "mcdb_s1", dbUser: "mcuser_s1",
      dbPassword: "newpass", host: "127.0.0.1", port: 3306, present: true,
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const db = await createServerDatabase("s1", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1:create-database");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    expect((f.mock.calls[0][1] as RequestInit).body).toBe("{}");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(db.present).toBe(true);
    expect(db.dbName).toBe("mcdb_s1");
  });

  // ── world management ───────────────────────────────────────────────────────

  it("listServerWorlds GETs /v1/servers/{id}/worlds and maps ServerWorld[]", async () => {
    const raw = {
      worlds: [
        { name: "world", active: true, hardcore: true },
        { name: "world_nether", active: false },
      ],
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const list = await listServerWorlds("s1", { account: "owner1", userId: "user-1" });
    const worlds = list.worlds;
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1/worlds");
    expect((f.mock.calls[0][1] as RequestInit | undefined)?.method).toBeUndefined(); // GET
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(worlds).toHaveLength(2);
    expect(worlds[0].name).toBe("world");
    expect(worlds[0].active).toBe(true);
    expect(worlds[0].hardcore).toBe(true);
    expect(worlds[1].name).toBe("world_nether");
    expect(worlds[1].active).toBe(false);
    expect(worlds[1].hardcore).toBe(false); // proto3 omits `false`; must not default to true
  });

  // Regression coverage for the bug fixed alongside this test:
  // deleteServerWorld's mapper dropped `hardcore` when ServerWorld was
  // widened to carry it (Task 4), silently un-flagging every surviving
  // world's hardcore chip after any delete. Unlike the Worlds.tsx component
  // tests (which mock deleteServerWorldAction and so can't see a regression
  // inside this function), this exercises the real, unmocked mapping against
  // a stubbed fetch — the only place a future regression here would actually
  // be caught.
  it("deleteServerWorld POSTs to :delete-world and maps ServerWorld[] including hardcore", async () => {
    const raw = {
      worlds: [{ name: "world", active: true, hardcore: true }],
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const worlds = (await deleteServerWorld("s1", "world_nether", { account: "owner1", userId: "user-1" })).worlds;
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1:delete-world");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.name).toBe("world_nether");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(worlds).toHaveLength(1);
    expect(worlds[0].name).toBe("world");
    expect(worlds[0].active).toBe(true);
    expect(worlds[0].hardcore).toBe(true);
  });

  it("setActiveWorld POSTs to :set-active-world with {name} body and returns Server", async () => {
    const raw = {
      id: "s1", state: "stopped", hostname: "h", container: "mc_s1", addr: "127.0.0.1:25565",
      accountId: "owner1",
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const srv = await setActiveWorld("s1", "world_nether", { account: "owner1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/servers/s1:set-active-world");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    const body = JSON.parse((f.mock.calls[0][1] as RequestInit).body as string);
    expect(body.name).toBe("world_nether");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("owner1");
    expect(srv.id).toBe("s1");
    expect(srv.state).toBe("stopped");
  });

  // ── owner-facing frozen flag (admin-ops, slice 3, Task 6) ────────────────

  it("listMyAccounts maps frozen to a boolean per account (truthy, falsy, missing)", async () => {
    const raw = {
      accounts: [
        { accountId: "acc-frozen", name: "Frozen Co", role: "owner", frozen: true },
        { accountId: "acc-ok", name: "OK Co", role: "member", frozen: false },
        { accountId: "acc-legacy", name: "", role: "owner" }, // field omitted (proto3 default)
      ],
    };
    const f = mockFetch(200, raw);
    vi.stubGlobal("fetch", f);
    const accounts = await listMyAccounts({ account: "acc-frozen", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/my-accounts");
    expect(accounts).toHaveLength(3);
    expect(accounts[0]).toEqual({ accountId: "acc-frozen", name: "Frozen Co", role: "owner", frozen: true });
    expect(accounts[1].frozen).toBe(false);
    expect(accounts[2].frozen).toBe(false);
  });

  // ── admin analytics (admin analytics, slice 4, Task 3) ────────────────────

  it("adminAnalytics GETs /v1/admin/analytics with the days query param, scoped via x-account-id", async () => {
    const f = mockFetch(200, {
      revenueByDay: [], chargesByDay: [], signupsByDay: [], signupSources: [],
      paying: [], topSpenders: [], freeActive: 0, freeWaitlist: 0, freeUsedNowPaying: 0, days: 90,
    });
    vi.stubGlobal("fetch", f);
    const a = await adminAnalytics({ account: "admin1", userId: "user-1" }, 90);
    expect(f.mock.calls[0][0]).toContain("/v1/admin/analytics?days=90");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("admin1");
    expect(a.days).toBe(90);
  });

  it("adminAnalytics defaults days to 30 when omitted", async () => {
    const f = mockFetch(200, {
      revenueByDay: [], chargesByDay: [], signupsByDay: [], signupSources: [],
      paying: [], topSpenders: [], freeActive: 0, freeWaitlist: 0, freeUsedNowPaying: 0, days: 30,
    });
    vi.stubGlobal("fetch", f);
    await adminAnalytics({ account: "admin1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/admin/analytics?days=30");
  });

  it("adminAnalytics coerces int64-string DayPoint/PayingAccount fields and passes the day string through unchanged", async () => {
    const f = mockFetch(200, {
      revenueByDay: [{ day: "2026-07-01", micros: "5000000", count: "0" }],
      chargesByDay: [{ day: "2026-07-01", micros: "-120000", count: "0" }],
      signupsByDay: [{ day: "2026-07-01", micros: "0", count: "3" }],
      signupSources: [{ source: "(none)", count: "3" }],
      paying: [{ accountId: "acc1", email: "p@x", topupMicros: "10000000", spendMicros: "2000000" }],
      topSpenders: [{ accountId: "acc2", email: "s@x", topupMicros: "5000000", spendMicros: "4900000" }],
      freeActive: "2", freeWaitlist: "5", freeUsedNowPaying: "1", days: "30",
    });
    vi.stubGlobal("fetch", f);
    const a = await adminAnalytics({ account: "admin1", userId: "user-1" }, 30);

    // day passthrough — a plain "YYYY-MM-DD" string, untouched.
    expect(a.revenueByDay[0].day).toBe("2026-07-01");
    expect(a.revenueByDay[0].micros).toBe(5_000_000);
    expect(typeof a.revenueByDay[0].micros).toBe("number");
    expect(a.chargesByDay[0].micros).toBe(-120_000);
    expect(a.signupsByDay[0].count).toBe(3);
    expect(typeof a.signupsByDay[0].count).toBe("number");

    expect(a.signupSources).toEqual([{ source: "(none)", count: 3 }]);

    expect(a.paying[0]).toEqual({ accountId: "acc1", email: "p@x", topupMicros: 10_000_000, spendMicros: 2_000_000 });
    expect(a.topSpenders[0]).toEqual({ accountId: "acc2", email: "s@x", topupMicros: 5_000_000, spendMicros: 4_900_000 });

    expect(a.freeActive).toBe(2);
    expect(a.freeWaitlist).toBe(5);
    expect(a.freeUsedNowPaying).toBe(1);
    expect(a.days).toBe(30);
  });

  it("adminAnalytics defaults missing array fields to []", async () => {
    vi.stubGlobal("fetch", mockFetch(200, { freeActive: 0, freeWaitlist: 0, freeUsedNowPaying: 0, days: 30 }));
    const a = await adminAnalytics({ account: "admin1", userId: "user-1" });
    expect(a.revenueByDay).toEqual([]);
    expect(a.chargesByDay).toEqual([]);
    expect(a.signupsByDay).toEqual([]);
    expect(a.signupSources).toEqual([]);
    expect(a.paying).toEqual([]);
    expect(a.topSpenders).toEqual([]);
  });

  // Server-networks (ADR-0050 phase 1d): network CRUD + attach/detach client.
  it("createNetwork POSTs proxyServerId scoped to the account", async () => {
    const f = mockFetch(200, { id: "net1", accountId: "acct1", proxyServerId: "s-proxy", region: "na-1", createdAt: "2026-07-20T00:00:00Z", proxyServerIds: ["s-proxy"], authMode: "premium", configChangedAt: "2026-07-20T00:00:00Z" });
    vi.stubGlobal("fetch", f);
    const n = await createNetwork({ account: "acct1", userId: "user-1" }, "s-proxy");
    expect(f.mock.calls[0][0]).toContain("/v1/networks");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ proxyServerId: "s-proxy" });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    expect(n).toEqual({ id: "net1", proxyServerId: "s-proxy", region: "na-1", createdAt: "2026-07-20T00:00:00Z", proxyServerIds: ["s-proxy"], authMode: "premium", configChangedAt: "2026-07-20T00:00:00Z" });
  });

  it("createNetwork response missing proxyServerIds (older control-plane) defaults it to [], never fabricating membership", async () => {
    const f = mockFetch(200, { id: "net1", proxyServerId: "s-proxy", region: "na-1", createdAt: "t" });
    vi.stubGlobal("fetch", f);
    const n = await createNetwork({ account: "acct1", userId: "user-1" }, "s-proxy");
    expect(n.proxyServerIds).toEqual([]);
  });

  // authMode/configChangedAt (task 7/8) — both are NOT NULL on the row
  // (migrations 0067/0068 backfill every existing network), so a response
  // missing them is only an older-control-plane case, never a real "no
  // mode" network.
  //
  // Final branch review, Minor 7: this test used to REQUIRE authMode to fall
  // back to "premium" — the exact substitution commit 5a0f2b11 removed from
  // the server page one layer up, with the reason written there ("a premium
  // fallback would silently paint Premium as the network's current mode if
  // that invariant ever broke, instead of rendering neither toggle as
  // active"). Two layers with opposite policies, and the lower one won.
  // Absence passes through: the panel knows what to do with "" (neither
  // toggle pressed), and it cannot un-know a value we invented for it.
  it("createNetwork response missing authMode/configChangedAt (older control-plane) passes the absence through, inventing neither", async () => {
    const f = mockFetch(200, { id: "net1", proxyServerId: "s-proxy", region: "na-1", createdAt: "t" });
    vi.stubGlobal("fetch", f);
    const n = await createNetwork({ account: "acct1", userId: "user-1" }, "s-proxy");
    expect(n.authMode).toBe("");
    expect(n.configChangedAt).toBe("");
  });

  it("deleteNetwork DELETEs by id scoped to the account", async () => {
    const f = mockFetch(200, {});
    vi.stubGlobal("fetch", f);
    await deleteNetwork({ account: "acct1", userId: "user-1" }, "net1");
    expect(f.mock.calls[0][0]).toContain("/v1/networks/net1");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("DELETE");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
  });

  it("listNetworks GETs and unwraps the networks array scoped to the account", async () => {
    const f = mockFetch(200, { networks: [{ id: "net1", proxyServerId: "s-proxy", region: "na-1", createdAt: "t", proxyServerIds: ["s-proxy", "s-proxy-eu"], authMode: "offline", configChangedAt: "t2" }] });
    vi.stubGlobal("fetch", f);
    const ns = await listNetworks({ account: "acct1", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/networks");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    expect(ns).toHaveLength(1);
    expect(ns[0]).toEqual({ id: "net1", proxyServerId: "s-proxy", region: "na-1", createdAt: "t", proxyServerIds: ["s-proxy", "s-proxy-eu"], authMode: "offline", configChangedAt: "t2" });
  });

  it("listNetworks defaults to [] when networks is absent", async () => {
    vi.stubGlobal("fetch", mockFetch(200, {}));
    const ns = await listNetworks({ account: "acct1", userId: "user-1" });
    expect(ns).toEqual([]);
  });

  it("attachServerToNetwork POSTs serverId+private scoped to the account", async () => {
    const f = mockFetch(200, { id: "s1", state: "running", networkId: "net1", publicJoinDisabled: true, networkPort: 25577 });
    vi.stubGlobal("fetch", f);
    const srv = await attachServerToNetwork({ account: "acct1", userId: "user-1" }, "net1", "s1", true);
    expect(f.mock.calls[0][0]).toContain("/v1/networks/net1/servers");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ serverId: "s1", private: true });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    expect(srv.networkId).toBe("net1");
    expect(srv.publicJoinDisabled).toBe(true);
    expect(srv.networkPort).toBe(25577);
  });

  // Multi-region networks (task 12): AttachProxy adds an owned VELOCITY
  // server as networkId's proxy for its own node, growing the network into
  // a new region.
  it("attachProxyToNetwork POSTs serverId scoped to the account, to /proxies", async () => {
    const f = mockFetch(200, { id: "net1", proxyServerId: "s-proxy-na", region: "na-1", createdAt: "t", proxyServerIds: ["s-proxy-na", "s-proxy-eu"] });
    vi.stubGlobal("fetch", f);
    const n = await attachProxyToNetwork({ account: "acct1", userId: "user-1" }, "net1", "s-proxy-eu");
    expect(f.mock.calls[0][0]).toContain("/v1/networks/net1/proxies");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ serverId: "s-proxy-eu" });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    expect(n.proxyServerIds).toEqual(["s-proxy-na", "s-proxy-eu"]);
  });

  // SetNetworkAuthMode (task 6/8): POSTs to the :set-auth-mode custom verb,
  // mirrors setBedrockCrossplay's shape — the panel sends only what the RPC
  // needs (mode), never asserting its own validation the server already owns.
  it("setNetworkAuthMode POSTs mode scoped to the account, to :set-auth-mode", async () => {
    const f = mockFetch(200, { id: "net1", proxyServerId: "s-proxy-na", region: "na-1", createdAt: "t", proxyServerIds: ["s-proxy-na"], authMode: "offline", configChangedAt: "t2" });
    vi.stubGlobal("fetch", f);
    const n = await setNetworkAuthMode({ account: "acct1", userId: "user-1" }, "net1", "offline");
    expect(f.mock.calls[0][0]).toContain("/v1/networks/net1:set-auth-mode");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ mode: "offline" });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    expect(n.authMode).toBe("offline");
    expect(n.configChangedAt).toBe("t2");
  });

  it("detachServerFromNetwork DELETEs scoped to the account", async () => {
    const f = mockFetch(200, { id: "s1", state: "running", networkId: "" });
    vi.stubGlobal("fetch", f);
    const srv = await detachServerFromNetwork({ account: "acct1", userId: "user-1" }, "net1", "s1");
    expect(f.mock.calls[0][0]).toContain("/v1/networks/net1/servers/s1");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("DELETE");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    expect(srv.id).toBe("s1");
  });

  // ListAttachableProxies (final review #1, 2026-08-16): server-side
  // replacement for the panel's own client-side "which of my proxies could
  // join this network" computation, which used to compare node_label (a
  // display string, not a key) across servers.
  it("listAttachableProxies GETs scoped to the account and unwraps proxies", async () => {
    const f = mockFetch(200, { proxies: [{ id: "px-eu", hostname: "px-eu.truetick.gg", nodeLabel: "EU" }] });
    vi.stubGlobal("fetch", f);
    const proxies = await listAttachableProxies({ account: "acct1", userId: "user-1" }, "net1");
    expect(f.mock.calls[0][0]).toContain("/v1/networks/net1/attachable-proxies");
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct1");
    expect(proxies).toEqual([{ id: "px-eu", hostname: "px-eu.truetick.gg", nodeLabel: "EU" }]);
  });

  it("listAttachableProxies defaults to [] when proxies is absent", async () => {
    const f = mockFetch(200, {});
    vi.stubGlobal("fetch", f);
    const proxies = await listAttachableProxies({ account: "acct1", userId: "user-1" }, "net1");
    expect(proxies).toEqual([]);
  });

  // adminSetAccountMaxServers (final review #3, 2026-08-16): mirrors
  // adminSetAccountMaxRam's wire shape — no prior test covered that one
  // either, so this establishes the pattern for both.
  it("adminSetAccountMaxServers POSTs maxServers to /max-servers, scoped to the admin's account", async () => {
    const f = mockFetch(200, { maxServers: 8 });
    vi.stubGlobal("fetch", f);
    const r = await adminSetAccountMaxServers("acct-target", 8, { account: "acct-admin", userId: "user-1" });
    expect(f.mock.calls[0][0]).toContain("/v1/admin/accounts/acct-target/max-servers");
    expect((f.mock.calls[0][1] as RequestInit).method).toBe("POST");
    expect(JSON.parse((f.mock.calls[0][1] as RequestInit).body as string)).toEqual({ maxServers: 8 });
    expect(headers(f.mock.calls[0])["x-account-id"]).toBe("acct-admin");
    expect(r.maxServers).toBe(8);
  });

  it("getAccountLimits unwraps maxServers alongside maxRamMb", async () => {
    const f = mockFetch(200, { maxRamMb: 16384, maxServers: 5 });
    vi.stubGlobal("fetch", f);
    const limits = await getAccountLimits({ account: "acct1", userId: "user-1" });
    expect(limits.maxRamMb).toBe(16384);
    expect(limits.maxServers).toBe(5);
  });
});

// Panel actions are serialized per browser tab by Next — one hung control-plane
// call froze EVERY button in the tab until a manual refresh (user complaint
// 2026-07-23). Every cp() call must carry an abort timeout, and a timeout must
// surface as an honest, actionable ApiError rather than a raw DOMException.
describe("cp timeout", () => {
  it("passes an AbortSignal to fetch", async () => {
    const f = mockFetch(200, { id: "s1", state: "running" });
    vi.stubGlobal("fetch", f);
    await getServer("s1", { account: "owner1", userId: "user-1" });
    const init = f.mock.calls[0][1] as RequestInit;
    expect(init.signal).toBeInstanceOf(AbortSignal);
  });

  it("maps a TimeoutError abort to an honest 408 ApiError", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(
      new DOMException("The operation was aborted due to timeout", "TimeoutError"),
    ));
    await expect(getServer("s1", { account: "owner1", userId: "user-1" })).rejects.toMatchObject({
      status: 408,
      message: "Request timed out. The operation may still be running.",
    });
  });
});
