"use client";
import { useRef, useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { addServerModAction, removeServerModAction } from "@/app/actions";
import type { ProjectHit, ServerMod } from "@/lib/api";
import { Button, useConfirm, ScrollArea } from "@/components/ui";
import { formatDate } from "@/lib/formatDate";
import { modKindFor } from "@/lib/modKind";
import { ALL_TYPES } from "@/lib/minecraft";
import { IconBox, IconTrash } from "./icons";
import { ModCatalog } from "./ModCatalog";
import { ModVersionPicker } from "./ModVersionPicker";

// The phrase AddServerMod's pre-release-only refusal always carries
// (internal/api/modversions.go prereleaseOnlyMarker). Seeing it, the panel
// offers the version picker for the refused project — the way out that
// refusal names.
export const PRERELEASE_ONLY_MARKER = "only pre-releases";

// What this install actually does between restarts. The three cases looked
// identical in the list before, and they behave nothing alike.
//
// Deliberately does not promise the install keeps itself current on its own:
// an unpinned version can also resolve to a build that fails to start (a
// CurseForge plugin with no matching version once killed a production server
// before Java came up). The wording states the mechanism and carries both
// outcomes. Measured live on DEV 2026-08-10, but ONLY for Modrinth
// (MODRINTH_PROJECTS) — docs/superpowers/specs/2026-08-10-
// floating-version-measurement.md is explicit that CurseForge (CURSEFORGE_FILES)
// was never read: it resolves through a different itzg env var and its own
// upstream lookup, so the "latest compatible build" sentence does not carry
// over to it. An unpinned CurseForge row gets the unmeasured, narrower claim.
function provenance(m: ServerMod): string {
  if (m.source === "upload") return "uploaded by you: this file does not change";
  if (m.versionSpec) return `catalog: pinned to ${m.versionLabel || m.versionSpec}`;
  if (m.source === "modrinth") return "catalog: version not pinned, the latest compatible build is installed on start";
  return "catalog: version not pinned";
}

// The label the owner reads next to a plugin the catalog flagged. This is a
// CATALOG VERDICT (install_state), not an observation of disk — the real
// disk instrument is OnDisk (proto field 7), and this label must stay true
// whether or not anything reads it. Concretely: a plugin installed months
// ago and running fine, whose Modrinth project is later delisted, gets
// not_found from the sweep — the jar is still on disk and loaded in the
// running server, so the label must not claim otherwise. Hence "can't be
// installed", never "not installed": the verdict says the catalog would
// refuse this add today, not that nothing is present.
//
// Null means "say nothing": an unchecked or healthy row has not been
// measured as unable to install, and inventing a claim about it is the
// failure mode this whole feature exists to end. That is "" (never checked)
// and "ok" ONLY — matches store.ModState* (internal/store/modvalidity.go).
//
// Any OTHER state — including one this build does not recognise — must still
// render something, never fall through to null (§4.1 of the design doc rules
// out a silent skip in any state of the system): a future advisory code that
// lands here before this build knows its label would otherwise vanish with
// no badge and no banner. But the default branch below must NOT claim
// "can't be installed" for it — this switch is NOT a copy of
// store.IsFatalModState (internal/store/modvalidity.go), and deliberately
// does not try to be one for a code it does not recognise: that Go allowlist
// treats an unknown code as installed as before ("a verdict we cannot read
// is not permission to drop a paying customer's plugin"), and this switch
// cannot tell a future FATAL code from a future ADVISORY one either — so it
// reports the raw verdict without asserting an outcome in either direction.
//
// mcVersion may be "" — Server.version is optional in the TS types, so
// nothing in the type system guarantees a caller always has one — in which
// case the "for <version>" clause is dropped rather than rendered dangling
// ("no build for " with nothing after it).
//
// serverType picks the noun for wrong_kind via modKindFor: this state fires
// in BOTH directions (internal/catalog.ErrWrongProjectKind — "a mod, or a
// modpack, offered to a server that takes plugins, and vice versa"), so a
// hardcoded noun here is wrong for whichever direction it doesn't name. That
// is exactly the bug round 2 review found: this branch shipped hardcoded to
// "plugin" with zero test coverage, so a FABRIC/FORGE/NEOFORGE owner read
// "this project is not a plugin for this server" about a mod, on a server
// with no plugins tab at all.
export function modVerdictLabel(state: string | undefined, mcVersion: string, serverType: string): string | null {
  switch (state) {
    case undefined:
    case "":
    case "ok":
      return null;
    case "prerelease_only":
      return mcVersion ? `can't be installed: only pre-releases for ${mcVersion}` : "can't be installed: only pre-releases";
    case "no_build":
      return mcVersion ? `can't be installed: no build for ${mcVersion}` : "can't be installed: no build";
    case "wrong_kind":
      return `can't be installed: this project is not a ${modKindFor(serverType).singular} for this server`;
    case "not_found":
      return "can't be installed: the project no longer exists";
    case "pin_mismatch": {
      // Advisory (store.ModStatePinMismatch): the pinned build is still
      // installed — a pin skips the loader/version check — so this must not
      // say "can't be installed". What is known is that the build isn't
      // published for this server's loader AND version (catalog.PinFits checks
      // both: a Forge→NeoForge switch at the same version lands here too), so
      // the sentence names both.
      const core = [typeLabel(serverType), mcVersion].filter(Boolean).join(" ");
      return core
        ? `pinned build isn't published for ${core}, so it may not start; choose another with Version`
        : "pinned build isn't published for this server, so it may not start; choose another with Version";
    }
    default:
      // Not "can't be installed" here — see the doc above: an unrecognised
      // code might be fatal, might be advisory, and this switch has no way
      // to tell which. Naming the raw state is honest about the gap without
      // guessing an outcome nobody has verified yet.
      return `catalog verdict: ${state}`;
  }
}

function typeLabel(serverType: string): string {
  return ALL_TYPES.find(([t]) => t === serverType)?.[1] ?? serverType;
}

// Verdicts that describe an entry which still installs (store.ModStatePinMismatch
// is the only one): shown in the warning colour and kept out of the
// "can't be installed" banner.
export function isAdvisoryVerdict(state: string | undefined): boolean {
  return state === "pin_mismatch";
}

// Managed plugins/mods (MODRINTH_PROJECTS / CURSEFORGE_FILES). Changes apply
// on the next start: the control-plane recreates the container on env drift.
export function ModsManager({ serverId, serverType, mods, cfEnabled, canUpload, version = "" }: {
  serverId: string; serverType: string; mods: ServerMod[]; cfEnabled: boolean; canUpload: boolean; version?: string;
}) {
  const router = useRouter();
  const confirm = useConfirm();
  const [platform, setPlatform] = useState("MODRINTH");
  const [err, setErr] = useState("");
  const [pending, start] = useTransition();
  // Installed row whose version picker is open (source + projectId), and the
  // catalog hit an add refused as pre-release-only, offered a pinned add.
  const [versionOpen, setVersionOpen] = useState("");
  // Kept with the refusal it answers: the picker shows only while that exact
  // message is the one on screen, so a later Remove/upload error never
  // carries a stale picker for another project under it.
  const [pinHit, setPinHit] = useState<{ hit: ProjectHit; msg: string } | null>(null);
  const fileInput = useRef<HTMLInputElement | null>(null);

  function onPickJar(e: React.ChangeEvent<HTMLInputElement>) {
    const file = e.target.files?.[0];
    e.target.value = ""; // allow re-selecting the same file
    if (!file) return;
    // `accept=".jar"` on the input is a filter, not a gate — every file picker
    // lets you switch it off — so a non-jar still arrives here and the API
    // answers it with "filename must be a single .jar name"
    // (provision.SanitizeJarName). That rule is right: this uploader writes
    // into plugins/ or mods/. But a rule stated without the way through is
    // what turned one customer's Skript file into a two-hour support thread,
    // so the way through is what this says.
    //
    // NOT a security boundary and not a replacement for anything: the server
    // re-checks the name whatever this component does. It only moves the
    // answer ahead of the round trip and makes it actionable.
    const lower = file.name.toLowerCase();
    if (!lower.endsWith(".jar")) {
      setErr(lower.endsWith(".sk")
        // Skript's scripts folder, from its source rather than folklore:
        // `new File(getDataFolder(), SCRIPTSFOLDER)` with SCRIPTSFOLDER =
        // "scripts" (SkriptLang/Skript, Skript.java:388 and :1295, read
        // 2026-08-15); a Bukkit plugin's data folder is plugins/<name>/.
        // "Restart the server" is an instruction, not a claim about how
        // Skript reloads — a restart reloads plugins whatever it does.
        ? "Skript scripts go in plugins/Skript/scripts/, not here. Open the Files tab, go to that folder, upload the .sk there, then restart the server."
        : "This uploader only takes .jar files. Configs, datapacks and scripts go in the Files tab, into the folder that owns them.");
      return;
    }
    start(async () => {
      setErr("");
      const res = await fetch(
        `/dashboard/servers/${serverId}/mods/upload?filename=${encodeURIComponent(file.name)}`,
        { method: "POST", body: file },
      );
      if (res.ok) { router.refresh(); return; }
      setErr((await res.text()) || "Upload failed");
    });
  }
  const { singular: modNoun, plural: modNounPlural } = modKindFor(serverType);

  // Entries the catalog flagged as unable to install — a verdict, not a disk
  // observation (see modVerdictLabel's doc for why "not installed" would be
  // a lie for a delisted-but-running plugin). Does not claim what that does
  // to the server on next start — the panel has no way to know
  // modSkipEnabled, and the two states behave nothing alike (the Discord
  // alert, which DOES have that flag, is explicit about it — see
  // modVerdictAlertText). That consequence, when it applies, is already
  // surfaced elsewhere on this page by StartFailure.
  // The banner is about entries that can't be installed; an advisory verdict
  // (pin_mismatch) is labelled on its own row but still installs.
  const notInstalled = mods.filter(m => modVerdictLabel(m.installState, version, serverType) && !isAdvisoryVerdict(m.installState));

  // What is still available to install from when a catalog search is out.
  const alternatives = [
    cfEnabled ? (platform === "CURSEFORGE" ? "search Modrinth instead" : "search CurseForge instead") : "",
    canUpload ? "upload a .jar" : "",
  ].filter(Boolean);

  // Keyed exactly like the installed-row `key={m.source + m.projectId}` below
  // (source is already lower-case, per add()'s own `h.platform.toLowerCase()`)
  // so ModCatalog can mark a hit that's already on this server instead of
  // re-offering it as addable.
  const installed = new Set(mods.map(m => m.source + m.projectId));

  function add(h: ProjectHit) {
    setPinHit(null);
    start(async () => {
      const r = await addServerModAction(serverId, { source: h.platform.toLowerCase(), projectId: h.id, name: h.name });
      setErr(r.error ?? "");
      if (r.error?.includes(PRERELEASE_ONLY_MARKER)) setPinHit({ hit: h, msg: r.error });
      if (!r.error) router.refresh();
    });
  }

  async function handleRemove(m: ServerMod) {
    const name = m.name || m.projectId;
    const ok = await confirm({
      tone: "danger",
      icon: <IconTrash size={16} />,
      title: `Remove ${name}?`,
      body: `Uninstall ${name} from this server? Its config files are kept.`,
      confirmLabel: "Remove",
      busyLabel: "Removing…",
    });
    if (!ok) return;
    start(async () => {
      const r = await removeServerModAction(serverId, m.source, m.projectId);
      setErr(r.error ?? "");
      if (!r.error) router.refresh();
    });
  }

  return (
    <div style={{ display: "grid", gap: 12 }}>
      {notInstalled.length > 0 ? (
        <p className="mono" style={{ fontSize: 12, color: "var(--bad)" }}>
          {notInstalled.length} {notInstalled.length === 1 ? modNoun : modNounPlural} in
          this list can't be installed. Remove {notInstalled.length === 1 ? "it" : "them"} here
          {canUpload ? ", or upload the jar yourself" : ""}.
        </p>
      ) : null}
      <ScrollArea maxHeight={300}>
        {mods.length === 0 ? (
          <p className="mono" style={{ color: "var(--text-mute)" }}>
            No managed {modNounPlural} yet. Browse or search the catalog below. Installs apply on the next start.
          </p>
        ) : (
          <div style={{ display: "grid", gap: 10 }}>
            {mods.map(m => {
              const verdict = modVerdictLabel(m.installState, version, serverType);
              return (
              <div key={m.source + m.projectId} style={{ display: "grid", gap: 8 }}>
              <div className="lrow">
                <IconBox size={18} className="lr-ico" />
                <div style={{ minWidth: 0 }}>
                  <div className="lr-name">{m.name || m.projectId}</div>
                  <div className="lr-meta">{provenance(m)}</div>
                  {verdict ? (
                    <div className="mono" style={{ fontSize: 12, color: isAdvisoryVerdict(m.installState) ? "var(--warn)" : "var(--bad)" }}>
                      {verdict}
                      {m.checkedAtUnix
                        ? ` · checked ${formatDate(new Date(m.checkedAtUnix * 1000).toISOString())}`
                        : ""}
                    </div>
                  ) : null}
                </div>
                {/* Two buttons since Version: .lr-end wraps, and once the list grows a
                    scrollbar the row narrows enough to stack them. They stay on
                    one line; the name/meta column (minWidth 0) wraps instead. */}
                <span className="lr-end" style={{ display: "flex", gap: 6, flexWrap: "nowrap", flex: "none" }}>
                  {m.source !== "upload" ? (
                    <Button disabled={pending} aria-expanded={versionOpen === m.source + m.projectId}
                      onClick={() => setVersionOpen(versionOpen === m.source + m.projectId ? "" : m.source + m.projectId)}>Version</Button>
                  ) : null}
                  <Button disabled={pending} onClick={() => handleRemove(m)}>Remove</Button>
                </span>
              </div>
              {versionOpen === m.source + m.projectId ? (
                <ModVersionPicker serverId={serverId} source={m.source} projectId={m.projectId}
                  name={m.name || m.projectId} current={m.versionSpec} currentLabel={m.versionLabel} allowUnpinned
                  onSaved={() => { setVersionOpen(""); router.refresh(); }} onCancel={() => setVersionOpen("")} />
              ) : null}
              </div>
              );
            })}
          </div>
        )}
      </ScrollArea>
      {mods.length > 0 ? (
        <p className="mono" style={{ fontSize: 12, color: "var(--warn)" }}>Changes apply on the next start/restart.</p>
      ) : null}
      {cfEnabled ? (
        <select className="field" value={platform} onChange={e => setPlatform(e.target.value)} style={{ width: 160 }}>
          <option value="MODRINTH">Modrinth</option>
          <option value="CURSEFORGE">CurseForge</option>
        </select>
      ) : null}
      <ModCatalog serverId={serverId} serverType={serverType} platform={platform}
        onAdd={add} pending={pending} alternatives={alternatives} installed={installed} />
      {canUpload ? (
        <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
          <input ref={fileInput} type="file" accept=".jar" onChange={onPickJar} style={{ display: "none" }} />
          <Button disabled={pending} onClick={() => fileInput.current?.click()}>Upload .jar</Button>
          <span className="mono" style={{ fontSize: 12, color: "var(--text-mute)" }}>
            Your own plugin/mod. Applies on the next start/restart.
          </span>
        </div>
      ) : null}
      {err ? (
        <div style={{ display: "grid", gap: 4 }}>
          <p style={{ color: "var(--bad)", margin: 0 }}>{err}</p>
          {pinHit && pinHit.msg === err ? (
            <ModVersionPicker serverId={serverId} source={pinHit.hit.platform.toLowerCase()} projectId={pinHit.hit.id}
              name={pinHit.hit.name} current="" allowUnpinned={false}
              onSaved={() => { setPinHit(null); setErr(""); router.refresh(); }} onCancel={() => setPinHit(null)} />
          ) : null}
          {alternatives.length > 0 ? (
            <p className="mono" style={{ fontSize: 12, color: "var(--text-mute)", margin: 0 }}>
              Meanwhile you can {alternatives.join(", or ")}.
            </p>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
