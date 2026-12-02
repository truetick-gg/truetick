import { describe, it, expect, vi, beforeEach } from "vitest";

// Stub server-only guard so the module loads under vitest.
vi.mock("server-only", () => ({}));

// Mock the session module.
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
  })),
}));

// Track createServer calls.
const api = {
  createServer: vi.fn(async () => ({
    id: "survival", accountId: "acc1", hostname: "survival.truetick.gg",
    container: "mc_survival", addr: "", state: "stopped",
  })),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
};
vi.mock("@/lib/api", () => api);

// Track trackServerEvent calls (Task A4: free-create-success).
vi.mock("@/lib/analytics", () => ({ trackServerEvent: vi.fn() }));

// Stub Next.js server primitives imported by actions.ts.
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
// redirect throws NEXT_REDIRECT in the real module; make it a no-op in tests.
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

// ──────────────────────────────────────────────────────────────────────────────
// createServerAction — world seed + world type
// ──────────────────────────────────────────────────────────────────────────────
describe("createServerAction — world seed + world type", () => {
  beforeEach(() => vi.clearAllMocks());

  function makeForm(fields: Record<string, string>): FormData {
    const fd = new FormData();
    for (const [k, v] of Object.entries(fields)) fd.append(k, v);
    return fd;
  }

  const base = {
    hostname: "survival",
    ramMb: "4096",
    type: "PAPER",
    version: "1.20.6",
    plan: "metered",
    region: "na",
  };

  it("maps levelSeed → properties['level-seed'] when provided", async () => {
    const { createServerAction } = await import("@/app/actions");
    await createServerAction("", makeForm({ ...base, levelSeed: "12345" }));
    expect(api.createServer).toHaveBeenCalledOnce();
    const call = (api.createServer.mock.calls[0] as unknown[])[0] as { properties: Record<string, string> };
    expect(call.properties["level-seed"]).toBe("12345");
  });

  it("does NOT set level-seed when levelSeed is empty", async () => {
    const { createServerAction } = await import("@/app/actions");
    await createServerAction("", makeForm({ ...base, levelSeed: "" }));
    expect(api.createServer).toHaveBeenCalledOnce();
    const call = (api.createServer.mock.calls[0] as unknown[])[0] as { properties: Record<string, string> };
    expect(call.properties["level-seed"]).toBeUndefined();
  });

  it("maps levelType → properties['level-type'] in plugins mode (type=PAPER)", async () => {
    const { createServerAction } = await import("@/app/actions");
    await createServerAction("", makeForm({ ...base, levelType: "FLAT" }));
    expect(api.createServer).toHaveBeenCalledOnce();
    const call = (api.createServer.mock.calls[0] as unknown[])[0] as { properties: Record<string, string> };
    expect(call.properties["level-type"]).toBe("FLAT");
  });

  it("maps both levelSeed and levelType together in plugins mode", async () => {
    const { createServerAction } = await import("@/app/actions");
    await createServerAction("", makeForm({ ...base, levelSeed: "myseed", levelType: "FLAT" }));
    expect(api.createServer).toHaveBeenCalledOnce();
    const call = (api.createServer.mock.calls[0] as unknown[])[0] as { properties: Record<string, string> };
    expect(call.properties["level-seed"]).toBe("myseed");
    expect(call.properties["level-type"]).toBe("FLAT");
  });

  it("maps levelSeed + levelType in mods mode (type=FABRIC)", async () => {
    const { createServerAction } = await import("@/app/actions");
    await createServerAction("", makeForm({
      ...base,
      ramMb: "4096",
      type: "FABRIC",
      levelSeed: "fabricseed",
      levelType: "AMPLIFIED",
    }));
    expect(api.createServer).toHaveBeenCalledOnce();
    const call = (api.createServer.mock.calls[0] as unknown[])[0] as { properties: Record<string, string> };
    expect(call.properties["level-seed"]).toBe("fabricseed");
    expect(call.properties["level-type"]).toBe("AMPLIFIED");
  });

  it("trims whitespace from levelSeed", async () => {
    const { createServerAction } = await import("@/app/actions");
    await createServerAction("", makeForm({ ...base, levelSeed: "  trimme  " }));
    expect(api.createServer).toHaveBeenCalledOnce();
    const call = (api.createServer.mock.calls[0] as unknown[])[0] as { properties: Record<string, string> };
    expect(call.properties["level-seed"]).toBe("trimme");
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// createServerAction — reserved hostname pre-check
// Mirrors the backend's isReservedLabel guard (internal/api/hostnames.go) as a
// friendly early rejection — must return BEFORE the API call, never reach it.
// ──────────────────────────────────────────────────────────────────────────────
describe("createServerAction — reserved hostname pre-check", () => {
  beforeEach(() => vi.clearAllMocks());

  function makeForm(fields: Record<string, string>): FormData {
    const fd = new FormData();
    for (const [k, v] of Object.entries(fields)) fd.append(k, v);
    return fd;
  }

  const base = {
    hostname: "api",
    ramMb: "4096",
    type: "PAPER",
    version: "1.20.6",
    plan: "metered",
    region: "na",
  };

  it("reserved hostname → honest error BEFORE the API call", async () => {
    const { createServerAction } = await import("@/app/actions");
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("That name is reserved. Pick another.");
    expect(api.createServer).not.toHaveBeenCalled();
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// createServerAction — honest error mapping (409/400/5xx)
// The old catch-all said "name is taken" for ANY backend failure — a lie when
// the real cause was e.g. a region without modpack support (CF_API_KEY gap).
// ──────────────────────────────────────────────────────────────────────────────
describe("createServerAction — honest error mapping", () => {
  beforeEach(() => vi.clearAllMocks());

  function makeForm(fields: Record<string, string>): FormData {
    const fd = new FormData();
    for (const [k, v] of Object.entries(fields)) fd.append(k, v);
    return fd;
  }

  const base = {
    hostname: "survival",
    ramMb: "4096",
    type: "PAPER",
    version: "1.20.6",
    plan: "metered",
    region: "eu",
  };

  it("409 → name is taken", async () => {
    const { createServerAction } = await import("@/app/actions");
    api.createServer.mockRejectedValueOnce(new api.ApiError(409, '{"code":6,"message":"that name is taken"}'));
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("That name is taken. Try another hostname.");
  });

  it("400 with a modpack message → modpack-region copy (not 'name invalid')", async () => {
    const { createServerAction } = await import("@/app/actions");
    api.createServer.mockRejectedValueOnce(new api.ApiError(400,
      '{"code":9,"message":"modpack hosting is not available in this region yet — pick another region"}'));
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("Modpack hosting is not available in this region yet. Pick another region.");
  });

  it("400 with a region-unavailable message → region copy (unchanged)", async () => {
    const { createServerAction } = await import("@/app/actions");
    api.createServer.mockRejectedValueOnce(new api.ApiError(400, '{"code":9,"message":"region \\"mars\\" unavailable"}'));
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("That region is unavailable. Pick another.");
  });

  it("400 otherwise → name invalid (unchanged)", async () => {
    const { createServerAction } = await import("@/app/actions");
    api.createServer.mockRejectedValueOnce(new api.ApiError(400, '{"code":3,"message":"invalid server id"}'));
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("That name is invalid. Try another hostname.");
  });

  it("400 with errFreeEmailUnverified message → verify-email copy (not 'name invalid')", async () => {
    const { createServerAction } = await import("@/app/actions");
    api.createServer.mockRejectedValueOnce(new api.ApiError(400,
      '{"code":9,"message":"verify your email to create a free server"}'));
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("Verify your email to create a free server. Check your inbox.");
  });

  it("400 with errFreeRegionUnavailable message → free-region copy (not the generic region copy)", async () => {
    const { createServerAction } = await import("@/app/actions");
    api.createServer.mockRejectedValueOnce(new api.ApiError(400,
      '{"code":9,"message":"free plan is not available in this region yet"}'));
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("Free isn't available in this region yet. Pick another region.");
  });

  it("429 with errFreeOneServer message → one-free-server copy (not 'top up')", async () => {
    const { createServerAction } = await import("@/app/actions");
    api.createServer.mockRejectedValueOnce(new api.ApiError(429,
      '{"code":8,"message":"one free server per account"}'));
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("You already have a free server. Delete it or switch it to a paid plan to create another.");
  });

  it("429 otherwise → generic cap/disk copy (unchanged)", async () => {
    const { createServerAction } = await import("@/app/actions");
    api.createServer.mockRejectedValueOnce(new api.ApiError(429,
      '{"code":8,"message":"account server cap reached"}'));
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("Server limit reached or node low on disk. Delete a server or top up.");
  });

  it("500 → honest our-side failure, NOT 'name is taken'", async () => {
    const { createServerAction } = await import("@/app/actions");
    api.createServer.mockRejectedValueOnce(new api.ApiError(500, '{"code":13,"message":"internal error"}'));
    const msg = await createServerAction("", makeForm(base));
    expect(msg).toBe("Something failed on our side, so the server wasn't created. Try again in a moment.");
    expect(msg).not.toContain("taken");
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// createServerAction — free-tier plan (Task 10)
// plan="free" must pass through as-is (NOT collapse to "metered"), and the
// free-tier shape gates (RAM, mode) must reject BEFORE the API call — mirrors
// internal/api/service.go's CreateServer gates (errFreeType/errFreeRAM).
// ──────────────────────────────────────────────────────────────────────────────
describe("createServerAction — free-tier plan", () => {
  beforeEach(() => vi.clearAllMocks());

  function makeForm(fields: Record<string, string>): FormData {
    const fd = new FormData();
    for (const [k, v] of Object.entries(fields)) fd.append(k, v);
    return fd;
  }

  const freeBase = {
    hostname: "survival",
    ramMb: "2048",
    type: "PAPER",
    version: "1.20.6",
    plan: "free",
    region: "na",
  };

  it("plan=free passes through to the API as \"free\" (not collapsed to metered) with ramMb 2048", async () => {
    const { createServerAction } = await import("@/app/actions");
    const msg = await createServerAction("", makeForm(freeBase));
    // No error string on the success path — redirect() throws NEXT_REDIRECT in
    // real code; the mocked no-op just falls through (undefined), same as the
    // existing level-seed/level-type tests above which never assert msg.
    expect(msg).toBeUndefined();
    expect(api.createServer).toHaveBeenCalledOnce();
    const call = (api.createServer.mock.calls[0] as unknown[])[0] as { plan: string; ramMb: number };
    expect(call.plan).toBe("free");
    expect(call.ramMb).toBe(2048);
  });

  it("free + mods (loader type) → honest error BEFORE the API call", async () => {
    const { createServerAction } = await import("@/app/actions");
    const msg = await createServerAction("", makeForm({ ...freeBase, type: "FABRIC", ramMb: "4096" }));
    expect(msg).toMatch(/Free plan supports Paper, Purpur or Vanilla/);
    expect(api.createServer).not.toHaveBeenCalled();
  });

  it("free + modpack → honest error BEFORE the API call", async () => {
    const { createServerAction } = await import("@/app/actions");
    const msg = await createServerAction("", makeForm({
      ...freeBase, ramMb: "4096", modpackPlatform: "MODRINTH", modpackRef: "atm10", modpackVersion: "v1",
    }));
    expect(msg).toMatch(/Free plan supports Paper, Purpur or Vanilla/);
    expect(api.createServer).not.toHaveBeenCalled();
  });

  it("free + ramMb != 2048 → honest error BEFORE the API call", async () => {
    const { createServerAction } = await import("@/app/actions");
    const msg = await createServerAction("", makeForm({ ...freeBase, ramMb: "4096" }));
    expect(msg).toMatch(/Free plan is fixed at 2048 MB/);
    expect(api.createServer).not.toHaveBeenCalled();
  });

  it("plan=\"bogus\" falls back to metered (honest default), never free", async () => {
    const { createServerAction } = await import("@/app/actions");
    await createServerAction("", makeForm({ ...freeBase, plan: "bogus", ramMb: "4096" }));
    expect(api.createServer).toHaveBeenCalledOnce();
    const call = (api.createServer.mock.calls[0] as unknown[])[0] as { plan: string };
    expect(call.plan).toBe("metered");
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// createServerAction — free-create-success tracking (Task A4)
// Outcome event: fires only on the free-tier success path, never for a paid
// plan create and never when the API call fails.
// ──────────────────────────────────────────────────────────────────────────────
describe("createServerAction — free-create-success tracking", () => {
  beforeEach(() => vi.clearAllMocks());

  function makeForm(fields: Record<string, string>): FormData {
    const fd = new FormData();
    for (const [k, v] of Object.entries(fields)) fd.append(k, v);
    return fd;
  }

  const freeBase = {
    hostname: "survival",
    ramMb: "2048",
    type: "PAPER",
    version: "1.20.6",
    plan: "free",
    region: "na",
  };

  it("tracks free-create-success on a successful free-plan create", async () => {
    const { createServerAction } = await import("@/app/actions");
    const { trackServerEvent } = await import("@/lib/analytics");
    await createServerAction("", makeForm(freeBase));
    expect(trackServerEvent).toHaveBeenCalledWith("free-create-success", expect.any(String));
  });

  it("does NOT track free-create-success for a metered-plan create", async () => {
    const { createServerAction } = await import("@/app/actions");
    const { trackServerEvent } = await import("@/lib/analytics");
    await createServerAction("", makeForm({ ...freeBase, plan: "metered", ramMb: "4096" }));
    expect(trackServerEvent).not.toHaveBeenCalledWith("free-create-success", expect.any(String));
  });

  it("does NOT track free-create-success when the API call fails", async () => {
    const { createServerAction } = await import("@/app/actions");
    const { trackServerEvent } = await import("@/lib/analytics");
    api.createServer.mockRejectedValueOnce(new api.ApiError(429,
      '{"code":8,"message":"free pool is full"}'));
    await createServerAction("", makeForm(freeBase));
    expect(trackServerEvent).not.toHaveBeenCalledWith("free-create-success", expect.any(String));
  });

  it("does NOT track free-create-success when a pre-API validation gate rejects (free + wrong RAM)", async () => {
    const { createServerAction } = await import("@/app/actions");
    const { trackServerEvent } = await import("@/lib/analytics");
    await createServerAction("", makeForm({ ...freeBase, ramMb: "4096" }));
    expect(api.createServer).not.toHaveBeenCalled();
    expect(trackServerEvent).not.toHaveBeenCalledWith("free-create-success", expect.any(String));
  });
});

// ──────────────────────────────────────────────────────────────────────────────
// createServerAction — game mode / difficulty / hardcore (spec 2026-09-22 §4.4)
// ──────────────────────────────────────────────────────────────────────────────
describe("createServerAction — game mode / difficulty / hardcore", () => {
  beforeEach(() => vi.clearAllMocks());

  function form(fields: Record<string, string>): FormData {
    const fd = new FormData();
    const base = { hostname: "survival", ramMb: "4096", type: "PAPER", version: "26.3", plan: "metered", region: "na" };
    for (const [k, v] of Object.entries({ ...base, ...fields })) fd.append(k, v);
    return fd;
  }
  async function props(fields: Record<string, string>) {
    const { createServerAction } = await import("@/app/actions");
    await createServerAction("", form(fields));
    expect(api.createServer).toHaveBeenCalledOnce();
    return ((api.createServer.mock.calls[0] as unknown[])[0] as { properties: Record<string, string> }).properties;
  }

  it("forwards allowed gamemode, difficulty and hardcore", async () => {
    const p = await props({ gamemode: "creative", difficulty: "peaceful", hardcore: "true" });
    expect(p.gamemode).toBe("creative");
    expect(p.difficulty).toBe("peaceful");
    expect(p.hardcore).toBe("true");
  });

  it("drops empty values (server defaults stay unsent)", async () => {
    const p = await props({ gamemode: "", difficulty: "", hardcore: "" });
    expect(p).not.toHaveProperty("gamemode");
    expect(p).not.toHaveProperty("difficulty");
    expect(p).not.toHaveProperty("hardcore");
  });

  it("drops values outside the allow-list", async () => {
    const p = await props({ gamemode: "spectator", difficulty: "insane", hardcore: "yes" });
    expect(p).not.toHaveProperty("gamemode");
    expect(p).not.toHaveProperty("difficulty");
    expect(p).not.toHaveProperty("hardcore");
  });

  it("never forwards pvp (it does not work on 26.x)", async () => {
    const p = await props({ pvp: "false" });
    expect(p).not.toHaveProperty("pvp");
  });
});
