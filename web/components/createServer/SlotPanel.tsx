"use client";
import type { ReactNode } from "react";
import { Field } from "@/components/ui";
import { ModpackPicker } from "@/components/ModpackPicker";
import { planMeta } from "@/components/createServer/PlanCards";
import { PLUGIN_TYPES, LOADER_TYPES } from "@/lib/minecraft";
import { planEstimate } from "@/lib/createServer";
import { GAME_TYPES, WORLD_TYPES, GAMEMODE_ITEMS, DIFFICULTY_ITEMS } from "@/lib/recipes";
import { GAME_LABEL, UPTIME_LABEL } from "@/lib/craftSlots";
import type { Draft, DraftAction, Derived, ModpackSel, SlotId } from "@/lib/serverDraft";

function Item({ on, disabled, title, onClick, children }: { on: boolean; disabled?: boolean; title?: string; onClick: () => void; children: ReactNode }) {
  return (
    <button type="button" className={`preset craft-item${on ? " on" : ""}`} aria-pressed={on} disabled={disabled} title={title} onClick={onClick}>
      {children}
    </button>
  );
}

export type SlotPanelProps = {
  slot: SlotId;
  draft: Draft;
  x: Derived;
  dispatch: (a: DraftAction) => void;
  cfEnabled: boolean;
  vopts: string[];
  ramOpts: number[];
  grantHours?: number | null;
  discountBps: number;
  initialModpack?: { slug: string; platform: string };
  onModpackSelect: (sel: ModpackSel | null) => void;
};

// The "inventory" under the crafting grid for the open slot (spec §5.2/§5.4).
// A locked slot shows only its reason.
export function SlotPanel(p: SlotPanelProps) {
  const { slot, x } = p;
  const lock = x.locks[slot];
  return (
    <div id="craft-panel" className="craft-panel" role="region" aria-label={`${slot} options`}>
      <span className="craft-panel-title">{slot}</span>
      {lock ? <p className="field-hint" style={{ margin: 0 }}>{lock}</p> : <SlotBody {...p} />}
    </div>
  );
}

function SlotBody({ slot, draft, x, dispatch, cfEnabled, vopts, ramOpts, grantHours, discountBps, initialModpack, onModpackSelect }: SlotPanelProps) {
  switch (slot) {
    case "game":
      return (
        <div className="craft-items">
          {GAME_TYPES.map(([m, , sub]) => (
            <Item key={m} on={draft.mode === m} onClick={() => dispatch({ type: "mode", mode: m })}>
              <b>{GAME_LABEL[m]}</b><span className="craft-item-sub">{sub}</span>
            </Item>
          ))}
        </div>
      );
    case "version": {
      if (draft.mode === "modpack") {
        return (
          <ModpackPicker cfEnabled={cfEnabled} initialQuery={draft.modpack ? undefined : initialModpack?.slug}
            initialPlatform={initialModpack?.platform.toUpperCase()} initialSelection={draft.modpack} onSelect={onModpackSelect} />
        );
      }
      const engines = draft.mode === "mods" ? LOADER_TYPES : PLUGIN_TYPES;
      return (
        <>
          <div className="craft-items">
            {engines.map(([v, lbl]) => <Item key={v} on={draft.engine === v} onClick={() => dispatch({ type: "engine", engine: v })}>{lbl}</Item>)}
          </div>
          <label className="field-label" htmlFor="guided-version">Minecraft version</label>
          <Field as="select" id="guided-version" block value={draft.version} onChange={e => dispatch({ type: "version", version: e.target.value })}>
            {vopts.map(v => <option key={v} value={v}>{v}</option>)}
          </Field>
        </>
      );
    }
    case "world": {
      const custom = !WORLD_TYPES.some(w => w.value === draft.world.levelType);
      return (
        <>
          <div className="craft-items">
            {WORLD_TYPES.map(w => (
              <Item key={w.label} on={draft.world.levelType === w.value} onClick={() => dispatch({ type: "world", patch: { levelType: w.value } })}>
                <b>{w.label}</b><span className="craft-item-sub">{w.blurb}</span>
              </Item>
            ))}
          </div>
          {custom ? <p className="field-hint" style={{ margin: 0 }}>Custom world type set in Classic: <b>{draft.world.levelType}</b></p> : null}
          <label className="field-label" htmlFor="guided-seed">Seed</label>
          <Field id="guided-seed" block placeholder="random" maxLength={128} value={draft.world.seed} onChange={e => dispatch({ type: "world", patch: { seed: e.target.value } })} />
          {x.modded ? (
            <>
              <label className="field-label" htmlFor="guided-generator">Generator settings (JSON, optional)</label>
              <Field id="guided-generator" block placeholder={`{"Topography-Preset":"Sky Factory 4"}`} maxLength={1024} value={draft.world.generator} onChange={e => dispatch({ type: "world", patch: { generator: e.target.value } })} />
            </>
          ) : null}
        </>
      );
    }
    case "rules": {
      const hc = draft.rules.hardcore === "true";
      return (
        <>
          <span className="field-label">Game mode</span>
          <div className="craft-items">
            {GAMEMODE_ITEMS.map(g => (
              <Item key={g.label} on={draft.rules.gamemode === g.value || (g.value === "" && draft.rules.gamemode === "survival")} onClick={() => dispatch({ type: "rules", patch: { gamemode: g.value } })}>
                {g.label}{g.value === "" ? <span className="craft-item-sub">default</span> : null}
              </Item>
            ))}
          </div>
          <span className="field-label">Hardcore</span>
          <div className="craft-items">
            <Item on={hc} onClick={() => dispatch({ type: "rules", patch: { hardcore: hc ? "" : "true" } })}>
              {/* Stable label; aria-pressed carries on/off. */}
              <b>Hardcore</b><span className="craft-item-sub">one life</span>
            </Item>
          </div>
          <span className="field-label">Difficulty</span>
          <div className="craft-items">
            {DIFFICULTY_ITEMS.map(dd => (
              <Item key={dd.label} disabled={hc && dd.value !== "hard"} title={hc && dd.value !== "hard" ? "Hardcore is always Hard" : undefined}
                on={draft.rules.difficulty === dd.value || (dd.value === "" && draft.rules.difficulty === "easy")}
                onClick={() => dispatch({ type: "rules", patch: { difficulty: dd.value } })}>
                {dd.label}{dd.value === "" ? <span className="craft-item-sub">default</span> : null}
              </Item>
            ))}
          </div>
          {hc ? <p className="field-hint" style={{ margin: 0 }}>Hardcore is always Hard.</p> : null}
        </>
      );
    }
    case "who":
      return (
        <p className="field-hint" style={{ margin: 0 }}>
          Anyone with the address can join. To keep it to friends, turn on the whitelist from the server&apos;s <b>Players</b> tab after it&apos;s created.
        </p>
      );
    case "name":
      return (
        <>
          <label className="field-label" htmlFor="guided-hostname">Server name</label>
          <Field id="guided-hostname" block placeholder="survival" value={draft.name} onChange={e => dispatch({ type: "name", name: e.target.value })} />
          {draft.name.trim() === "" ? (
            <span className="field-hint">address: <b>&lt;name&gt;.truetick.gg</b></span>
          ) : x.hostnameValid ? (
            <span className="field-hint ok">address: <b>{x.summaryHostname}</b></span>
          ) : (
            <span className="field-hint bad">lowercase letters, numbers and dashes, 3+ chars</span>
          )}
          <label className="field-label" htmlFor="guided-motd">Description (MOTD)</label>
          <Field id="guided-motd" block placeholder="My cool server" maxLength={128} value={draft.motd} onChange={e => dispatch({ type: "motd", motd: e.target.value })} />
        </>
      );
    case "region":
      return (
        <>
          <div className="craft-items">
            {x.singleRegion ? (
              <span className={`preset${x.regionOptions[0].disabled ? "" : " on"}`} style={x.regionOptions[0].disabled ? { opacity: 0.55 } : undefined}>
                {x.regionOptions[0].label}{x.regionOptions[0].suffix}
              </span>
            ) : x.regionOptions.map(r => (
              <Item key={r.region} on={draft.region === r.region} disabled={r.disabled} onClick={() => dispatch({ type: "region", region: r.region })}>
                {r.label}{r.suffix}
              </Item>
            ))}
          </div>
          {x.atCapacity ? (
            <p className="field-hint" style={{ margin: 0 }}>This region is full. <b>We don&apos;t oversell</b>, so it&apos;s disabled until a slot frees up.</p>
          ) : (
            <p className="field-hint ok" style={{ margin: 0 }}>{x.slots} {x.slots === 1 ? "slot" : "slots"} free at {x.ramGb} GB</p>
          )}
        </>
      );
    case "power": {
      const floor = x.modded ? 4096 : draft.mode === "proxy" ? 2048 : 0;
      const why = x.modded ? "Modded servers need at least 4 GB" : "Proxy servers need at least 2 GB RAM";
      return (
        <>
          <div className="craft-items">
            {ramOpts.map(mb => (
              <Item key={mb} on={draft.ram === mb} disabled={mb < floor} title={mb < floor ? why : undefined} onClick={() => dispatch({ type: "ram", ram: mb })}>
                {mb / 1024} GB
              </Item>
            ))}
          </div>
          {x.ramTooLow || x.proxyRamTooLow ? <p className="field-hint bad" style={{ margin: 0 }}>{why}.</p> : null}
          {draft.mode === "modpack" ? <p className="field-hint" style={{ margin: 0 }}>Heavy packs run best on 8 GB or more.</p> : null}
        </>
      );
    }
    case "uptime":
      return (
        <div className="craft-items craft-items--stack">
          {planMeta(grantHours ?? 0).filter(m => m.id !== "free" || x.freeChipVisible).map(m => {
            const e = planEstimate(m.id, m.id === "free" ? 2 : x.ramGb, grantHours ?? 0, discountBps);
            return (
              <Item key={m.id} on={draft.plan === m.id} onClick={() => dispatch({ type: "plan", plan: m.id })}>
                <b>{UPTIME_LABEL[m.id]}</b>
                <span className="craft-item-sub">{m.name} · {e.big}{e.unit}</span>
                {/* The price's own assumption (e.g. "~5 h/day awake") — never show the number without it. */}
                <span className="craft-item-sub">{e.detail}</span>
                <span className="craft-item-sub">{m.blurb}</span>
              </Item>
            );
          })}
        </div>
      );
  }
}
