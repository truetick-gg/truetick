"use client";
import { useState, type ReactNode } from "react";
import { ModpackPicker } from "@/components/ModpackPicker";
import { PLUGIN_TYPES, LOADER_TYPES } from "@/lib/minecraft";
import { Field } from "@/components/ui";
import { IconSliders, IconChevronRight } from "@/components/icons";
import { PlanCards } from "@/components/createServer/PlanCards";
import { freeEstimate, RAM_MIN, RAM_STEP } from "@/lib/createServer";
import { GAME_TYPES, GAMEMODE_ITEMS, DIFFICULTY_ITEMS } from "@/lib/recipes";
import type { Draft, DraftAction, Derived, ModpackSel, Rules } from "@/lib/serverDraft";

// Small numbered section chip + tracked uppercase label ("① PLAN" / "② CONFIGURE").
function SectionLabel({ n, children }: { n: string; children: ReactNode }) {
  return (
    <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
      <span className="mono fs-2xs" style={{ fontWeight: 800, color: "var(--grass)", border: "2px solid var(--grass-deep)", width: 22, height: 22, display: "grid", placeItems: "center" }}>{n}</span>
      <span className="mono fs-xs" style={{ letterSpacing: ".14em", textTransform: "uppercase", color: "var(--text-mute)" }}>{children}</span>
    </div>
  );
}

// Classic create view — the plan-first two-pane cockpit's left column. All
// state lives in the shared draft (lib/serverDraft); controls here carry no
// `name` — DraftHiddenInputs submits the draft.
export function ClassicView({
  draft,
  x,
  dispatch,
  cfEnabled,
  vopts,
  ramMax,
  grantHours,
  initialModpack,
  onModpackSelect,
}: {
  draft: Draft;
  x: Derived;
  dispatch: (a: DraftAction) => void;
  cfEnabled: boolean;
  vopts: string[];
  ramMax: number;
  grantHours?: number | null;
  initialModpack?: { slug: string; platform: string };
  onModpackSelect: (sel: ModpackSel | null) => void;
}) {
  const [adv, setAdv] = useState(false);
  const { mode, world, rules } = draft;
  const proxy = mode === "proxy";
  // Everything inside the collapsed disclosure that will be submitted — shown
  // on its button so a value set in Guided is never sent invisibly.
  const setCount = [!proxy && world.seed, !proxy && world.levelType, x.modded && world.generator, draft.motd,
    !proxy && rules.gamemode, !proxy && rules.difficulty, !proxy && rules.hardcore].filter(Boolean).length;
  const hc = rules.hardcore === "true";
  const setRules = (patch: Partial<Rules>) => dispatch({ type: "rules", patch });

  return (
    <div style={{ display: "grid", gap: 26, minWidth: 0 }}>
      {/* ── ① Plan — the first, form-shaping decision ── */}
      <div style={{ display: "grid", gap: 12 }}>
        <SectionLabel n="1">Plan</SectionLabel>
        <PlanCards plan={draft.plan} onPick={plan => dispatch({ type: "plan", plan })} grantHours={grantHours ?? 0} freeVisible={x.freeChipVisible} />
        {x.isFree ? <span className="field-hint ok">{freeEstimate(grantHours ?? 0)}</span> : null}
      </div>

      {/* ── ② Configure ── */}
      <div style={{ display: "grid", gap: 22 }}>
        <SectionLabel n="2">Configure</SectionLabel>

        {/* ── Hostname ── */}
        <div>
          <label className="field-label" htmlFor="hostname">Hostname</label>
          <Field id="hostname" block placeholder="survival" value={draft.name} onChange={e => dispatch({ type: "name", name: e.target.value })} required style={{ marginTop: 8 }} />
          {draft.name.trim() === "" ? (
            <span className="field-hint" style={{ marginTop: 6 }}>address: <b>&lt;name&gt;.truetick.gg</b></span>
          ) : x.hostnameValid ? (
            <span className="field-hint ok" style={{ marginTop: 6 }}>address: <b>{x.summaryHostname}</b></span>
          ) : (
            <span className="field-hint bad" style={{ marginTop: 6 }}>lowercase letters, numbers and dashes, 3+ chars</span>
          )}
        </div>

        {/* ── Server type ── Free is Paper/Purpur/Vanilla-only (fixed 2048 MB),
            so Mods/Modpack are disabled while Free is selected. */}
        <div>
          <span className="field-label" style={{ marginBottom: 8 }}>Server type</span>
          {/* alignItems:stretch overrides .presets' align-items:center so all
              cards take the tallest one's height. */}
          <div className="presets" style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit,minmax(150px,1fr))", gap: 8, alignItems: "stretch" }}>
            {GAME_TYPES.map(([m, nm, sub]) => {
              const lockedByFree = x.isFree && m !== "plugins";
              return (
                <button key={m} type="button" className={`preset${mode === m ? " on" : ""}`} disabled={lockedByFree}
                  style={{ flexDirection: "column", alignItems: "flex-start", gap: 3, padding: "10px 12px", ...(lockedByFree ? { opacity: 0.5, cursor: "not-allowed" } : {}) }}
                  onClick={() => dispatch({ type: "mode", mode: m })}>
                  <span style={{ fontWeight: 700 }}>{nm}</span>
                  <span className="fs-2xs" style={{ color: "var(--text-mute)" }}>{sub}</span>
                </button>
              );
            })}
          </div>
          {x.isFree ? <span className="field-hint" style={{ marginTop: 8 }}>Mods need 4 GB, which is a paid plan. Switch to Metered to unlock.</span> : null}
        </div>

        {/* ── Core + Version (plugins) ── */}
        {mode === "plugins" ? (
          <div>
            <div className="prop-grid">
              <div>
                <label className="field-label" htmlFor="type">Core</label>
                <Field as="select" id="type" block value={draft.engine} onChange={e => dispatch({ type: "engine", engine: e.target.value })} style={{ marginTop: 8 }}>
                  {PLUGIN_TYPES.map(([v, lbl]) => <option key={v} value={v}>{lbl}</option>)}
                </Field>
              </div>
              <div>
                <label className="field-label" htmlFor="version">Version</label>
                <Field as="select" id="version" block value={draft.version} onChange={e => dispatch({ type: "version", version: e.target.value })} style={{ marginTop: 8 }}>
                  {vopts.map(v => <option key={v} value={v}>{v}</option>)}
                </Field>
              </div>
            </div>
            <p className="fs-xs" style={{ color: "var(--text-mute)", margin: "8px 0 0" }}>
              New servers start pre-tuned: JVM flags and two server.properties defaults on every core here. Paper and Purpur also get seeded config files, written once and then yours to edit.{" "}
              <a href="/guides/pre-tuned-server-configs" target="_blank" rel="noreferrer" style={{ color: "var(--grass-bright)", whiteSpace: "nowrap" }}>What we change</a>
            </p>
          </div>
        ) : null}

        {/* ── Proxy (Velocity network) ── Velocity is version-pinned server-side. */}
        {proxy ? (
          <div>
            <p className="fs-xs" style={{ color: "var(--text-mute)", margin: "4px 0 0" }}>
              This creates a Velocity <strong>proxy</strong>. Create your backend servers separately, then attach them
              on the proxy&apos;s <strong>Network</strong> tab. TrueTick writes each backend&apos;s Velocity forwarding
              config and secret for you. Backends need to run Paper or Purpur.
            </p>
            <p className="fs-xs" style={{ color: "var(--text-mute)", margin: "6px 0 0" }}>
              A proxy should stay up so the network is always reachable. Flat (24/7) suits it better than Metered.
            </p>
          </div>
        ) : null}

        {/* ── Mod loader + Version (mods) ── */}
        {mode === "mods" ? (
          <div className="prop-grid">
            <div>
              <label className="field-label" htmlFor="type">Mod loader</label>
              <Field as="select" id="type" block value={draft.engine} onChange={e => dispatch({ type: "engine", engine: e.target.value })} style={{ marginTop: 8 }}>
                {LOADER_TYPES.map(([v, lbl]) => <option key={v} value={v}>{lbl}</option>)}
              </Field>
            </div>
            <div>
              <label className="field-label" htmlFor="version">Version</label>
              <Field as="select" id="version" block value={draft.version} onChange={e => dispatch({ type: "version", version: e.target.value })} style={{ marginTop: 8 }}>
                {vopts.map(v => <option key={v} value={v}>{v}</option>)}
              </Field>
            </div>
          </div>
        ) : null}

        {mode === "modpack" ? (
          <ModpackPicker
            cfEnabled={cfEnabled}
            initialQuery={draft.modpack ? undefined : initialModpack?.slug}
            initialPlatform={initialModpack?.platform.toUpperCase()}
            initialSelection={draft.modpack}
            onSelect={onModpackSelect}
          />
        ) : null}

        {/* ── Region picker ── one known region → informational chip (span),
            ≥2 → buttons; unavailable / at capacity / Free-not-offered → disabled. */}
        <div>
          <span className="field-label" style={{ marginBottom: 8 }}>Region</span>
          <div className="presets">
            {x.singleRegion ? (
              <span className={`preset${x.regionOptions[0].disabled ? "" : " on"}`} style={x.regionOptions[0].disabled ? { opacity: 0.55 } : undefined}>
                {x.regionOptions[0].label}{x.regionOptions[0].suffix}
              </span>
            ) : x.regionOptions.map(r => (
              <button key={r.region} type="button" className={`preset${draft.region === r.region ? " on" : ""}`} disabled={r.disabled}
                style={r.disabled ? { opacity: 0.55, cursor: "not-allowed" } : undefined}
                onClick={() => { if (!r.disabled) dispatch({ type: "region", region: r.region }); }}>
                {r.label}{r.suffix}
              </button>
            ))}
          </div>
          {x.atCapacity ? (
            <span className="field-hint" style={{ marginTop: 8 }}>
              This region is full. <b style={{ color: "var(--text)" }}>We don&apos;t oversell</b>, so it&apos;s disabled until a slot frees up.
            </span>
          ) : (
            <span className="field-hint ok" style={{ marginTop: 8 }}>{x.slots} {x.slots === 1 ? "slot" : "slots"} free at {x.ramGb} GB</span>
          )}
        </div>

        {/* ── RAM slider ── disabled (no name) while Free; the draft carries ramMb. */}
        <div className="ctrl" style={{ marginBottom: 0 }}>
          <div className="ctrl-top">
            <label htmlFor="ram-range">RAM</label>
            <span className="val">{x.ramGb} GB</span>
          </div>
          <input id="ram-range" type="range" min={RAM_MIN} max={ramMax} step={RAM_STEP} value={draft.ram} disabled={x.isFree}
            onChange={e => dispatch({ type: "ram", ram: Number(e.target.value) })}
            style={{ width: "100%", opacity: x.isFree ? 0.5 : 1 }} aria-label="RAM amount in MB" />
          <div className="mono fs-2xs" style={{ display: "flex", justifyContent: "space-between", color: "var(--text-mute)", marginTop: 6 }}>
            <span>{RAM_MIN / 1024} GB</span>
            <span>{ramMax / 1024} GB</span>
          </div>
          {x.isFree ? (
            <span className="field-hint" style={{ marginTop: 8 }}>Free plan is fixed at 2 GB</span>
          ) : x.ramTooLow ? (
            <span className="field-hint bad" style={{ marginTop: 8 }}>
              Modded servers need at least 4 GB{mode === "modpack" ? "; heavy packs run best on 8 GB or more" : ""}.
            </span>
          ) : x.proxyRamTooLow ? (
            <span className="field-hint bad" style={{ marginTop: 8 }}>Proxy servers need at least 2 GB RAM.</span>
          ) : null}
        </div>

        {/* ── World & advanced (optional) ── */}
        <div className="block" style={{ padding: 0 }}>
          <button className="fs-sm" type="button" aria-expanded={adv} onClick={() => setAdv(v => !v)}
            style={{ width: "100%", display: "flex", alignItems: "center", gap: 10, padding: "13px 16px", background: "transparent", border: 0, color: "var(--text)", cursor: "pointer", fontFamily: "var(--f-mono)"}}>
            <IconSliders size={16} style={{ color: "var(--text-mute)" }} />
            World &amp; advanced (optional){setCount ? ` · ${setCount} set` : ""}
            <IconChevronRight size={16} style={{ marginLeft: "auto", color: "var(--text-mute)", transform: adv ? "rotate(90deg)" : "none", transition: "transform .15s steps(2)" }} />
          </button>
          {adv ? (
            <div style={{ display: "grid", gap: 16, padding: "4px 16px 18px", borderTop: "1px solid var(--line-soft)" }}>
              {/* A proxy has no world of its own — its backend servers do
                  (derive().locks.world) — so Seed/World type are hidden, and
                  draftFields() never submits them for a proxy either. */}
              {!proxy ? (
                <div className="prop-grid" style={{ marginTop: 12 }}>
                  <div>
                    <label className="field-label" htmlFor="levelSeed">Seed</label>
                    <Field id="levelSeed" block placeholder="random" maxLength={128} value={world.seed} onChange={e => dispatch({ type: "world", patch: { seed: e.target.value } })} style={{ marginTop: 8 }} />
                  </div>
                  <div>
                    <label className="field-label" htmlFor="levelType">World type</label>
                    <Field id="levelType" block placeholder="DEFAULT" maxLength={64} value={world.levelType} onChange={e => dispatch({ type: "world", patch: { levelType: e.target.value } })} style={{ marginTop: 8 }} />
                  </div>
                </div>
              ) : null}
              {x.modded ? (
                <div>
                  <label className="field-label" htmlFor="generatorSettings">Generator settings (JSON, optional)</label>
                  {mode === "modpack" ? (
                    <p className="field-hint" style={{ marginTop: 8 }}>
                      Many modpacks (e.g. SkyFactory) need a generator settings value. Check your pack&apos;s
                      docs. Example for SkyFactory 4:{" "}
                      <b style={{ color: "var(--text)" }}>{`{"Topography-Preset":"Sky Factory 4"}`}</b>.
                    </p>
                  ) : null}
                  <Field id="generatorSettings" block placeholder={`{"Topography-Preset":"Sky Factory 4"}`} maxLength={1024} value={world.generator} onChange={e => dispatch({ type: "world", patch: { generator: e.target.value } })} style={{ marginTop: 8 }} />
                </div>
              ) : null}
              {/* Rules — same fields the Guided rules slot sets (spec 2026-09-22 §3 decision 11). No PvP: it no longer works on 26.x (spec §11). */}
              {!proxy ? (
                <div className="prop-grid">
                  <div>
                    <label className="field-label" htmlFor="gamemode">Game mode</label>
                    <Field as="select" id="gamemode" block value={rules.gamemode === "survival" ? "" : rules.gamemode} onChange={e => setRules({ gamemode: e.target.value as Rules["gamemode"] })} style={{ marginTop: 8 }}>
                      {GAMEMODE_ITEMS.map(g => <option key={g.label} value={g.value}>{g.value === "" ? `Default (${g.label})` : g.label}</option>)}
                    </Field>
                  </div>
                  <div>
                    <label className="field-label" htmlFor="difficulty">Difficulty</label>
                    <Field as="select" id="difficulty" block disabled={hc} value={rules.difficulty === "easy" ? "" : rules.difficulty} onChange={e => setRules({ difficulty: e.target.value as Rules["difficulty"] })} style={{ marginTop: 8 }}>
                      {DIFFICULTY_ITEMS.map(dd => <option key={dd.label} value={dd.value}>{dd.value === "" ? `Default (${dd.label})` : dd.label}</option>)}
                    </Field>
                  </div>
                  {/* The explanatory clause sits OUTSIDE the <label> on purpose: a
                      testing-library label match concatenates ALL of a <label>'s
                      text content, and this sentence contains the substring
                      "difficulty" — inside the label that collides with the
                      Difficulty select's own label under getByLabelText(/difficulty/i).
                      Visible copy (same words, same order) is unchanged. */}
                  <span className="mono fs-sm" style={{ display: "flex", gap: 8, alignItems: "center"}}>
                    <label htmlFor="hardcore" style={{ display: "flex", gap: 8, alignItems: "center" }}>
                      <input id="hardcore" type="checkbox" aria-describedby="hardcore-hint" checked={hc} onChange={e => setRules({ hardcore: e.target.checked ? "true" : "" })} />
                      Hardcore
                    </label>
                    <span id="hardcore-hint">(one life, difficulty locked to Hard)</span>
                  </span>
                </div>
              ) : null}
              <div>
                <label className="field-label" htmlFor="motd">Description (MOTD)</label>
                <Field id="motd" block placeholder="My cool server" maxLength={128} value={draft.motd} onChange={e => dispatch({ type: "motd", motd: e.target.value })} style={{ marginTop: 8 }} />
              </div>
            </div>
          ) : null}
        </div>
      </div>
    </div>
  );
}
