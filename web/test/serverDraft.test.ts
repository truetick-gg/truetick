import { describe, expect, it } from "vitest";
import { draftReducer, initialDraft, derive, draftFields, regionOptions, classicFooterReason, type Draft, type DeriveCtx } from "@/lib/serverDraft";
import type { Region } from "@/lib/api";

const cap = { coresUsable: 4, coresUsed: 0, ramUsableMb: 16384, ramUsedMb: 0, activeServers: 0, cpusPerServer: 1, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] };
const capFull = { ...cap, coresUsed: 4 };
const na: Region = { region: "na", label: "North America", available: true, capacity: cap, freeAvailable: true };
const eu: Region = { region: "eu", label: "Europe", available: true, capacity: cap, freeAvailable: false };
const full: Region = { region: "sa", label: "South America", available: true, capacity: capFull, freeAvailable: false };

const base = () => initialDraft({ regions: [na, eu], ramMax: 16384, defaultVersion: "26.3" });
const ctx = (o: Partial<DeriveCtx> = {}): DeriveCtx => ({ cap, regions: [na, eu], accountCap: 5, count: 0, grantHours: 20, discountBps: 0, ...o });
const run = (d: Draft, ...as: Parameters<typeof draftReducer>[1][]) => as.reduce(draftReducer, d);

describe("initialDraft", () => {
  it("mirrors the Classic defaults", () => {
    const d = base();
    expect(d).toMatchObject({ plan: "metered", mode: "plugins", engine: "PAPER", version: "26.3", region: "na", ram: 4096, recipe: null, touched: [] });
  });
  it("caps RAM at the account ceiling and picks the first available region", () => {
    const d = initialDraft({ regions: [{ ...na, available: false }, eu], ramMax: 2048, defaultVersion: "26.3" });
    expect(d.ram).toBe(2048);
    expect(d.region).toBe("eu");
  });
  it("a modpack deep-link starts in modpack mode on the Modpack recipe", () => {
    const d = initialDraft({ regions: [na], ramMax: 16384, defaultVersion: "26.3", initialModpack: true });
    expect(d.mode).toBe("modpack");
    expect(d.recipe).toEqual({ id: "modpack", modified: false });
  });
});

describe("draftReducer — Classic semantics", () => {
  it("Free forces plugins / PAPER / 2048 MB and blocks other modes", () => {
    const d = run(base(), { type: "mode", mode: "mods" }, { type: "plan", plan: "free" });
    expect(d).toMatchObject({ plan: "free", mode: "plugins", engine: "PAPER", ram: 2048 });
    expect(draftReducer(d, { type: "mode", mode: "modpack" })).toBe(d);
    expect(draftReducer(d, { type: "ram", ram: 8192 })).toBe(d);
  });
  it("mode sets the default engine; proxy raises RAM to at least 2048", () => {
    expect(run(base(), { type: "mode", mode: "mods" }).engine).toBe("FABRIC");
    const low = { ...base(), ram: 2048 };
    expect(run(low, { type: "mode", mode: "proxy" })).toMatchObject({ engine: "VELOCITY", ram: 2048 });
    expect(run(base(), { type: "mode", mode: "proxy" }).ram).toBe(4096);
  });
  it("lower-cases the name", () => {
    expect(run(base(), { type: "name", name: "Survival" }).name).toBe("survival");
  });
  it("hardcore locks difficulty to hard", () => {
    const d = run(base(), { type: "rules", patch: { hardcore: "true" } });
    expect(d.rules).toEqual({ gamemode: "", difficulty: "hard", hardcore: "true" });
  });
  it("an identical modpack selection is a no-op (no rerender loop)", () => {
    const sel = { platform: "MODRINTH", ref: "p1", version: "v1", title: "Pack" };
    const d = run(base(), { type: "mode", mode: "modpack" }, { type: "modpack", sel });
    expect(draftReducer(d, { type: "modpack", sel: { ...sel } })).toBe(d);
  });
});

describe("draftReducer — recipes", () => {
  it("SMP fills game/version/world/rules and leaves name, region and RAM alone", () => {
    const start = run(base(), { type: "name", name: "mine" }, { type: "region", region: "eu" }, { type: "ram", ram: 8192 });
    const d = run(start, { type: "recipe", id: "smp" });
    expect(d).toMatchObject({ mode: "plugins", engine: "PAPER", name: "mine", region: "eu", ram: 8192, recipe: { id: "smp", modified: false } });
    expect(d.rules).toEqual({ gamemode: "", difficulty: "normal", hardcore: "" });
    expect(d.touched).toEqual(expect.arrayContaining(["game", "version", "world", "rules"]));
  });
  it("editing a recipe slot marks it modified; name/region/RAM do not", () => {
    const d = run(base(), { type: "recipe", id: "smp" }, { type: "name", name: "abc" }, { type: "region", region: "eu" }, { type: "ram", ram: 6144 });
    expect(d.recipe?.modified).toBe(false);
    expect(run(d, { type: "world", patch: { levelType: "AMPLIFIED" } }).recipe?.modified).toBe(true);
  });
  it("Creative build sets superflat + creative + peaceful", () => {
    const d = run(base(), { type: "recipe", id: "creative" });
    expect(d.world.levelType).toBe("FLAT");
    expect(d.rules).toEqual({ gamemode: "creative", difficulty: "peaceful", hardcore: "" });
  });
  it("switching recipe replaces rules wholesale (Hardcore → SMP clears hardcore)", () => {
    const d = run(base(), { type: "recipe", id: "hardcore" }, { type: "recipe", id: "smp" });
    expect(d.rules.hardcore).toBe("");
  });
  it("Network: Velocity, Always on (flat), RAM floor 2048", () => {
    const d = run({ ...base(), ram: 2048 }, { type: "recipe", id: "network" });
    expect(d).toMatchObject({ mode: "proxy", engine: "VELOCITY", plan: "flat", ram: 2048 });
    expect(d.touched).toContain("uptime");
  });
  it("free + modded recipe switches to metered with a visible notice; a manual uptime pick clears it", () => {
    const d = run(base(), { type: "plan", plan: "free" }, { type: "recipe", id: "modded" });
    expect(d).toMatchObject({ plan: "metered", mode: "mods", engine: "FABRIC" });
    expect(d.notice).toMatch(/Free runs plugin servers only/);
    expect(run(d, { type: "plan", plan: "flat" }).notice).toBe("");
  });
  it("free + network recipe switches to Always on with a notice", () => {
    const d = run(base(), { type: "plan", plan: "free" }, { type: "recipe", id: "network" });
    expect(d.plan).toBe("flat");
    expect(d.notice).toMatch(/Always on/);
  });
  it("free + SMP stays Free at 2 GB (no bypass)", () => {
    const d = run(base(), { type: "plan", plan: "free" }, { type: "recipe", id: "smp" });
    expect(d).toMatchObject({ plan: "free", mode: "plugins", ram: 2048, notice: "" });
  });
});

describe("derive — gates", () => {
  it("valid name + capacity → can create, no reason", () => {
    const x = derive(run(base(), { type: "name", name: "survival" }), ctx());
    expect(x.canCreate).toBe(true);
    expect(x.blockReason).toBe("");
    expect(x.slots).toBe(4);
  });
  it("reason order: name first", () => {
    expect(derive(base(), ctx()).blockReason).toBe("Name your server first.");
    expect(derive(run(base(), { type: "name", name: "a" }), ctx()).blockReason).toMatch(/3\+ chars/);
  });
  // Final review I1: modpack mode without a chosen pack version used to be
  // creatable — the action then fell through to a plain Paper server.
  it("modpack mode needs a pack version, reason right after the name", () => {
    const mp = run(base(), { type: "name", name: "abc" }, { type: "mode", mode: "modpack" });
    expect(derive(mp, ctx()).canCreate).toBe(false);
    expect(derive(mp, ctx()).blockReason).toBe("Pick a modpack and its version.");
    const noV = run(mp, { type: "modpack", sel: { platform: "MODRINTH", ref: "p", version: "", title: "ATM" } });
    expect(derive(noV, ctx()).canCreate).toBe(false);
    expect(derive(noV, ctx({ count: 5 })).blockReason).toBe("Pick a modpack and its version.");
    expect(derive(run(mp, { type: "name", name: "" }), ctx()).blockReason).toBe("Name your server first.");
    const withV = run(noV, { type: "modpack", sel: { platform: "MODRINTH", ref: "p", version: "v1", title: "ATM" } });
    expect(derive(withV, ctx()).canCreate).toBe(true);
    expect(derive(withV, ctx()).blockReason).toBe("");
  });
  it("account cap", () => {
    const x = derive(run(base(), { type: "name", name: "abc" }), ctx({ count: 5 }));
    expect(x.canCreate).toBe(false);
    expect(x.blockReason).toMatch(/Server limit reached/);
  });
  it("region at capacity", () => {
    const d = run(initialDraft({ regions: [full], ramMax: 16384, defaultVersion: "26.3" }), { type: "name", name: "abc" });
    const x = derive(d, ctx({ regions: [full] }));
    expect(x.atCapacity).toBe(true);
    expect(x.blockReason).toBe("South America is at capacity, and we don't oversell. Pick another region.");
  });
  it("Free in a region without a free pool is blocked", () => {
    const d = run(base(), { type: "name", name: "abc" }, { type: "region", region: "eu" }, { type: "plan", plan: "free" });
    expect(derive(d, ctx()).blockReason).toMatch(/Free isn't available in this region yet/);
  });
  it("modded below 4 GB is blocked; proxy is not held to the modded floor", () => {
    const d = run(base(), { type: "name", name: "abc" }, { type: "mode", mode: "mods" }, { type: "ram", ram: 2048 });
    expect(derive(d, ctx()).blockReason).toBe("Modded servers need at least 4 GB.");
    const p = run(base(), { type: "name", name: "abc" }, { type: "mode", mode: "proxy" });
    expect(derive(p, ctx()).canCreate).toBe(true);
  });
  it("2 GB account ceiling + Modded recipe: blocked with the floor reason, RAM not raised", () => {
    const d = run(initialDraft({ regions: [na], ramMax: 2048, defaultVersion: "26.3" }), { type: "name", name: "abc" }, { type: "recipe", id: "modded" });
    expect(d.ram).toBe(2048);
    const x = derive(d, ctx({ regions: [na] }));
    expect(x.canCreate).toBe(false);
    expect(x.blockReason).toBe("Modded servers need at least 4 GB.");
  });
  it("locks: Free locks game + power; proxy locks version/world/rules", () => {
    const f = derive(run(base(), { type: "plan", plan: "free" }), ctx());
    expect(Object.keys(f.locks).sort()).toEqual(["game", "power"]);
    const p = derive(run(base(), { type: "mode", mode: "proxy" }), ctx());
    expect(Object.keys(p.locks).sort()).toEqual(["rules", "version", "world"]);
  });
  it("labels: engine, modpack title, proxy", () => {
    expect(derive(base(), ctx()).engineLabel).toBe("Paper 26.3");
    const mp = run(base(), { type: "mode", mode: "modpack" }, { type: "modpack", sel: { platform: "MODRINTH", ref: "p", version: "v", title: "All The Mods 10" } });
    expect(derive(mp, ctx()).engineLabel).toBe("All The Mods 10");
    expect(derive(run(base(), { type: "mode", mode: "proxy" }), ctx()).engineLabel).toBe("Velocity proxy");
  });
  it("free chip only when grant hours are known AND a region opted in", () => {
    expect(derive(base(), ctx({ grantHours: null })).freeChipVisible).toBe(false);
    expect(derive(base(), ctx({ regions: [eu] })).freeChipVisible).toBe(false);
    expect(derive(base(), ctx()).freeChipVisible).toBe(true);
  });
});

describe("regionOptions", () => {
  it("copies Classic's suffixes", () => {
    const opts = regionOptions([na, { ...eu, available: false }, full], cap, 4096, false);
    expect(opts.map(o => [o.region, o.disabled, o.suffix])).toEqual([
      ["na", false, ""], ["eu", true, " · temporarily unavailable"], ["sa", true, " · at capacity"],
    ]);
    expect(regionOptions([eu], cap, 2048, true)[0].suffix).toBe(" · Free isn't available in this region yet");
  });
  it("no regions → one 'Default region' option on the global capacity", () => {
    expect(regionOptions([], cap, 4096, false)).toEqual([{ region: "na", label: "Default region", disabled: false, suffix: "" }]);
  });
});

describe("draftFields — the only FormData source", () => {
  const f = (d: Draft) => Object.fromEntries(draftFields(d));
  it("plugins: type + version + world + rules, no generator", () => {
    const d = run(base(), { type: "name", name: "abc" }, { type: "recipe", id: "hardcore" });
    expect(f(d)).toEqual({ plan: "metered", hostname: "abc", region: "na", ramMb: "4096", type: "PAPER", version: "26.3",
      levelSeed: "", levelType: "", gamemode: "", difficulty: "hard", hardcore: "true", motd: "" });
  });
  it("mods adds generatorSettings", () => {
    expect(f(run(base(), { type: "mode", mode: "mods" }))).toHaveProperty("generatorSettings", "");
  });
  it("modpack: no type/version; platform only once a version is chosen (Classic's hidden-field rule)", () => {
    const d = run(base(), { type: "mode", mode: "modpack" }, { type: "modpack", sel: { platform: "MODRINTH", ref: "proj-atm10", version: "", title: "ATM" } });
    const out = f(d);
    expect(out).not.toHaveProperty("type");
    expect(out).not.toHaveProperty("version");
    expect(out).toMatchObject({ modpackPlatform: "", modpackRef: "proj-atm10", modpackVersion: "" });
    const withV = f(run(d, { type: "modpack", sel: { platform: "MODRINTH", ref: "proj-atm10", version: "v9", title: "ATM" } }));
    expect(withV).toMatchObject({ modpackPlatform: "MODRINTH", modpackVersion: "v9" });
  });
  it("proxy: type VELOCITY, no version, no world/rules", () => {
    const out = f(run(base(), { type: "recipe", id: "network" }));
    expect(out.type).toBe("VELOCITY");
    for (const k of ["version", "levelType", "levelSeed", "gamemode", "difficulty", "hardcore"]) expect(out).not.toHaveProperty(k);
  });
  it("never emits pvp", () => {
    expect(draftFields(base()).some(([k]) => k === "pvp")).toBe(false);
  });
});

// UI/UX wave 1 (D): /signup?intent=free lands on /dashboard/servers/new?plan=free.
// The draft starts on Free with Free's own shape (plugins, Paper, 2 GB) — the
// same reshaping a click on the Free card does, not just the plan field.
describe("initialDraft — initial plan", () => {
  it("starts on Free, shaped like a Free pick", () => {
    const d = initialDraft({ regions: [na, eu], ramMax: 16384, defaultVersion: "26.3", initialPlan: "free" });
    expect(d.plan).toBe("free");
    expect(d.mode).toBe("plugins");
    expect(d.engine).toBe("PAPER");
    expect(d.ram).toBe(2048);
  });

  it("ignores a Free plan when a modpack deep link is also present (Free can't run modpacks)", () => {
    const d = initialDraft({ regions: [na, eu], ramMax: 16384, defaultVersion: "26.3", initialPlan: "free", initialModpack: true });
    expect(d.plan).toBe("metered");
    expect(d.mode).toBe("modpack");
  });

  it("defaults to metered without an initial plan", () => {
    expect(base().plan).toBe("metered");
  });
});

// Review I1: Free is shown only when some region has a free pool. ?plan=free
// must not park the draft on a hidden plan, and must pick a free-enabled region.
describe("initialDraft — initial Free plan needs a free region", () => {
  it("starts Free in the first available region that has a free pool", () => {
    const d = initialDraft({ regions: [eu, na], ramMax: 16384, defaultVersion: "26.3", initialPlan: "free" });
    expect(d.plan).toBe("free");
    expect(d.region).toBe("na");
  });

  it("stays metered when no region offers Free", () => {
    const d = initialDraft({ regions: [eu, full], ramMax: 16384, defaultVersion: "26.3", initialPlan: "free" });
    expect(d.plan).toBe("metered");
  });
});

// Review M2: Classic's footer must not repeat the name field's own hint, and
// capacity / server limit already have their own footer lines.
describe("classicFooterReason", () => {
  it("names the empty name", () => {
    expect(classicFooterReason(derive(base(), ctx()), base())).toBe("Name your server first.");
  });
  it("stays quiet about an invalid name — the field says it", () => {
    const d = draftReducer(base(), { type: "name", name: "X!" });
    expect(classicFooterReason(derive(d, ctx()), d)).toBe("");
  });
  it("stays quiet at the server limit — the footer has its own line", () => {
    const d = draftReducer(base(), { type: "name", name: "smp" });
    expect(classicFooterReason(derive(d, ctx({ count: 5 })), d)).toBe("");
  });
});

// Wave 1 tail: the calculator's "Start with flat" carries plan=flat through
// signup to the create form. Flat has no region gate and runs modpacks, so it
// applies even alongside a modpack deep link.
describe("initialDraft — initial Flat plan", () => {
  it("starts on Flat", () => {
    expect(initialDraft({ regions: [na, eu], ramMax: 16384, defaultVersion: "26.3", initialPlan: "flat" }).plan).toBe("flat");
  });
  it("keeps Flat alongside a modpack deep link", () => {
    const d = initialDraft({ regions: [na, eu], ramMax: 16384, defaultVersion: "26.3", initialPlan: "flat", initialModpack: true });
    expect(d.plan).toBe("flat");
    expect(d.mode).toBe("modpack");
  });
});
