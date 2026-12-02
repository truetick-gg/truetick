"use client";
import { useState, useEffect, useTransition } from "react";
import {
  listServerWorldsAction,
  setActiveWorldAction,
  deleteServerWorldAction,
  addServerModAction,
} from "@/app/actions";
import { Button, Empty, useConfirm, Chip, PaneHead, GrassCube } from "@/components/ui";
import { sparkBundledInJar } from "@/lib/minecraft";
import { modKindFor } from "@/lib/modKind";
import type { ServerMod, ServerWorld, ServerWorldList } from "@/lib/api";

// The two one-click installs below, spelled the way the CATALOG would write
// them: `id` is the Modrinth project id ModsManager sends (the hit's `h.id`),
// `slug` is the other name the same project answers to. Both are needed:
//
//   - we ADD by id, so a plugin installed here and the same plugin installed
//     from the catalog land on ONE row instead of two;
//   - we CHECK both, because server_mods carries slug-keyed rows — this tab
//     wrote them itself until this fix.
//
// Two rows for one project is not a cosmetic duplicate: itzg resolves
// MODRINTH_PROJECTS as one batch, Modrinth answers for a project once however
// many of its names were asked for, and the whole batch is then refused
// ("Project(s) could not be located") before Java starts. yew-smp lost
// 35 min to that on 2026-08-28 and 2h43m on 2026-08-29 — both times because
// this tab offered a live Install button for a plugin already installed.
// ids verified against api.modrinth.com/v2/project/<slug> on 2026-08-29.
const SPARK = { id: "l6YH9Als", slug: "spark", name: "Spark" };
const MULTIVERSE = { id: "3wmN97b8", slug: "multiverse-core", name: "Multiverse-Core" };

// installedSet keys rows the way ModsManager and ModCatalog do
// (`source + projectId`), so all three agree on what "already installed" means.
function installedSet(mods: ServerMod[] | undefined): Set<string> {
  return new Set((mods ?? []).map(m => m.source + m.projectId));
}
function hasProject(installed: Set<string>, p: { id: string; slug: string }): boolean {
  return installed.has("modrinth" + p.id) || installed.has("modrinth" + p.slug);
}

// nestedIn reports the folder a world sits in when it is NOT at the data root.
// A modpack ships its map under saves/ — the CLIENT-side layout — and a server
// never boots from there, so the row has to say where it actually lives
// (essenceevents, 2026-08-25).
function nestedIn(w: ServerWorld): string {
  const i = w.path.lastIndexOf("/");
  return i > 0 ? w.path.slice(0, i + 1) : "";
}

// ---------- main component ----------

const NO_WORLDS: ServerWorldList = { worlds: [], activeName: "", activeMissing: false };

export function Worlds({ id, serverType, version, initialWorlds, installedMods }: {
  id: string; serverType: string; version?: string; initialWorlds?: ServerWorldList;
  // What the server already carries, from the page's own listServerMods() call.
  // Undefined (the page skipped that fetch — VANILLA or a server still
  // installing) is not evidence of an empty list, so the buttons stay live and
  // the API's own duplicate gate is what refuses a second name.
  installedMods?: ServerMod[];
}) {
  const [list, setList] = useState<ServerWorldList>(initialWorlds ?? NO_WORLDS);
  const worlds = list.worlds;
  const [loadErr, setLoadErr] = useState("");
  // Со списком, пришедшим со страницы, первый рендер уже не пустой — грузим
  // сами только когда страница ничего не передала (её вызов не прошёл).
  const [loaded, setLoaded] = useState(!!initialWorlds);
  const [pending, start] = useTransition();
  const confirm = useConfirm();

  // Per-world row errors: world name → message
  const [rowErrs, setRowErrs] = useState<Record<string, string>>({});
  // A deletion that outlives the request (R-N4 B7: it snapshots the server's
  // files first) finishes on its own; the row says so instead of an error.
  const [rowStarted, setRowStarted] = useState<Record<string, boolean>>({});

  // Quick-install state
  const [sparkBusy, setSparkBusy] = useState(false);
  const [sparkErr, setSparkErr] = useState("");
  const [sparkDone, setSparkDone] = useState(false);
  const [multiverseBusy, setMultiverseBusy] = useState(false);
  const [multiverseErr, setMultiverseErr] = useState("");
  const [multiverseDone, setMultiverseDone] = useState(false);

  const isVanilla = serverType === "VANILLA";
  const showMultiverse = serverType === "PAPER" || serverType === "PURPUR";
  // The BUTTON is hidden on Paper/Purpur at every version, and that part needs
  // no version: the Modrinth `spark` project publishes no plugin build at all
  // (113 versions, 0 with a paper/bukkit/spigot/purpur/folia loader — measured
  // 2026-08-04), so the entry would stop the container from starting whatever
  // Minecraft version the server runs.
  const showSpark = !showMultiverse;
  // The "it's already in your server" LINE is a different claim, and it is
  // version-specific: our evidence is a Paper 1.21.11 boot log and a Purpur
  // 1.21.11 jar listing (sources in lib/minecraft.ts), while this panel offers
  // versions down to 1.16.5. Telling a 1.18.2 owner to run /spark would earn
  // them "Unknown command". Below the floor — and for an unreadable version
  // like LATEST — we say only what we measured and holds everywhere.
  const sparkBundled = sparkBundledInJar(serverType, version);
  // Already on the server? Then there is nothing to install, and offering it
  // anyway is what wrote the second row (see SPARK/MULTIVERSE above).
  const installed = installedSet(installedMods);
  const multiverseInstalled = hasProject(installed, MULTIVERSE);
  const sparkInstalled = hasProject(installed, SPARK);
  const modTab = modKindFor(serverType).tab;

  useEffect(() => {
    // The page's own listServerWorlds() call already paid the cost of this
    // fetch — and it isn't a cheap one: ListServerWorlds reads every world's
    // level.dat through the (possibly remote) agent node, so re-running it
    // here on every mount would double that per-world file read on every
    // page open. Skip the fetch when the page handed us data; still run it
    // when initialWorlds is absent, because that means the page's own fetch
    // failed and the tab must not be stuck empty over a transient upstream
    // error.
    if (initialWorlds) return;
    listServerWorldsAction(id).then((r) => {
      setLoaded(true);
      if (r.error) setLoadErr(r.error);
      else setList(r.list ?? NO_WORLDS);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id]);

  function setRowErr(name: string, msg: string) {
    setRowErrs((prev) => ({ ...prev, [name]: msg }));
  }
  function clearRowErr(name: string) {
    setRowErrs((prev) => {
      const next = { ...prev };
      delete next[name];
      return next;
    });
  }

  // ---- set active ----
  function handleSetActive(world: ServerWorld) {
    clearRowErr(world.name);
    start(async () => {
      const r = await setActiveWorldAction(id, world.name);
      if (r.error) {
        setRowErr(world.name, r.error);
      } else {
        // Re-fetch worlds to get updated active flag
        const fresh = await listServerWorldsAction(id);
        if (!fresh.error) setList(fresh.list ?? NO_WORLDS);
      }
    });
  }

  // ---- delete ----
  async function handleDelete(world: ServerWorld) {
    const ok = await confirm({
      tone: "danger",
      title: "Delete world?",
      body: `Delete "${world.name}"? The server's current files are saved first as a “Before world deletion” backup, kept for 72 hours.`,
      confirmLabel: "Delete world",
    });
    if (!ok) return;
    clearRowErr(world.name);
    setRowStarted((prev) => ({ ...prev, [world.name]: false }));
    start(async () => {
      const r = await deleteServerWorldAction(id, world.name);
      if (r.error) setRowErr(world.name, r.error);
      else if (r.pending) setRowStarted((prev) => ({ ...prev, [world.name]: true }));
      else setList(r.list ?? NO_WORLDS);
    });
  }

  // ---- spark quick-install ----
  async function handleInstallSpark() {
    setSparkErr("");
    setSparkBusy(true);
    try {
      const r = await addServerModAction(id, { source: "modrinth", projectId: SPARK.id, name: SPARK.name });
      if (r.error) setSparkErr(r.error);
      else setSparkDone(true);
    } finally {
      setSparkBusy(false);
    }
  }

  // ---- multiverse quick-install ----
  async function handleInstallMultiverse() {
    setMultiverseErr("");
    setMultiverseBusy(true);
    try {
      const r = await addServerModAction(id, { source: "modrinth", projectId: MULTIVERSE.id, name: MULTIVERSE.name });
      if (r.error) setMultiverseErr(r.error);
      else setMultiverseDone(true);
    } finally {
      setMultiverseBusy(false);
    }
  }

  // ---- loading / error states ----
  if (loadErr) {
    return (
      <p className="mono" style={{ color: "var(--bad)", fontSize: 13 }}>
        Failed to load worlds: {loadErr}
      </p>
    );
  }

  if (!loaded) {
    return (
      <p className="mono" style={{ fontSize: 13, color: "var(--text-mute)" }}>
        Loading…
      </p>
    );
  }

  return (
    <div style={{ maxWidth: 680 }}>
      <PaneHead title="Worlds" sub="same world every boot" />

      {/* The list alone cannot say this: when level-name points at a directory
       *  that is not on disk, NO row is marked active and the tab looks fine
       *  while every start quietly generates a new empty world (lindensmp,
       *  2026-08-26 — level-name "Spawnss3" against a folder "SpawnSS3"). */}
      {list.activeMissing && list.activeName && (
        <p
          data-testid="active-world-missing"
          className="mono"
          style={{
            fontSize: 12, color: "var(--bad)", border: "1px solid var(--bad)",
            borderRadius: 6, padding: "8px 10px", margin: "0 0 14px",
          }}
        >
          This server is set to boot <strong>{list.activeName}</strong>, and no folder
          of that name is on disk. Starting it will generate a new empty world.
          Pick the world you want below, or rename the folder in Files.
        </p>
      )}

      {/* ---- Worlds list ---- */}
      {worlds.length === 0 ? (
        <Empty
          title="No worlds yet"
          body="Start the server once to generate a world, or upload one via SFTP."
          cube={false}
        />
      ) : (
        <div style={{ display: "grid", gap: 10, marginBottom: 24 }}>
          {worlds.map((w) => (
            <div key={w.path || w.name} data-testid={`world-row-${w.name}`}>
              <div className="lrow">
                <GrassCube size={20} className="lr-ico" />
                <div style={{ minWidth: 0 }}>
                  <div className="lr-name">{w.name}</div>
                  <div className="lr-meta">
                    {w.active ? "active world" : nestedIn(w) ? `from the modpack · ${nestedIn(w)}` : "linked"}
                  </div>
                </div>
                <span className="lr-end">
                  {w.hardcore && <Chip>hardcore</Chip>}
                  {w.active ? (
                    <Chip dot="good">active</Chip>
                  ) : (
                    <>
                      <Chip>linked</Chip>
                      <Button
                        disabled={pending || !!rowStarted[w.name]}
                        aria-label={`Set active ${w.name}`}
                        onClick={() => handleSetActive(w)}
                      >
                        Set active
                      </Button>
                      <Button
                        variant="danger"
                        disabled={pending || !!rowStarted[w.name]}
                        aria-label={`Delete ${w.name}`}
                        onClick={() => handleDelete(w)}
                      >
                        Delete
                      </Button>
                    </>
                  )}
                </span>
              </div>

              {/* Set-active note */}
              {!w.active && (
                <p className="mono" style={{ fontSize: 11, color: "var(--text-mute)", margin: "6px 0 0" }}>
                  Changing the active world applies on next start.
                </p>
              )}

              {/* Deletion running in the background */}
              {rowStarted[w.name] && (
                <p role="status" className="mono fs-sm" style={{ color: "var(--text-mute)", margin: "6px 0 0" }}>
                  Deletion started. Large worlds take a few minutes. Reload to see it gone; the Audit tab shows how it ended.
                </p>
              )}

              {/* Per-row error */}
              {rowErrs[w.name] && (
                <p className="mono" style={{ color: "var(--bad)", fontSize: 12, margin: "6px 0 0" }}>
                  {rowErrs[w.name]}
                </p>
              )}
            </div>
          ))}
        </div>
      )}

      {/* ---- Bulk transfer note ---- */}
      {/* Files (FileBrowser.tsx) uploads and downloads individual files only
       *  — the picker has no webkitdirectory, drag-drop takes
       *  e.dataTransfer.files with no directory recursion, and a directory
       *  row's own menu offers Rename/Copy/Delete, never Download. The
       *  backend can't serve a folder either (node.go's DownloadFile is
       *  Open + io.Copy, no archiving). A whole world DOES travel as a unit
       *  through a backup (backup.go's CreateFile tars the server's whole
       *  data dir, world folders included) or SFTP — matches the
       *  manage-worlds help article, which says the same thing for the same
       *  reason. */}
      <p className="mono" style={{ fontSize: 12, color: "var(--text-mute)", marginBottom: 24 }}>
        Files uploads and downloads individual files, not whole worlds. For a
        whole world, take a backup (archives your whole /data directory, worlds
        included) or use SFTP.
      </p>

      {/* ---- Recommended plugins ---- */}
      {!isVanilla && (
        <div style={{ borderTop: "1px solid var(--line)", paddingTop: 20 }}>
          <div className="divlabel" style={{ marginBottom: 14 }}>Recommended plugins</div>

          <div style={{ display: "grid", gap: 16 }}>
            {/* Spark — already on the server: say so instead of offering a
             *  second install under our other name for it. */}
            {showSpark && sparkInstalled && (
              <div data-testid="spark-installed">
                <span style={{ fontSize: 13, color: "var(--text-dim)" }}>
                  Performance profiler: already installed. Manage it in the {modTab} tab.
                </span>
              </div>
            )}
            {showSpark && !sparkInstalled && (
              <div>
                <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                  <Button
                    disabled={sparkBusy || sparkDone}
                    busy={sparkBusy}
                    busyLabel="Installing…"
                    aria-label="Install Spark"
                    onClick={handleInstallSpark}
                  >
                    Install Spark
                  </Button>
                  <span style={{ fontSize: 13, color: "var(--text-dim)" }}>
                    Performance profiler: diagnose TPS drops in seconds.
                  </span>
                </div>
                {sparkDone && (
                  <p className="mono" style={{ fontSize: 12, color: "var(--grass)", margin: "6px 0 0" }}>
                    Installed. Applies on next start. Run{" "}
                    <code>/spark profiler --timeout 30</code> in the Console; the
                    spark.lucko.me link appears in the console / logs/latest.log.
                  </p>
                )}
                {sparkErr && (
                  <p className="mono" style={{ color: "var(--bad)", fontSize: 12, margin: "6px 0 0" }}>
                    {sparkErr}
                  </p>
                )}
              </div>
            )}
            {!showSpark && sparkBundled && (
              <div>
                <span style={{ fontSize: 13, color: "var(--text-dim)" }}>
                  Performance profiler: spark is built into your server. Run{" "}
                  <code>/spark profiler --timeout 30</code> in the Console; the
                  spark.lucko.me link appears in the console / logs/latest.log.
                </span>
              </div>
            )}
            {!showSpark && !sparkBundled && (
              <div>
                <span style={{ fontSize: 13, color: "var(--text-dim)" }}>
                  Performance profiler: try <code>/spark profiler --timeout 30</code>{" "}
                  in the Console. We&apos;ve confirmed Paper and Purpur bundle spark
                  on 1.21.11, and your build may too. If the command is unknown,
                  download the jar from spark.lucko.me and add it under Plugins →
                  Upload .jar. The Modrinth <code>spark</code> project publishes
                  no Paper/Bukkit build, so there is nothing for us to install
                  here.
                </span>
              </div>
            )}

            {/* Multiverse-Core — Paper/Purpur only */}
            {showMultiverse && multiverseInstalled && (
              <div data-testid="multiverse-installed">
                <span style={{ fontSize: 13, color: "var(--text-dim)" }}>
                  Manage multiple worlds on one server: Multiverse-Core is already
                  installed. Manage it in the {modTab} tab.
                </span>
              </div>
            )}
            {showMultiverse && !multiverseInstalled && (
              <div>
                <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                  <Button
                    disabled={multiverseBusy || multiverseDone}
                    busy={multiverseBusy}
                    busyLabel="Installing…"
                    aria-label="Install Multiverse-Core"
                    onClick={handleInstallMultiverse}
                  >
                    Install Multiverse-Core
                  </Button>
                  <span style={{ fontSize: 13, color: "var(--text-dim)" }}>
                    Manage multiple worlds on one server.
                  </span>
                </div>
                {multiverseDone && (
                  <p className="mono" style={{ fontSize: 12, color: "var(--grass)", margin: "6px 0 0" }}>
                    Installed. Applies on next start.
                  </p>
                )}
                {multiverseErr && (
                  <p className="mono" style={{ color: "var(--bad)", fontSize: 12, margin: "6px 0 0" }}>
                    {multiverseErr}
                  </p>
                )}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
