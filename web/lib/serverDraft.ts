// The single state behind both create-server views, Classic and Guided
// (spec docs/superpowers/specs/2026-09-22-create-server-guided-builder-design.md §4).
// Every gate that decides whether Create is allowed lives in derive(), so the
// two views can never disagree about capacity, Free limits or RAM floors, and
// draftFields() is the one place a draft becomes the FormData createServerAction
// reads. The pickPlan/pickMode/canCreate logic below was moved here unchanged
// from CreateServerForm.tsx, with two intentional changes: in modpack mode
// engineLabel shows the picked pack's title instead of the generic "Modpack"
// that CreateServerForm.tsx:253 always showed, and canCreate is false in
// modpack mode until a pack version is chosen (the old form let that submit,
// and the action then created a plain Paper server).
import { fits, freeSlotsFor, type Capacity } from "@/lib/capacity";
import type { Region } from "@/lib/api";
import { parseLabel, serverHostname } from "@/lib/hostname";
import { validHostname, planEstimate, type Plan, type PlanEstimate } from "@/lib/createServer";
import { PLUGIN_TYPES, LOADER_TYPES } from "@/lib/minecraft";
import { RECIPES, type RecipeId } from "@/lib/recipes";

export type Mode = "plugins" | "mods" | "modpack" | "proxy";
export type SlotId = "game" | "version" | "world" | "rules" | "who" | "name" | "region" | "power" | "uptime";
export type ModpackSel = { platform: string; ref: string; version: string; title: string };
export type Rules = {
  gamemode: "" | "survival" | "creative" | "adventure";
  difficulty: "" | "peaceful" | "easy" | "normal" | "hard";
  hardcore: "" | "true";
};
export type World = { levelType: string; seed: string; generator: string };

export type Draft = {
  plan: Plan;
  mode: Mode;
  engine: string;
  version: string;
  modpack: ModpackSel | null;
  name: string;
  motd: string;
  region: string;
  ram: number;
  world: World;
  rules: Rules;
  recipe: { id: RecipeId; modified: boolean } | null;
  touched: SlotId[];
  notice: string;
};

export type DraftAction =
  | { type: "plan"; plan: Plan }
  | { type: "mode"; mode: Mode }
  | { type: "engine"; engine: string }
  | { type: "version"; version: string }
  | { type: "modpack"; sel: ModpackSel | null }
  | { type: "name"; name: string }
  | { type: "motd"; motd: string }
  | { type: "region"; region: string }
  | { type: "ram"; ram: number }
  | { type: "world"; patch: Partial<World> }
  | { type: "rules"; patch: Partial<Rules> }
  | { type: "recipe"; id: RecipeId };

// initialPlan: "free" comes from /dashboard/servers/new?plan=free (a /free
// visitor's signup lands there — UI/UX wave 1). A modpack deep link wins over
// it: Free is plugins-only, so the pair can't both hold. It also needs a
// region that is up AND has a free pool — the same condition that shows the
// Free card (derive's freeChipVisible) — and starts in that region, or the
// draft would sit on a hidden plan with every region refused (review I1).
export function initialDraft(i: { regions: Region[]; ramMax: number; defaultVersion: string; initialModpack?: boolean; initialPlan?: Plan }): Draft {
  const d: Draft = {
    plan: "metered",
    mode: i.initialModpack ? "modpack" : "plugins",
    engine: "PAPER",
    version: i.defaultVersion,
    modpack: null,
    name: "",
    motd: "",
    region: i.regions.find(r => r.available)?.region ?? "na",
    ram: Math.min(4096, i.ramMax),
    world: { levelType: "", seed: "", generator: "" },
    rules: { gamemode: "", difficulty: "", hardcore: "" },
    recipe: i.initialModpack ? { id: "modpack", modified: false } : null,
    touched: i.initialModpack ? ["game"] : [],
    notice: "",
  };
  const freeRegion = i.regions.find(r => r.available && r.freeAvailable);
  // ?plan=flat (the landing calculator's "Start with flat"): no region gate,
  // and Flat runs modpacks, so it applies alongside a modpack deep link.
  if (i.initialPlan === "flat") return withPlan(d, "flat");
  return i.initialPlan === "free" && !i.initialModpack && freeRegion
    ? { ...withPlan(d, "free"), region: freeRegion.region }
    : d;
}

function touch(d: Draft, ...ids: SlotId[]): SlotId[] {
  return Array.from(new Set([...d.touched, ...ids]));
}

// Plan pick reshapes the rest of the form (Free is Paper/Purpur-only, fixed
// 2 GB), mirroring the backend's CreateServer gates.
function withPlan(d: Draft, plan: Plan): Draft {
  if (plan === "free") return { ...d, plan, mode: "plugins", engine: "PAPER", ram: 2048 };
  return { ...d, plan };
}

// Server-type pick sets a valid engine default for the new mode. Free is
// plugins-only: returns the SAME draft so callers can detect the refusal.
function withMode(d: Draft, mode: Mode): Draft {
  if (d.plan === "free" && mode !== "plugins") return d;
  const next: Draft = { ...d, mode };
  if (mode === "mods") next.engine = "FABRIC";
  else if (mode === "plugins") next.engine = "PAPER";
  else if (mode === "proxy") { next.engine = "VELOCITY"; next.ram = Math.max(2048, d.ram); }
  return next;
}

function sameSel(a: ModpackSel | null, b: ModpackSel | null): boolean {
  if (a === null || b === null) return a === b;
  return a.platform === b.platform && a.ref === b.ref && a.version === b.version && a.title === b.title;
}

const FREE_NOTICE = {
  metered: "Free runs plugin servers only, so this recipe switched uptime to When you play.",
  flat: "Free runs plugin servers only, so this recipe switched uptime to Always on.",
};

function applyRecipe(d: Draft, id: RecipeId): Draft {
  const r = RECIPES.find(x => x.id === id);
  if (!r) return d;
  let next = d;
  let notice = "";
  if (r.plan) {
    if (d.plan === "free" && r.plan !== "free") notice = FREE_NOTICE[r.plan === "flat" ? "flat" : "metered"];
    next = withPlan(next, r.plan);
  } else if (next.plan === "free" && r.mode !== "plugins") {
    next = withPlan(next, "metered");
    notice = FREE_NOTICE.metered;
  }
  next = withMode(next, r.mode);
  if (r.engine) next = { ...next, engine: r.engine };
  const slots: SlotId[] = ["game"];
  if (r.engine || r.mode === "modpack") slots.push("version");
  if (r.levelType !== undefined) slots.push("world");
  if (r.rules) slots.push("rules");
  if (r.plan) slots.push("uptime");
  return {
    ...next,
    world: r.levelType !== undefined ? { ...next.world, levelType: r.levelType } : next.world,
    rules: r.rules ? { ...r.rules } : next.rules,
    recipe: { id, modified: false },
    touched: touch(d, ...slots),
    notice,
  };
}

export function draftReducer(d: Draft, a: DraftAction): Draft {
  let next: Draft;
  switch (a.type) {
    case "recipe":
      return applyRecipe(d, a.id);
    case "modpack":
      if (sameSel(d.modpack, a.sel)) return d;
      return { ...d, modpack: a.sel, touched: a.sel ? touch(d, "version") : d.touched };
    case "name":
      return { ...d, name: a.name.toLowerCase(), touched: touch(d, "name") };
    case "motd":
      return { ...d, motd: a.motd, touched: touch(d, "name") };
    case "region":
      return { ...d, region: a.region, touched: touch(d, "region") };
    case "ram":
      if (d.plan === "free") return d;
      return { ...d, ram: a.ram, touched: touch(d, "power") };
    // Slots a recipe sets — changing one after a recipe marks it "modified".
    case "plan":
      next = { ...withPlan(d, a.plan), touched: touch(d, "uptime"), notice: "" };
      break;
    case "mode": {
      const m = withMode(d, a.mode);
      if (m === d) return d;
      next = { ...m, touched: touch(d, "game") };
      break;
    }
    case "engine":
      next = { ...d, engine: a.engine, touched: touch(d, "version") };
      break;
    case "version":
      next = { ...d, version: a.version, touched: touch(d, "version") };
      break;
    case "world":
      next = { ...d, world: { ...d.world, ...a.patch }, touched: touch(d, "world") };
      break;
    case "rules": {
      const rules: Rules = { ...d.rules, ...a.patch };
      if (rules.hardcore === "true") rules.difficulty = "hard";
      next = { ...d, rules, touched: touch(d, "rules") };
      break;
    }
  }
  return next.recipe && !next.recipe.modified ? { ...next, recipe: { ...next.recipe, modified: true } } : next;
}

export type DeriveCtx = {
  cap: Capacity;
  regions: Region[];
  accountCap: number;
  count: number;
  grantHours?: number | null;
  discountBps: number;
  domain?: string;
};

export type RegionOption = { region: string; label: string; disabled: boolean; suffix: string };

export type Derived = {
  label: string;
  hostnameValid: boolean;
  summaryHostname: string;
  isFree: boolean;
  freeChipVisible: boolean;
  freeRegionBlocked: boolean;
  regionLabel: string;
  regionOptions: RegionOption[];
  singleRegion: boolean;
  atCapacity: boolean;
  slots: number;
  modded: boolean;
  ramTooLow: boolean;
  proxyRamTooLow: boolean;
  atAccountCap: boolean;
  canCreate: boolean; // without `pending` — the container ANDs that in
  blockReason: string;
  ramGb: number;
  est: PlanEstimate;
  typeLabel: string;
  engineLabel: string;
  locks: Partial<Record<SlotId, string>>;
};

// Per-region availability, same rules and copy as Classic's region picker.
// freeAvailable is config-intent (operator opted the node's free pool in), not
// live capacity — fits()/freeSlotsFor() cover the real slot count.
export function regionOptions(regions: Region[], cap: Capacity, ram: number, isFree: boolean): RegionOption[] {
  const list: Region[] = regions.length ? regions : [{ region: "na", label: "Default region", available: true, capacity: cap, freeAvailable: false }];
  return list.map(r => {
    const regionFits = r.available && fits(r.capacity, ram) && freeSlotsFor(r.capacity, ram) > 0;
    const freeBlocked = isFree && !r.freeAvailable;
    const suffix = !r.available ? " · temporarily unavailable" : freeBlocked ? " · Free isn't available in this region yet" : !regionFits ? " · at capacity" : "";
    return { region: r.region, label: r.label, disabled: !r.available || !regionFits || freeBlocked, suffix };
  });
}

export function derive(d: Draft, c: DeriveCtx): Derived {
  const label = parseLabel(d.name);
  const hostnameValid = validHostname(label);
  const isFree = d.plan === "free";
  const selRegion = c.regions.find(r => r.region === d.region);
  const selCap = selRegion?.capacity ?? c.cap;
  const slots = freeSlotsFor(selCap, d.ram);
  const atCapacity = !fits(selCap, d.ram) || slots === 0;
  // "modded" = mod loader or modpack — the only cores the API's 4096 MB floor
  // applies to. A Velocity proxy has its own, lower 2048 MB floor.
  const modded = d.mode === "mods" || d.mode === "modpack";
  const ramTooLow = modded && d.ram < 4096;
  const proxyRamTooLow = d.mode === "proxy" && d.ram < 2048;
  const atAccountCap = c.accountCap > 0 && c.count >= c.accountCap;
  // The Free option exists only with real grant hours AND a region that opted
  // into the free pool — otherwise it would be selectable and available nowhere.
  const freeChipVisible = c.grantHours != null && c.regions.some(r => r.freeAvailable);
  const freeRegionBlocked = isFree && !(selRegion?.freeAvailable ?? false);
  const regionLabel = selRegion?.label ?? "Default region";
  // Without a chosen pack version the action falls through to its plain-Paper
  // defaults, so modpack mode is blocked until the picker reports a version.
  const modpackMissing = d.mode === "modpack" && !d.modpack?.version;
  const canCreate = hostnameValid && !modpackMissing && !atCapacity && !ramTooLow && !proxyRamTooLow && !atAccountCap && !freeRegionBlocked;

  let blockReason = "";
  if (!hostnameValid) blockReason = d.name.trim() === "" ? "Name your server first." : "Name: lowercase letters, numbers and dashes, 3+ chars.";
  else if (modpackMissing) blockReason = "Pick a modpack and its version.";
  else if (atAccountCap) blockReason = `Server limit reached (${c.count} / ${c.accountCap}). Delete one to add another.`;
  else if (freeRegionBlocked) blockReason = "Free isn't available in this region yet. Pick another region.";
  else if (atCapacity) blockReason = `${regionLabel} is at capacity, and we don't oversell. Pick another region.`;
  else if (ramTooLow) blockReason = "Modded servers need at least 4 GB.";
  else if (proxyRamTooLow) blockReason = "Proxy servers need at least 2 GB RAM.";

  const locks: Partial<Record<SlotId, string>> = {};
  if (isFree) {
    locks.game = "Free runs plugin servers only. Pick another uptime to unlock mods, modpacks and networks.";
    locks.power = "Free plan is fixed at 2 GB.";
  }
  if (d.mode === "proxy") {
    locks.version = "The proxy's Velocity version is pinned for you.";
    locks.world = "A proxy has no world of its own; its backend servers do.";
    locks.rules = locks.world;
  }

  const ramGb = d.ram / 1024;
  const engineName = (d.mode === "mods" ? LOADER_TYPES : PLUGIN_TYPES).find(([v]) => v === d.engine)?.[1] ?? d.engine;
  const engineLabel = d.mode === "modpack" ? (d.modpack?.title || "Modpack") : d.mode === "proxy" ? "Velocity proxy" : `${engineName} ${d.version}`;

  return {
    label,
    hostnameValid,
    summaryHostname: hostnameValid ? serverHostname(label, c.domain) : serverHostname("your-server", c.domain),
    isFree,
    freeChipVisible,
    freeRegionBlocked,
    regionLabel,
    regionOptions: regionOptions(c.regions, c.cap, d.ram, isFree),
    singleRegion: c.regions.length <= 1,
    atCapacity,
    slots,
    modded,
    ramTooLow,
    proxyRamTooLow,
    atAccountCap,
    canCreate,
    blockReason,
    ramGb,
    est: planEstimate(d.plan, ramGb, c.grantHours ?? 0, c.discountBps),
    typeLabel: d.mode[0].toUpperCase() + d.mode.slice(1),
    engineLabel,
    locks,
  };
}

// The ONLY place a draft becomes FormData (rendered by DraftHiddenInputs).
// Mirrors exactly what the pre-refactor Classic form submitted: modpack mode
// sends no type/version (the action's defaults stand), modpackPlatform appears
// only once a pack version is chosen, a proxy sends type=VELOCITY and no
// version. Proxy also sends no world/rules — proxyEnv never reads them.
export function draftFields(d: Draft): [string, string][] {
  const f: [string, string][] = [["plan", d.plan], ["hostname", d.name], ["region", d.region], ["ramMb", String(d.ram)]];
  if (d.mode === "plugins" || d.mode === "mods") {
    f.push(["type", d.engine], ["version", d.version]);
  } else if (d.mode === "proxy") {
    f.push(["type", "VELOCITY"]);
  } else {
    const s = d.modpack;
    f.push(["modpackPlatform", s && s.version ? s.platform : ""], ["modpackRef", s ? s.ref : ""], ["modpackVersion", s ? s.version : ""]);
  }
  if (d.mode !== "proxy") {
    f.push(["levelSeed", d.world.seed], ["levelType", d.world.levelType]);
    if (d.mode === "mods" || d.mode === "modpack") f.push(["generatorSettings", d.world.generator]);
    f.push(["gamemode", d.rules.gamemode], ["difficulty", d.rules.difficulty], ["hardcore", d.rules.hardcore]);
  }
  f.push(["motd", d.motd]);
  return f;
}

// Why Classic's Create is disabled, minus what Classic already says elsewhere:
// the name field prints its own format hint, and the footer has dedicated
// capacity and server-limit lines (review M2). An empty name still gets a
// line — the field shows nothing until something is typed.
export function classicFooterReason(x: Pick<Derived, "blockReason" | "hostnameValid" | "atCapacity" | "atAccountCap">, d: Pick<Draft, "name">): string {
  if (x.atCapacity || x.atAccountCap) return "";
  if (!x.hostnameValid && d.name.trim() !== "") return "";
  return x.blockReason;
}
