import { describe, expect, it } from "vitest";
import { slotViews, worldLabel, rulesLabel } from "@/lib/craftSlots";
import { draftReducer, initialDraft, derive, type Draft, type DraftAction } from "@/lib/serverDraft";
import type { Region } from "@/lib/api";

const cap = { coresUsable: 4, coresUsed: 0, ramUsableMb: 16384, ramUsedMb: 0, activeServers: 0, cpusPerServer: 1, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] };
const na: Region = { region: "na", label: "North America", available: true, capacity: cap, freeAvailable: true };
const start = () => initialDraft({ regions: [na], ramMax: 16384, defaultVersion: "26.3" });
const views = (...as: DraftAction[]) => {
  const d: Draft = as.reduce(draftReducer, start());
  return Object.fromEntries(slotViews(d, derive(d, { cap, regions: [na], accountCap: 0, count: 0, grantHours: 20, discountBps: 0 })).map(v => [v.id, v]));
};

describe("slotViews", () => {
  it("nine slots in three rows, in spec order", () => {
    const d = start();
    const v = slotViews(d, derive(d, { cap, regions: [na], accountCap: 0, count: 0, grantHours: 20, discountBps: 0 }));
    expect(v.map(s => s.id)).toEqual(["game", "version", "world", "rules", "who", "name", "region", "power", "uptime"]);
    expect(v.map(s => s.row)).toEqual(["Game", "Game", "Game", "Community", "Community", "Community", "Hosting", "Hosting", "Hosting"]);
  });
  it("fresh draft: everything default except the name, which is needed", () => {
    const v = views();
    expect(v.name).toMatchObject({ state: "need", value: "Name it" });
    for (const id of ["game", "version", "world", "rules", "who", "region", "power", "uptime"]) expect(v[id].state).toBe("default");
    expect(v.rules.value).toBe("Survival · Easy");
    expect(v.world.value).toBe("Normal");
    expect(v.uptime.value).toBe("When you play");
    expect(v.who.value).toBe("Anyone can join");
  });
  it("a recipe marks its slots set", () => {
    const v = views({ type: "recipe", id: "creative" });
    expect(v.game.state).toBe("set");
    expect(v.world).toMatchObject({ state: "set", value: "Superflat" });
    expect(v.rules).toMatchObject({ state: "set", value: "Creative · Peaceful" });
    expect(v.region.state).toBe("default");
  });
  it("who is never 'set' (nothing to pick before A0)", () => {
    expect(views({ type: "recipe", id: "smp" }).who.state).toBe("default");
  });
  it("modpack without a chosen version needs the version slot", () => {
    expect(views({ type: "mode", mode: "modpack" }).version).toMatchObject({ state: "need", value: "Pick a pack" });
    const v = views({ type: "mode", mode: "modpack" }, { type: "modpack", sel: { platform: "MODRINTH", ref: "p", version: "v1", title: "ATM 10" } });
    expect(v.version).toMatchObject({ state: "set", value: "ATM 10" });
  });
  it("locks carry their reason", () => {
    const v = views({ type: "plan", plan: "free" });
    expect(v.game.state).toBe("locked");
    expect(v.game.lockReason).toMatch(/Free runs plugin servers only/);
    expect(v.power.state).toBe("locked");
  });
  it("proxy shows Network / Velocity", () => {
    const v = views({ type: "recipe", id: "network" });
    expect(v.game.value).toBe("Network");
    expect(v.version.value).toBe("Velocity");
    expect(v.uptime.value).toBe("Always on");
  });
});

describe("labels", () => {
  it("unknown level types from Classic show as Custom", () => {
    expect(worldLabel("skygrid")).toBe("Custom (skygrid)");
    expect(worldLabel("AMPLIFIED")).toBe("Amplified");
  });
  it("explicit survival/easy read the same as the defaults; hardcore is appended", () => {
    expect(rulesLabel({ gamemode: "survival", difficulty: "easy", hardcore: "" })).toBe("Survival · Easy");
    expect(rulesLabel({ gamemode: "", difficulty: "hard", hardcore: "true" })).toBe("Survival · Hard · Hardcore");
  });
});
