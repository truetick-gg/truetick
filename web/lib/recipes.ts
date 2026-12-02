// Guided create mode vocabulary (spec docs/superpowers/specs/2026-09-22-create-server-guided-builder-design.md).
// Every value here was proven on a local itzg/Paper stand on 2026-09-22 (spec §11):
// FLAT / AMPLIFIED / LARGE_BIOMES produce the named world, and a server with no
// rules env gets gamemode=survival, difficulty=easy — so those defaults are "",
// i.e. never sent. Do not add an item without the same proof.
import type { Plan } from "@/lib/createServer";
import type { Mode, Rules } from "@/lib/serverDraft";

// Classic's server-type cards (moved verbatim from CreateServerForm's TYPE_META).
export const GAME_TYPES: [Mode, string, string][] = [
  ["plugins", "Plugins", "Paper / Purpur — fast, plugin API"],
  ["mods", "Mods", "Fabric / Forge loader"],
  ["modpack", "Modpack", "Curated pack from Modrinth"],
  ["proxy", "Proxy", "Velocity — link servers into a network"],
];

export const WORLD_TYPES: { value: string; label: string; blurb: string }[] = [
  { value: "", label: "Normal", blurb: "Classic terrain" },
  { value: "AMPLIFIED", label: "Amplified", blurb: "Extreme, towering terrain" },
  { value: "LARGE_BIOMES", label: "Large biomes", blurb: "Bigger biomes" },
  { value: "FLAT", label: "Superflat", blurb: "Flat ground for building" },
];

export const GAMEMODE_ITEMS: { value: Rules["gamemode"]; label: string }[] = [
  { value: "", label: "Survival" },
  { value: "creative", label: "Creative" },
  { value: "adventure", label: "Adventure" },
];

export const DIFFICULTY_ITEMS: { value: Rules["difficulty"]; label: string }[] = [
  { value: "peaceful", label: "Peaceful" },
  { value: "", label: "Easy" },
  { value: "normal", label: "Normal" },
  { value: "hard", label: "Hard" },
];

export type RecipeId = "smp" | "hardcore" | "creative" | "modded" | "modpack" | "network";

export type Recipe = {
  id: RecipeId;
  name: string;
  blurb: string; // only what the recipe actually sets — honesty-invariant
  mode: Mode;
  engine?: string; // omitted → the mode's default engine
  levelType?: string; // omitted → world untouched
  rules?: Rules; // omitted → rules untouched
  plan?: Plan; // only Network sets it
};

export const RECIPES: Recipe[] = [
  { id: "smp", name: "SMP with friends", blurb: "Survival on Paper, Normal difficulty, normal world.",
    mode: "plugins", engine: "PAPER", levelType: "", rules: { gamemode: "", difficulty: "normal", hardcore: "" } },
  { id: "hardcore", name: "Hardcore", blurb: "One life: hardcore on, difficulty locked to Hard.",
    mode: "plugins", engine: "PAPER", levelType: "", rules: { gamemode: "", difficulty: "hard", hardcore: "true" } },
  { id: "creative", name: "Creative build", blurb: "Creative mode on a superflat world, Peaceful.",
    mode: "plugins", engine: "PAPER", levelType: "FLAT", rules: { gamemode: "creative", difficulty: "peaceful", hardcore: "" } },
  { id: "modded", name: "Modded", blurb: "Fabric loader. Add mods once it's created.",
    mode: "mods", engine: "FABRIC", levelType: "", rules: { gamemode: "", difficulty: "normal", hardcore: "" } },
  { id: "modpack", name: "Modpack", blurb: "Pick a pack in the version slot.", mode: "modpack" },
  { id: "network", name: "Network", blurb: "A Velocity proxy that links your servers. Always on.", mode: "proxy", plan: "flat" },
];
