"use client";

// ServerSettings — Settings tab: settings-rail + dirty model + sticky save bar.
//
// Rail sections: General · Version & world · Properties · Alerts — sep — Danger
//
// PERSISTENCE MAPPING:
//   motd               → setServerMotdAction
//   properties + idle  → setServerPropertiesAction
//   alertWebhookUrl +
//     alertsOn         → setServerAlertWebhookAction  (alertsOn=false clears URL)
//   core / version     → EXCLUDED from shared SaveBar — kept inside the existing
//                        VersionChange component with its own Apply button because
//                        version change triggers a container recreate (heavy op,
//                        not appropriate for a "save all" pattern). This is the
//                        honest safe choice: no phantom dirty count from a pending
//                        version change that would block "Save settings".
//
// Danger pane: DeleteButton (useConfirm + requireText=hostname) + VersionChange
//              downgrade (useConfirm tone:danger + requireText:"DOWNGRADE").

import { useState, useTransition, useMemo } from "react";
import { useRouter } from "next/navigation";
import {
  PaneHead,
  RunBanner,
  SaveBar,
  PropGroup,
  PropRow,
  SearchBox,
  ScrollArea,
  Field,
  Button,
  Toggle,
  CopyChip,
  useConfirm,
} from "@/components/ui";
import {
  IconReload,
  IconCheck,
} from "@/components/icons";
import { VersionChange } from "@/components/VersionChange";
import { ImportWorld } from "@/components/ImportWorld";
import { ServerListCard } from "./ServerListCard";
import { ExtraPorts } from "./ExtraPorts";
import { CustomDomains } from "./CustomDomains";
import { BedrockCrossplay } from "./BedrockCrossplay";
import { ChangeRegionCard } from "./ChangeRegionCard";
import { RenameServerCard } from "./RenameServerCard";
import { ExternalBackend } from "@/components/dashboard/ExternalBackend";
import { ResourcesPane } from "./ResourcesPane";
import { DangerPane } from "./DangerPane";
import { BuildInfo } from "./BuildInfo";
import { validateMotd } from "@/lib/motd";
import { embedSnippets } from "@/lib/embed";
import {
  setServerMotdAction,
  setServerPropertiesAction,
  setServerAlertWebhookAction,
  restartServerAction,
  setPublicStatusAction,
  setWakeOnJoinAction,
  enableSftpAction,
  rotateSftpPasswordAction,
  disableSftpAction,
} from "@/app/actions";
import { changedValues, useDirtyModel } from "./useDirtyModel";
import { formatDay, nameSuffix } from "@/lib/serverName";
import { isSessionCheckUnavailable, SESSION_CHECK_MESSAGE } from "@/lib/session-check";
// Next's own predicate for the error redirect() throws (not re-exported from
// next/navigation), as in lib/routeAuth.ts.
import { isRedirectError } from "next/dist/client/components/redirect-error";
import type { Server, ServerBuild, ServerDomain, ServerDomainSetup, ServerMoveRegion } from "@/lib/api";

// ---------------------------------------------------------------------------
// Property definitions (the only copy of the field list; internal/serverprops is its Go counterpart)
// ---------------------------------------------------------------------------

type FieldDef =
  | { key: string; label: string; sub: string; kind: "bool" }
  | { key: string; label: string; sub: string; kind: "int"; min: number; max: number }
  | { key: string; label: string; sub: string; kind: "enum"; options: string[] }
  | { key: string; label: string; sub: string; kind: "text"; maxLen: number };

type GroupDef = { title: string; fields: FieldDef[] };

// Fields that flag DANGER when their value equals the given sentinel
const DANGER_WHEN: Record<string, string> = {
  hardcore: "true",
  "online-mode": "false",
};

const PROP_GROUPS: GroupDef[] = [
  {
    title: "Core gameplay",
    fields: [
      { key: "gamemode", label: "Game mode", sub: "gamemode", kind: "enum", options: ["survival", "creative", "adventure", "spectator"] },
      { key: "difficulty", label: "Difficulty", sub: "difficulty", kind: "enum", options: ["peaceful", "easy", "normal", "hard"] },
      { key: "hardcore", label: "Hardcore", sub: "hardcore", kind: "bool" },
      { key: "pvp", label: "PvP", sub: "pvp", kind: "bool" },
      { key: "max-players", label: "Max players", sub: "max-players", kind: "int", min: 1, max: 200 },
      { key: "view-distance", label: "View distance", sub: "view-distance", kind: "int", min: 3, max: 32 },
      { key: "simulation-distance", label: "Simulation distance", sub: "simulation-distance", kind: "int", min: 3, max: 32 },
      { key: "spawn-protection", label: "Spawn protection", sub: "spawn-protection", kind: "int", min: 0, max: 64 },
      { key: "allow-nether", label: "Allow Nether", sub: "allow-nether", kind: "bool" },
      { key: "allow-flight", label: "Allow flight", sub: "allow-flight", kind: "bool" },
    ],
  },
  {
    title: "Performance",
    fields: [
      { key: "sync-chunk-writes", label: "Sync chunk writes", sub: "sync-chunk-writes", kind: "bool" },
    ],
  },
  {
    title: "Spawning & world",
    fields: [
      { key: "spawn-monsters", label: "Spawn monsters", sub: "spawn-monsters", kind: "bool" },
      { key: "spawn-animals", label: "Spawn animals", sub: "spawn-animals", kind: "bool" },
      { key: "spawn-npcs", label: "Spawn villagers", sub: "spawn-npcs", kind: "bool" },
      { key: "generate-structures", label: "Generate structures", sub: "generate-structures", kind: "bool" },
      { key: "enable-command-block", label: "Command blocks", sub: "enable-command-block", kind: "bool" },
      { key: "force-gamemode", label: "Force game mode", sub: "force-gamemode", kind: "bool" },
      { key: "level-seed", label: "Level seed", sub: "level-seed", kind: "text", maxLen: 128 },
      { key: "level-type", label: "Level type", sub: "level-type (modpack world types: DEFAULT, skygrid, compactsky…)", kind: "text", maxLen: 64 },
      { key: "generator-settings", label: "Generator settings", sub: `generator-settings (JSON, e.g. {"Topography-Preset":"Sky Factory 4"})`, kind: "text", maxLen: 1024 },
    ],
  },
  {
    title: "Access",
    fields: [
      { key: "white-list", label: "Whitelist", sub: "white-list", kind: "bool" },
      { key: "online-mode", label: "Online mode (auth)", sub: "online-mode", kind: "bool" },
      // The sub line states the SCOPE of the key, not a privacy promise: it
      // governs the IP and nothing else. The join line it appears on also
      // carries the player's coordinates, which this does not touch, and
      // Minecraft's own documentation for the key spells out that plugins can
      // still log IPs themselves ("This does not impact the ability of plugins
      // to log the IP addresses of players" — docs.papermc.io/paper/reference/
      // server-properties, read 2026-08-15). Both belong in front of an owner
      // who is turning this on for a player who asked for privacy, because
      // "off" would otherwise read as "no IP is recorded anywhere".
      //
      // "off" here is log-ips=false. Unset stays "default" in the control
      // above (the empty option), so a server nobody has touched never renders
      // as though IP logging were already off.
      {
        key: "log-ips",
        label: "Log player IPs",
        sub: "log-ips · Off keeps the joining player's IP out of the log. It covers only the IP: the same line still logs their coordinates, and plugins can log IPs on their own.",
        kind: "bool",
      },
    ],
  },
  {
    title: "Resource pack",
    fields: [
      { key: "resource-pack", label: "Resource pack URL", sub: "resource-pack", kind: "text", maxLen: 2048 },
      { key: "resource-pack-sha1", label: "SHA-1", sub: "resource-pack-sha1", kind: "text", maxLen: 40 },
      { key: "require-resource-pack", label: "Require resource pack", sub: "require-resource-pack", kind: "bool" },
    ],
  },
];

// Sleep is a special group: uses the idle-timeout pseudo-key (not a server.property key).
// The "8 min" figure quotes the platform default (`idleTimeout` in the prod configs);
// change it here if that config ever changes.
const SLEEP_GROUP: GroupDef = {
  title: "Sleep",
  fields: [
    { key: "__idle__", label: "Hibernate after N minutes empty", sub: "truetick.hibernate-after · 0 = platform default (8 min)", kind: "int", min: 0, max: 1440 },
  ],
};

// ---------------------------------------------------------------------------
// Build the initial values map for the dirty model from server state
// ---------------------------------------------------------------------------

export interface ServerSettingsProps {
  id: string;
  hostname: string;
  running: boolean;
  state: string;
  motd: string;
  properties: Record<string, string>;
  idleTimeoutMinutes: number;
  alertWebhookUrl: string;
  // alertsOn is derived: truthy URL → true
  type: string;
  version: string;
  versions?: string[]; // live Mojang version list for the version dropdown
  blocked: boolean; // version change / world import blocked (server not stopped)
  modpackManaged: boolean;
  publicSlug: string;          // "" when never enabled
  publicStatusEnabled: boolean;
  publicShowAddress: boolean;
  publicBaseUrl: string;       // e.g. "https://truetick.gg" — for displaying the share URL
  wakeOnJoin: boolean;         // fail-open honesty default: true (see lib/api toServer)
  plan: string;
  ramMb: number;
  maxRamMb: number;
  ports: NonNullable<Server["ports"]>;
  sftpEnabled: boolean;
  // Bedrock crossplay — derived by the page (parent server component) from
  // the server's mods+ports, not tracked here (see BedrockCrossplay.tsx).
  bedrockEnabled: boolean;
  bedrockPort: number | null;
  bedrockPendingRestart: boolean;
  // External backend (2026-07-21 design) — derived by the page from
  // externalBackendPort/externalBackendAddress, not tracked here (see
  // components/dashboard/ExternalBackend.tsx).
  externalBackendEnabled: boolean;
  externalBackendAddress: string;
  // Java feature release as sent by the API (server.javaRuntime); "" when the
  // image is not an itzg Minecraft one (VELOCITY, PUMPKIN) or the
  // control-plane predates the field. Passed straight through to
  // VersionChange, which drops its Java line rather than guessing. Read-only,
  // so deliberately absent from buildInitialVals and the dirty model.
  javaRuntime: string;
  // The active world's REAL hardcore flag (Task 3's ListServerWorlds), not
  // the server.properties value the owner typed — those two can disagree
  // (the original bug this task exists to fix). null = the page's worlds
  // fetch failed; we say nothing rather than guess. Read-only, so
  // deliberately absent from buildInitialVals and the dirty model, same as
  // javaRuntime above.
  worldHardcore: boolean | null;
  // Server.networkId (network-config-ownership task 8) — "" / absent = not a
  // network member. A member's server.properties online-mode is rendered by
  // the arc itself, as `false` in BOTH auth modes: that value is the condition
  // for modern forwarding (the proxy does the authenticating), not one half of
  // the premium/offline switch. The matching rule PaperMC imposes binds
  // velocity.toml's online-mode to the backend's proxies.velocity.online-mode
  // in paper-global.yml — server.properties is not part of it (design spec §5
  // table). (Final review, Minor 8: this used to say the field "must equal
  // Network.authMode", which is wrong in the direction that would put
  // online-mode=true on an offline network's backends.)
  //
  // A per-server toggle that could set it independently is the "two handles on
  // one property" class the multi-region-networks arc fixed six times, so the
  // field is locked (not merely overwritten silently) whenever this is set.
  // Read-only, so deliberately absent from buildInitialVals/dirty model like
  // javaRuntime above.
  networkId?: string;
  // Custom domains (2026-09-08-custom-domains): domains claimed for this
  // server plus the exact DNS record to show the customer, straight from
  // ListServerDomains — never a separately-derived hostname/IP prop (see
  // CustomDomains.tsx's own header comment for why). Read-only inputs to a
  // section that persists through its own actions, same as ports/bedrock/
  // external-backend above, so — like those — deliberately absent from
  // buildInitialVals/dirty model.
  domains: ServerDomain[];
  domainSetup: ServerDomainSetup;
  // The jar actually installed on this server's node (GetServerBuild). It used
  // to render inside the page's Version info tile — an at-a-glance tile that
  // carried a four-line paragraph about applying on restart (ADR-0072). It now
  // sits in the pane where the version is actually changed, next to the control
  // that produces the restart it talks about. Read-only, so deliberately absent
  // from buildInitialVals/dirty like javaRuntime and networkId above.
  build?: ServerBuild;
  // Region control (ADR-0079) — moved from the page body into its own Settings
  // tab (whole-branch review: the owner rejected a permanently-visible card
  // with two disabled buttons sitting above the metrics strip on the common,
  // running-server case). currentRegion/regions/moveSizeMb are the exact same
  // GetServer/ListServerMoveRegions data page.tsx already fetched for the old
  // card — nothing new is fetched here, and the fetch stays owner-gated in
  // page.tsx (a non-owner or a failed read both fail-soft to regions: []).
  // The Region tab itself is built from regions.length, so it disappears for
  // both of those cases the same way the old page-body gate did. Read-only,
  // so deliberately absent from buildInitialVals/dirty model like the other
  // page-derived props above.
  currentRegion: string;
  regions: ServerMoveRegion[];
  moveSizeMb: number;
  // Rename (ADR-0083) — same page-derived, read-only idiom as currentRegion/
  // regions/moveSizeMb above, so deliberately absent from buildInitialVals/
  // dirty model. canRename gates the "Server name" tab: it is
  // server.renameAvailable (the exact role+flag gate RenameServer itself
  // enforces), NEVER isOwner alone — with the owner flag off, an owner must
  // not see a control that can only answer "isn't available yet". renaming
  // is server.renaming: a rename is in progress or held, so the card shows a
  // stated reason instead of its normal controls.
  canRename: boolean;
  renaming: boolean;
  nextRenameAt: string;
  // previousNames renders OUTSIDE the canRename-gated pane (fix round 1,
  // M10) — right below, visible to every member who can see this server,
  // not only the ones renameAvailable lets rename it.
  previousNames: { name: string; expiresAt: string }[];
  renameHoldUntil: string;
  renameNextIfNow: string;
  // Whether the rename cooldown applies to THIS session (fix round 1, I2):
  // the API computes next_rename_at unconditionally, but only enforces it on
  // non-admins (RenameServer's own !admin check) — page.tsx wires this from
  // the panel's own platform-admin notion (session.role !== "admin"), never
  // re-derived here.
  cooldownApplies: boolean;
  // Server.networkPort (network-config-ownership) — a network member routes
  // by port even with no hostname override, so RenameServerCard's inNetwork
  // must OR it with networkId (fix round 1, I3: mirrors RenameServer's own
  // gate, `srv.NetworkID != "" || srv.NetworkPort != 0`). Read-only, so
  // deliberately absent from buildInitialVals/dirty model like networkId.
  networkPort?: number;
}

type SettingsVals = Record<string, string>;

function buildInitialVals(props: ServerSettingsProps): SettingsVals {
  const v: SettingsVals = {};
  // motd
  v.motd = props.motd ?? "";
  // alertsOn + alertWebhookUrl
  v.alertWebhookUrl = props.alertWebhookUrl ?? "";
  v.alertsOn = props.alertWebhookUrl ? "true" : "false";
  // idle timeout (special pseudo-key)
  v.__idle__ = String(props.idleTimeoutMinutes ?? 0);
  // server.properties
  const sp = props.properties ?? {};
  for (const g of [...PROP_GROUPS, SLEEP_GROUP]) {
    for (const f of g.fields) {
      if (f.key === "__idle__") continue; // handled above
      v[f.key] = sp[f.key] ?? "";
    }
  }
  return v;
}

// ---------------------------------------------------------------------------
// Pane components
// ---------------------------------------------------------------------------

type PaneProps = {
  id: string;
  model: ReturnType<typeof useDirtyModel<SettingsVals>>;
  running: boolean;
  onRestart: () => void;
};

function RunningBanner({ running, onRestart }: { running: boolean; onRestart: () => void }) {
  if (!running) return null;
  return (
    <RunBanner
      tone="warn"
      action={
        <Button
          icon={<IconReload size={14} />}
          style={{ marginLeft: "auto" }}
          onClick={onRestart}
        >
          Restart now
        </Button>
      }
    >
      Server is running. Changes apply on the next restart.
    </RunBanner>
  );
}

// ---- General pane (MOTD) ---------------------------------------------------

function GeneralPane({ id, model, running, onRestart }: PaneProps) {
  const { vals, dirty, set, reset } = model;
  const motdErr = vals.motd ? validateMotd(vals.motd) : null;
  const isMotdChanged = dirty.includes("motd");

  return (
    <div style={{ maxWidth: 480 }}>
      <RunningBanner running={running} onRestart={onRestart} />
      <div className="divlabel" style={{ marginTop: running ? 16 : 0 }}>
        Server list
      </div>
      <ServerListCard id={id} motd={vals.motd} running={running} onRestart={onRestart} />
      <div className="divlabel" style={{ marginTop: 28 }}>
        Description (MOTD)
      </div>
      <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
        <div style={{ display: "flex", gap: 8, alignItems: "flex-start" }}>
          <Field
            block
            value={vals.motd}
            onChange={(e) => set("motd", (e.target as HTMLInputElement).value)}
            placeholder="A TrueTick server with live TPS."
            maxLength={128}
            aria-label="Server description (MOTD)"
            style={{ flex: 1 }}
          />
          {isMotdChanged && (
            <button
              type="button"
              className="reset"
              onClick={() => reset("motd")}
              style={{ whiteSpace: "nowrap", marginTop: 6 }}
            >
              reset
            </button>
          )}
        </div>
        {motdErr && (
          <span className="field-hint bad">{motdErr}</span>
        )}
        <p className="mono" style={{ fontSize: 12, color: "var(--text-mute)", margin: 0 }}>
          Shown to players in the multiplayer server list. § color codes work.
        </p>
      </div>
    </div>
  );
}

// ---- Version & world pane --------------------------------------------------

function VersionWorldPane({
  id,
  model,
  running,
  onRestart,
  type,
  version,
  versions,
  blocked,
  modpackManaged,
  javaRuntime,
  build,
}: PaneProps & {
  type: string;
  version: string;
  versions?: string[];
  blocked: boolean;
  modpackManaged: boolean;
  javaRuntime: string;
  build?: ServerBuild;
}) {
  return (
    <div style={{ maxWidth: 520 }}>
      <RunningBanner running={running} onRestart={onRestart} />
      <div className="divlabel" style={{ marginTop: running ? 16 : 0 }}>
        Core &amp; version
      </div>
      {/* VersionChange keeps its own Apply button — out of the shared SaveBar.
          The container recreate on version change is too heavy to fold into a
          bulk "Save settings". This is intentional (see module header). */}
      <VersionChange
        id={id}
        type={type}
        version={version}
        versions={versions}
        blocked={blocked}
        modpackManaged={modpackManaged}
        javaRuntime={javaRuntime}
      />
      <p className="field-hint ok" style={{ marginTop: 8 }}>
        Pinned: it upgrades only when you choose. Downgrades live under Danger.
      </p>
      {/* What is on the node's disk right now, next to the control that changes
          it. BuildInfo renders nothing at all when nothing is provably
          installed — an unknown build is never spelled "unknown". */}
      <BuildInfo build={build} type={type} />

      <div className="divlabel" style={{ marginTop: 28 }}>World</div>
      <ImportWorld id={id} blocked={blocked} />
      <p className="mono" style={{ fontSize: 12, color: "var(--text-mute)", marginTop: 10 }}>
        Migrating? Upload a .zip or .tar.gz (up to 512 MB). Leaving? Download a
        backup from the Backups tab.
      </p>
    </div>
  );
}

// ---- Properties pane -------------------------------------------------------

function PropertiesPane({ id, model, running, onRestart, worldHardcore, networkId }: PaneProps & { worldHardcore: boolean | null; networkId?: string }) {
  const { vals, dirty, set, reset } = model;
  const [q, setQ] = useState("");

  const matchesProp = (f: FieldDef) => {
    if (!q) return true;
    const s = q.toLowerCase();
    return f.label.toLowerCase().includes(s) || f.sub.toLowerCase().includes(s) || f.key.toLowerCase().includes(s);
  };

  // Include Sleep group in the rendered groups
  const allGroups = [...PROP_GROUPS, SLEEP_GROUP];

  const groupsToShow = allGroups.map((g) => ({
    g,
    items: g.fields.filter((f) => matchesProp(f)),
  })).filter((x) => x.items.length > 0);

  return (
    <div>
      <RunningBanner running={running} onRestart={onRestart} />
      <div style={{ marginBottom: 16, marginTop: running ? 16 : 0 }}>
        <SearchBox
          value={q}
          onChange={setQ}
          placeholder="Find a property… (pvp, difficulty, seed)"
        />
      </div>
      {groupsToShow.length === 0 && (
        <p className="mono" style={{ color: "var(--text-mute)" }}>
          No properties match &ldquo;{q}&rdquo;.
        </p>
      )}
      <ScrollArea maxHeight={400}>
        {groupsToShow.map(({ g, items }) => {
          const groupChanged = items.some((f) => dirty.includes(f.key));
          return (
            <PropGroup
              key={g.title}
              title={g.title}
              count={items.length}
              changed={groupChanged}
            >
              {items.map((f) => {
                const isChanged = dirty.includes(f.key);
                const curVal = vals[f.key] ?? "";
                const dangerVal = DANGER_WHEN[f.key];
                // online-mode on a network member is rendered BY the arc as
                // `false`, in both auth modes (design spec §5 table — it is
                // what lets the proxy do the authenticating, not a mirror of
                // Network.authMode) — so the value the owner sees here is the
                // required, safe one for a proxied backend, not a footgun they
                // chose, and DANGER would be a false alarm on a field they can
                // no longer even touch.
                const networkManaged = f.key === "online-mode" && !!networkId;
                const isDanger = dangerVal !== undefined && curVal === dangerVal && !networkManaged;
                const dangerStyle = isDanger
                  ? { borderColor: "var(--bad)", color: "var(--bad)" }
                  : undefined;

                return (
                  <PropRow
                    key={f.key}
                    label={f.label}
                    sub={networkManaged ? `${f.sub} · managed by the network` : f.sub}
                    danger={isDanger}
                    changed={isChanged}
                    onReset={() => reset(f.key)}
                    hint={
                      f.key === "hardcore" && worldHardcore !== null ? (
                        <p className="field-hint">
                          {worldHardcore
                            ? "This world is hardcore. Turning it off normally applies on the next start. Players already in spectator stay there until you put them back with /gamemode survival."
                            : "This world is not hardcore yet. The flag lives inside the world itself; saving this normally applies your choice on the next start."}
                        </p>
                      ) : undefined
                    }
                  >
                    {f.kind === "bool" ? (
                      <Field
                        as="select"
                        sm
                        aria-label={f.label}
                        value={curVal}
                        onChange={(e) => set(f.key, (e.target as HTMLSelectElement).value)}
                        style={dangerStyle}
                        disabled={networkManaged}
                      >
                        <option value="">default</option>
                        <option value="true">on</option>
                        <option value="false">off</option>
                      </Field>
                    ) : f.kind === "enum" ? (
                      <Field
                        as="select"
                        sm
                        aria-label={f.label}
                        value={curVal}
                        onChange={(e) => set(f.key, (e.target as HTMLSelectElement).value)}
                        style={dangerStyle}
                      >
                        <option value="">default</option>
                        {f.options.map((o) => (
                          <option key={o} value={o}>
                            {o}
                          </option>
                        ))}
                      </Field>
                    ) : f.kind === "int" ? (
                      <Field
                        sm
                        type="number"
                        aria-label={f.label}
                        min={f.min}
                        max={f.max}
                        value={curVal}
                        onChange={(e) => set(f.key, (e.target as HTMLInputElement).value)}
                        placeholder="default"
                        style={dangerStyle}
                      />
                    ) : (
                      <Field
                        sm
                        type="text"
                        aria-label={f.label}
                        maxLength={f.maxLen}
                        value={curVal}
                        onChange={(e) => set(f.key, (e.target as HTMLInputElement).value)}
                        placeholder="default"
                      />
                    )}
                  </PropRow>
                );
              })}
            </PropGroup>
          );
        })}
      </ScrollArea>
    </div>
  );
}

// ---- Alerts pane -----------------------------------------------------------

function AlertsPane({ id, model }: PaneProps) {
  const { vals, set } = model;
  const alertsOn = vals.alertsOn === "true";
  const url = vals.alertWebhookUrl;

  return (
    <div style={{ maxWidth: 540 }}>
      {/* No RunningBanner: alerts apply as soon as they are saved — the webhook
          is re-read on every stats poll (SetServerAlertWebhook writes store
          and cache), so "apply on the next restart" was false here and sent
          owners to restart a live server for nothing. */}
      <div className="divlabel">
        Alerts
      </div>
      <p className="fs-sm" style={{ color: "var(--text-dim)", margin: "4px 0 12px" }}>
        Alerts apply as soon as you save, without a restart.
      </p>
      <Toggle
        on={alertsOn}
        onChange={(v) => set("alertsOn", v ? "true" : "false")}
        label="Discord webhook alerts"
        sub="We post when TPS drops below 18 and again when it recovers"
      />
      <div
        style={{
          marginTop: 16,
          opacity: alertsOn ? 1 : 0.45,
          pointerEvents: alertsOn ? "auto" : "none",
          display: "grid",
          gap: 6,
        }}
      >
        <label className="field-label">Webhook URL</label>
        <Field
          block
          value={url}
          onChange={(e) => set("alertWebhookUrl", (e.target as HTMLInputElement).value)}
          placeholder="https://discord.com/api/webhooks/…"
          aria-label="Discord webhook URL"
        />
      </div>
      <p className="mono" style={{ fontSize: 12, color: "var(--text-mute)", marginTop: 12 }}>
        Only Discord webhook URLs are accepted (SSRF containment).
      </p>
    </div>
  );
}

// ---- Public status pane ----------------------------------------------------

function PublicPane({
  id, slug, enabled, showAddress, baseUrl, label,
}: { id: string; slug: string; enabled: boolean; showAddress: boolean; baseUrl: string; label: string }) {
  const router = useRouter();
  const [on, setOn] = useState(enabled);
  const [addr, setAddr] = useState(showAddress);
  const [pending, start] = useTransition();
  const [err, setErr] = useState<string | null>(null);

  function save(nextOn: boolean, nextAddr: boolean) {
    setErr(null);
    start(async () => {
      const r = await setPublicStatusAction(id, nextOn, nextAddr);
      if (r.error) { setErr(r.error); setOn(enabled); setAddr(showAddress); }
      else router.refresh();
    });
  }
  const url = slug ? `${baseUrl}/s/${slug}` : null;
  return (
    <div style={{ maxWidth: 540 }}>
      <div className="divlabel">Public status page</div>
      <Toggle
        on={on}
        onChange={(v) => { setOn(v); save(v, addr); }}
        label="Publish a public status page"
        sub="A shareable public page with live TPS, uptime and player count."
      />
      {on && url && (
        <div style={{ marginTop: 16, display: "grid", gap: 12 }}>
          <div>
            <label className="field-label">Share URL</label>
            <CopyChip text={url} />
            <a href={`/s/${slug}`} target="_blank" rel="noreferrer" className="mono" style={{ marginLeft: 12, color: "var(--grass-bright)" }}>View page ↗</a>
          </div>
          <Toggle
            on={addr}
            onChange={(v) => { setAddr(v); save(on, v); }}
            label="Show connect address"
            sub="Also display the server address so visitors can join straight from the page."
          />
          <EmbedBadge slug={slug} label={label} />
        </div>
      )}
      {err && <p className="field-hint bad" style={{ marginTop: 10 }}>{err}</p>}
      {pending && <p className="mono" style={{ color: "var(--text-mute)", marginTop: 8 }}>Saving…</p>}
    </div>
  );
}

// ---- Embed badge ------------------------------------------------------------
//
// Бейдж живого TPS существует с v2026.07.16, но до сих пор его сниппеты жили
// ТОЛЬКО на публичной странице /s/[slug] — то есть владелец находил их, лишь
// открыв страницу, о которой он же только что узнал. Владелец сидит здесь,
// поэтому и предложение вставить бейдж — здесь.
//
// Публичный статус остаётся строго opt-in: этот блок появляется только когда
// владелец сам включил страницу, и ничего не включает за него.
function EmbedBadge({ slug, label }: { slug: string; label: string }) {
  const { badgeUrl, html, markdown } = embedSnippets(slug, label);
  return (
    <div>
      <div className="divlabel">Embed the live badge</div>
      <p className="field-hint" style={{ marginBottom: 12 }}>
        Put it in a README, on your site or in a Discord message. It re-fetches on every
        load and is cached for at most 15 seconds, so visitors read the same number the
        panel does.
      </p>
      {/* eslint-disable-next-line @next/next/no-img-element */}
      <img src={badgeUrl} alt="Live TPS badge preview" height={40} style={{ display: "block", marginBottom: 12 }} />
      <div style={{ display: "grid", gap: 12 }}>
        <div>
          <label className="field-label">HTML</label>
          <CopyChip text={html} />
        </div>
        <div>
          <label className="field-label">Markdown</label>
          <CopyChip text={markdown} />
        </div>
      </div>
      <p className="field-hint" style={{ marginTop: 12 }}>
        Add <code>?style=card</code> to the badge URL for the wider card with players and uptime.
      </p>
    </div>
  );
}

// ---- Wake on join pane ------------------------------------------------------

function WakePane({ id, enabled }: { id: string; enabled: boolean }) {
  const router = useRouter();
  const [on, setOn] = useState(enabled);
  const [pending, start] = useTransition();
  const [err, setErr] = useState<string | null>(null);

  function save(next: boolean) {
    setErr(null);
    start(async () => {
      const r = await setWakeOnJoinAction(id, next);
      if (r.error) { setErr(r.error); setOn(enabled); }
      else router.refresh();
    });
  }
  return (
    <div style={{ maxWidth: 540 }}>
      <div className="divlabel">Wake on join</div>
      <Toggle
        on={on}
        onChange={(v) => { setOn(v); save(v); }}
        label="Allow players to wake this server by joining"
        sub="When off, joining players can't wake this server. It sleeps until you start it from the panel. Manual starts and idle sleep are unaffected."
      />
      {err && <p className="field-hint bad" style={{ marginTop: 10 }}>{err}</p>}
      {pending && <p className="mono" style={{ color: "var(--text-mute)", marginTop: 8 }}>Saving…</p>}
    </div>
  );
}

// ---- SFTP access pane ------------------------------------------------------

function SftpPane({ id, enabled }: { id: string; enabled: boolean }) {
  const router = useRouter();
  const [on, setOn] = useState(enabled);
  const [pending, start] = useTransition();
  const [err, setErr] = useState<string | null>(null);
  const [cred, setCred] = useState<{ password: string; host: string; port: number; username: string } | null>(null);
  const confirm = useConfirm();

  function enable() {
    setErr(null);
    start(async () => {
      const r = await enableSftpAction(id);
      if (r.error) { setErr(r.error); return; }
      setOn(true);
      setCred({ password: r.password!, host: r.host!, port: r.port!, username: r.username! });
      router.refresh();
    });
  }

  function rotate() {
    setErr(null);
    start(async () => {
      const r = await rotateSftpPasswordAction(id);
      if (r.error) { setErr(r.error); return; }
      setCred({ password: r.password!, host: r.host!, port: r.port!, username: r.username! });
    });
  }

  function disable() {
    start(async () => {
      if (!(await confirm({ title: "Disable SFTP?", body: "The current password stops working.", confirmLabel: "Disable" }))) return;
      const r = await disableSftpAction(id);
      if (r.error) { setErr(r.error); return; }
      setOn(false); setCred(null); router.refresh();
    });
  }

  return (
    <div style={{ maxWidth: 540 }}>
      <div className="divlabel">SFTP access</div>
      <Toggle
        on={on}
        onChange={(v) => (v ? enable() : disable())}
        label="Enable SFTP"
        sub="Upload/download files with an SFTP client (FileZilla, WinSCP)."
      />
      {on && cred && (
        <div style={{ marginTop: 16, display: "grid", gap: 12 }}>
          <div>
            <label className="field-label">Host</label>
            <CopyChip text={cred.host} />
          </div>
          <div>
            <label className="field-label">Port</label>
            <CopyChip text={String(cred.port)} />
          </div>
          <div>
            <label className="field-label">Username</label>
            <CopyChip text={cred.username} />
          </div>
          <div>
            <label className="field-label">Password (shown once)</label>
            <CopyChip text={cred.password} />
          </div>
          <p className="field-hint">Save the password now. It won&apos;t be shown again. Use &ldquo;Rotate&rdquo; to generate a new one.</p>
          <Button onClick={rotate} disabled={pending}>Rotate password</Button>
        </div>
      )}
      {on && !cred && (
        <p className="field-hint" style={{ marginTop: 12 }}>
          SFTP is enabled.{" "}
          <button className="linkbtn" onClick={rotate} disabled={pending}>Rotate password</button>
          {" "}to see new credentials.
        </p>
      )}
      {err && <p className="field-hint bad" style={{ marginTop: 10 }}>{err}</p>}
      {pending && <p className="mono" style={{ color: "var(--text-mute)", marginTop: 8 }}>Working…</p>}
    </div>
  );
}

// ---------------------------------------------------------------------------
// Main component
// ---------------------------------------------------------------------------

type Pane = "general" | "version" | "properties" | "alerts" | "public" | "resources" | "name" | "region" | "wake" | "sftp" | "ports" | "domains" | "bedrock" | "external-backend" | "danger";

export function ServerSettings({
  id,
  hostname,
  running,
  state,
  motd,
  properties,
  idleTimeoutMinutes,
  alertWebhookUrl,
  type,
  version,
  versions,
  blocked,
  modpackManaged,
  publicSlug,
  publicStatusEnabled,
  publicShowAddress,
  publicBaseUrl,
  wakeOnJoin,
  plan,
  ramMb,
  maxRamMb,
  ports,
  sftpEnabled,
  domains,
  domainSetup,
  bedrockEnabled,
  bedrockPort,
  bedrockPendingRestart,
  externalBackendEnabled,
  externalBackendAddress,
  javaRuntime,
  worldHardcore,
  networkId,
  build,
  currentRegion,
  regions,
  moveSizeMb,
  canRename,
  renaming,
  nextRenameAt,
  previousNames,
  renameHoldUntil,
  renameNextIfNow,
  cooldownApplies,
  networkPort,
}: ServerSettingsProps) {
  const router = useRouter();
  const confirm = useConfirm();
  const [pane, setPane] = useState<Pane>("general");
  const [saving, setSaving] = useState(false);
  const [saveMsg, setSaveMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [restartErr, setRestartErr] = useState("");

  const initialVals = useMemo(
    () => buildInitialVals({ id, hostname, running, state, motd, properties, idleTimeoutMinutes, alertWebhookUrl, type, version, blocked, modpackManaged, publicSlug, publicStatusEnabled, publicShowAddress, publicBaseUrl, wakeOnJoin, plan, ramMb, maxRamMb, ports, sftpEnabled, domains, domainSetup, bedrockEnabled, bedrockPort, bedrockPendingRestart, externalBackendEnabled, externalBackendAddress, javaRuntime, worldHardcore, currentRegion, regions, moveSizeMb, canRename, renaming, nextRenameAt, previousNames, renameHoldUntil, renameNextIfNow, cooldownApplies }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [], // intentionally only on mount — hydrate once from server data
  );

  const model = useDirtyModel(initialVals);
  const { vals, saved, dirty, discardAll, commit } = model;

  // MOTD client-side validation gate
  const motdErr = vals.motd ? validateMotd(vals.motd) : null;
  const canSave = !saving && dirty.length > 0 && !motdErr;

  // ---------- Save logic: fan out to SEPARATE real actions ----------

  async function handleSave() {
    if (!canSave) return;
    setSaving(true);
    setSaveMsg(null);

    const errors: string[] = [];
    let nextSaved = { ...saved };

    // --- MOTD ---
    if (dirty.includes("motd")) {
      const r = await setServerMotdAction(id, vals.motd.trim());
      if (r.error) {
        errors.push(`MOTD: ${r.error}`);
      } else {
        nextSaved = { ...nextSaved, motd: vals.motd };
      }
    }

    // --- Properties + idle timeout ---
    const propKeys = [...PROP_GROUPS, SLEEP_GROUP]
      .flatMap((g) => g.fields.map((f) => f.key))
      .filter((k) => k !== "__idle__");
    const propsDirty = dirty.some((k) => propKeys.includes(k) || k === "__idle__");

    if (propsDirty) {
      // Only what this form changed ("" = back to default): the API merges, so a
      // key left out keeps what is stored — the Players tab's whitelist, the
      // Worlds tab's level-name — not the value this page loaded with. null =
      // sleep timer unchanged, the action keeps the stored one.
      const propsPayload = changedValues(saved, vals, propKeys);
      const idleNum = dirty.includes("__idle__") ? Number(vals.__idle__) || 0 : null;
      const r = await setServerPropertiesAction(id, propsPayload, idleNum);
      if (r.error) {
        errors.push(`Properties: ${r.error}`);
      } else {
        // Advance snapshot for all properties + idle
        for (const k of propKeys) nextSaved = { ...nextSaved, [k]: vals[k] };
        nextSaved = { ...nextSaved, __idle__: vals.__idle__ };
      }
    }

    // --- Alerts (webhook URL + alertsOn toggle) ---
    if (dirty.includes("alertsOn") || dirty.includes("alertWebhookUrl")) {
      // alertsOn=false means clear the URL (disable alerts)
      const urlToSave = vals.alertsOn === "true" ? vals.alertWebhookUrl.trim() : "";
      const r = await setServerAlertWebhookAction(id, urlToSave);
      if (r.error) {
        errors.push(`Alerts: ${r.error}`);
      } else {
        nextSaved = {
          ...nextSaved,
          alertWebhookUrl: urlToSave,
          alertsOn: urlToSave !== "" ? "true" : "false",
        };
      }
    }

    setSaving(false);

    if (errors.length === 0) {
      commit(nextSaved);
      // Alerts apply on save (re-read every stats poll); MOTD and properties
      // apply on the next restart. Say which, never "all on next restart".
      const alertsSaved = dirty.includes("alertsOn") || dirty.includes("alertWebhookUrl");
      const restartSaved = dirty.includes("motd") || propsDirty;
      setSaveMsg({
        ok: true,
        text: alertsSaved && restartSaved
          ? "Saved. Alerts apply now, the rest on the next restart"
          : alertsSaved ? "Saved. Alerts apply now" : "Saved. Applies on next restart",
      });
      router.refresh();
    } else {
      // Commit whatever succeeded so those fields don't show as dirty
      commit(nextSaved);
      setSaveMsg({
        ok: false,
        text: errors.join(" · "),
      });
    }
  }

  async function handleDiscard() {
    if (dirty.length === 0) return;
    const ok = await confirm({
      tone: "danger",
      icon: <IconReload size={16} />,
      title: "Discard changes?",
      body: `Discard ${dirty.length} unsaved ${dirty.length === 1 ? "change" : "changes"}? Settings revert to the last saved values.`,
      confirmLabel: "Discard",
    });
    if (ok) {
      discardAll();
      setSaveMsg(null);
    }
  }

  async function handleRestartNow() {
    const ok = await confirm({
      icon: <IconReload size={16} />,
      title: "Restart server?",
      body: "The server will restart. Players will briefly disconnect.",
      confirmLabel: "Restart",
      busyLabel: "Restarting…",
    });
    if (!ok) return;
    // Every outcome that is not a restart says why, next to the control. The
    // action answers { error } for its own refusals. It THROWS when the session
    // check got no answer (SessionCheckUnavailable, told apart by digest: the
    // cookie was kept, nothing ran), and on any failure outside its own try or
    // of the request itself — the panel can't tell whether the restart
    // happened then, so the message claims neither. A definitive session
    // verdict rejects with Next's redirect while Next navigates to /login.
    setRestartErr("");
    try {
      const r = await restartServerAction(id);
      if (r.error) return setRestartErr(r.error);
    } catch (e) {
      if (isRedirectError(e)) return;
      return setRestartErr(isSessionCheckUnavailable(e) ? SESSION_CHECK_MESSAGE : "Couldn't confirm the restart. Check the server's state, then try again.");
    }
    router.refresh();
  }

  const paneProps: PaneProps = {
    id,
    model,
    running,
    onRestart: handleRestartNow,
  };

  // dirty count for SaveBar — exclude version/core (not tracked in dirty model)
  const dirtyCount = dirty.length;

  const SET_TABS: { id: Pane; label: string; danger?: boolean }[] = [
    { id: "general", label: "General" },
    { id: "version", label: "Version & world" },
    { id: "properties", label: "Properties" },
    { id: "alerts", label: "Alerts" },
    { id: "public", label: "Public page" },
    // Free-plan servers are fixed at their tier's RAM — no resize to offer.
    ...(plan !== "free" ? [{ id: "resources" as Pane, label: "Resources" }] : []),
    // Deliberately available on EVERY plan, including free — unlike Resources
    // right above it (do not fold this into that tab): free-plan owners have
    // the fewest other levers, and a region change is one of them. Hidden only
    // when there is nothing to show (regions.length === 0), which is also what
    // a non-owner or a failed fetch fail-soft to in page.tsx — one condition
    // covers both cases, same idiom as the Custom domains tab below.
    ...(canRename ? [{ id: "name" as Pane, label: "Server name" }] : []),
    ...(regions.length > 0 ? [{ id: "region" as Pane, label: "Region" }] : []),
    { id: "wake", label: "Wake on join" },
    { id: "sftp", label: "SFTP access" },
    { id: "ports", label: "Extra ports" },
    // Hidden outright (same idiom as the Bedrock tab below), not shown-with-a-
    // reason like External backend: a network member (ADR-0050) routes by
    // PORT, not hostname, so a custom domain could never reach it, and the
    // page already knows this via networkId — no new prop needed.
    ...(!networkId ? [{ id: "domains" as Pane, label: "Custom domains" }] : []),
    // The RPC (internal/api/bedrock_rpc.go) only ever allows enabling on a
    // plain Paper/Purpur server — mirrors provision.PaperFamilyPlain, the same
    // predicate the installer uses to decide whether it installs anything.
    // Anything else (Vanilla, Fabric/Forge/NeoForge, or a modpack of any core)
    // would make this tab a dead end, so it is hidden rather than shown and
    // then rejected.
    ...(!modpackManaged && (type === "PAPER" || type === "PURPUR" || type === "")
      ? [{ id: "bedrock" as Pane, label: "Bedrock crossplay" }]
      : []),
    // Unlike Bedrock above, this tab is ALWAYS shown — honesty invariant: an
    // ineligible server (wrong plan/engine) gets a disabled control WITH the
    // reason (ExternalBackend.tsx), never a silently hidden tab.
    { id: "external-backend", label: "External backend" },
    { id: "danger", label: "Danger", danger: true },
  ];

  return (
    <div>
      {/* Not "applies on next restart": Alerts, Wake on join, Resources and the
          port panes apply on save. The panes that need a restart say so. */}
      <PaneHead title="Settings" sub="server config" />
      {/* Old addresses (ADR-0083, fix round 1, M10) — rendered here, OUTSIDE
          the canRename-gated "Server name" pane and visible on every subtab:
          any member who can see this server can still be told which of its
          former names keep answering, even when they cannot rename it
          themselves (renameAvailable=false is the common case — the owner
          flag defaults off, so most owners see this and nothing else about
          rename). Only rendered when there is something to say. */}
      {previousNames.length > 0 && (
        <div className="mono" style={{ fontSize: 13, color: "var(--text-dim)", margin: "12px 0" }} data-testid="old-addresses">
          <p style={{ margin: 0 }}>Old addresses</p>
          <ul style={{ paddingLeft: 18, margin: "4px 0 0" }}>
            {previousNames.map((p) => (
              <li key={p.name}>
                {p.name}
                {nameSuffix(hostname)} still works until {formatDay(p.expiresAt)}
              </li>
            ))}
          </ul>
        </div>
      )}
      <div className="subtabs">
        {SET_TABS.map((t) => (
          <button
            key={t.id}
            className={"subtab" + (pane === t.id ? " on" : "") + (t.danger ? " danger" : "")}
            onClick={() => {
              setPane(t.id);
              setRestartErr("");
            }}
          >
            {t.label}
          </button>
        ))}
      </div>
      {/* A failed "Restart now": right above the pane, whose first row is the
          banner holding that button (General also has one on its icon card). */}
      {restartErr && (
        <p role="alert" className="mono" style={{ fontSize: 13, color: "var(--bad)", margin: "12px 0" }}>
          {restartErr}
        </p>
      )}

      <div>
        {pane === "general" && <GeneralPane {...paneProps} />}
        {pane === "version" && (
          <VersionWorldPane
            {...paneProps}
            type={type}
            version={version}
            versions={versions}
            blocked={blocked}
            modpackManaged={modpackManaged}
            javaRuntime={javaRuntime}
            build={build}
          />
        )}
        {pane === "properties" && <PropertiesPane {...paneProps} worldHardcore={worldHardcore} networkId={networkId} />}
        {pane === "alerts" && <AlertsPane {...paneProps} />}
        {pane === "public" && (
          <PublicPane id={id} slug={publicSlug} enabled={publicStatusEnabled} showAddress={publicShowAddress} baseUrl={publicBaseUrl} label={motd} />
        )}
        {pane === "resources" && (
          <ResourcesPane id={id} ramMb={ramMb} plan={plan} maxRamMb={maxRamMb} state={state} />
        )}
        {pane === "name" && (
          <RenameServerCard
            id={id}
            hostname={hostname}
            state={state}
            inNetwork={!!networkId || !!networkPort}
            nextRenameAt={nextRenameAt}
            cooldownApplies={cooldownApplies}
            renameHoldUntil={renameHoldUntil}
            renameNextIfNow={renameNextIfNow}
            sftpEnabled={sftpEnabled}
            customDomains={domains.map((d) => d.domain)}
            renaming={renaming}
          />
        )}
        {pane === "region" && (
          <ChangeRegionCard
            id={id}
            hostname={hostname}
            currentRegion={currentRegion}
            regions={regions}
            sizeMb={moveSizeMb}
            hasExtraPorts={ports.length > 0}
            hasCustomDomains={domains.length > 0}
          />
        )}
        {pane === "wake" && (
          <WakePane id={id} enabled={wakeOnJoin} />
        )}
        {pane === "sftp" && (
          <SftpPane id={id} enabled={sftpEnabled} />
        )}
        {pane === "ports" && (
          <ExtraPorts id={id} plan={plan} state={state} hostname={hostname} ports={ports} />
        )}
        {pane === "domains" && (
          <CustomDomains id={id} plan={plan} domains={domains} setup={domainSetup} />
        )}
        {pane === "bedrock" && (
          <BedrockCrossplay
            serverId={id}
            plan={plan}
            enabled={bedrockEnabled}
            bedrockHost={hostname}
            bedrockPort={bedrockPort}
            pendingRestart={bedrockPendingRestart}
          />
        )}
        {pane === "external-backend" && (
          <ExternalBackend
            serverId={id}
            plan={plan}
            engine={type}
            enabled={externalBackendEnabled}
            address={externalBackendAddress}
            modpackManaged={modpackManaged}
          />
        )}
        {pane === "danger" && (
          <DangerPane
            id={id}
            hostname={hostname}
            type={type}
            version={version}
            versions={versions}
            blocked={blocked}
            modpackManaged={modpackManaged}
          />
        )}

        {/* Global sticky save bar — shown on all panes EXCEPT Danger, Public, Resources,
            Server name, Region, Ports, Domains, Bedrock, and External backend (Danger
            has no model-tracked fields; deletes/downgrades are self-contained flows;
            Public, Resources, Server name, Region, Ports, Domains, Bedrock, and
            External backend persist immediately via their own useTransition, not the
            shared SaveBar — like Region's "move", a rename isn't a persisted field the
            dirty model could track, it's a one-shot action with its own confirm step) */}
        {pane !== "danger" && pane !== "public" && pane !== "resources" && pane !== "name" && pane !== "region" && pane !== "sftp" && pane !== "ports" && pane !== "domains" && pane !== "bedrock" && pane !== "external-backend" && (
          <div>
            {saveMsg && (
              <p
                className="mono"
                style={{
                  fontSize: 13,
                  color: saveMsg.ok ? "var(--good)" : "var(--bad)",
                  margin: "12px 0 0",
                  display: "flex",
                  alignItems: "center",
                  gap: 6,
                }}
              >
                {saveMsg.ok && <IconCheck size={14} />}
                {saveMsg.text}
              </p>
            )}
            <SaveBar
              dirtyCount={dirtyCount}
              saving={saving}
              onSave={handleSave}
              onDiscard={handleDiscard}
            />
          </div>
        )}
      </div>
    </div>
  );
}
