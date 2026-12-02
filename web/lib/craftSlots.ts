// What each slot of the Guided crafting table shows (spec 2026-09-22 §5.1–5.3).
// Pure: the grid renders these views; all state and gates come from serverDraft.
import type { Plan } from "@/lib/createServer";
import type { Draft, Derived, Mode, Rules, SlotId } from "@/lib/serverDraft";
import { WORLD_TYPES, GAMEMODE_ITEMS, DIFFICULTY_ITEMS } from "@/lib/recipes";

export type SlotState = "set" | "default" | "need" | "locked";
export type SlotRow = "Game" | "Community" | "Hosting";
export type SlotView = { id: SlotId; row: SlotRow; caption: string; value: string; state: SlotState; lockReason: string };

export const SLOT_LAYOUT: { id: SlotId; row: SlotRow; caption: string }[] = [
  { id: "game", row: "Game", caption: "game" },
  { id: "version", row: "Game", caption: "version" },
  { id: "world", row: "Game", caption: "world" },
  { id: "rules", row: "Community", caption: "rules" },
  { id: "who", row: "Community", caption: "who" },
  { id: "name", row: "Community", caption: "name" },
  { id: "region", row: "Hosting", caption: "region" },
  { id: "power", row: "Hosting", caption: "power" },
  { id: "uptime", row: "Hosting", caption: "uptime" },
];

export const GAME_LABEL: Record<Mode, string> = { plugins: "Plugins", mods: "Mods", modpack: "Modpack", proxy: "Network" };
export const UPTIME_LABEL: Record<Plan, string> = { metered: "When you play", flat: "Always on", free: "Free" };

const cap = (s: string) => (s ? s[0].toUpperCase() + s.slice(1) : s);

export function worldLabel(levelType: string): string {
  const hit = WORLD_TYPES.find(w => w.value === levelType);
  return hit ? hit.label : `Custom (${levelType})`;
}

export function rulesLabel(r: Rules): string {
  const gm = GAMEMODE_ITEMS.find(g => g.value === r.gamemode)?.label ?? cap(r.gamemode);
  const df = DIFFICULTY_ITEMS.find(x => x.value === r.difficulty)?.label ?? cap(r.difficulty);
  return [gm, df, r.hardcore === "true" ? "Hardcore" : ""].filter(Boolean).join(" · ");
}

function slotValue(id: SlotId, d: Draft, x: Derived): string {
  switch (id) {
    case "game": return GAME_LABEL[d.mode];
    case "version": return d.mode === "modpack" ? (d.modpack?.title || "Pick a pack") : d.mode === "proxy" ? "Velocity" : x.engineLabel;
    case "world": return worldLabel(d.world.levelType);
    case "rules": return rulesLabel(d.rules);
    case "who": return "Anyone can join";
    case "name": return x.hostnameValid ? x.label : "Name it";
    case "region": return x.regionLabel;
    case "power": return `${x.ramGb} GB`;
    case "uptime": return UPTIME_LABEL[d.plan];
  }
}

export function slotViews(d: Draft, x: Derived): SlotView[] {
  return SLOT_LAYOUT.map(({ id, row, caption }) => {
    const lockReason = x.locks[id] ?? "";
    let state: SlotState;
    if (lockReason) state = "locked";
    else if (id === "name" && !x.hostnameValid) state = "need";
    else if (id === "version" && d.mode === "modpack" && !(d.modpack && d.modpack.version)) state = "need";
    else if (id !== "who" && d.touched.includes(id)) state = "set";
    else state = "default";
    return { id, row, caption, value: slotValue(id, d, x), state, lockReason };
  });
}
