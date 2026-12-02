"use client";
import { useState, useTransition } from "react";
import { updateServerVersionAction } from "@/app/actions";
import { ALL_TYPES, versionOptions } from "@/lib/minecraft";
import { useConfirm } from "@/components/ui";
import { IconAlert } from "@/components/icons";

// Core/version switch for a stopped server. The change is a DB update — the
// container is recreated by the PreStart hook on the next start, /data (world)
// survives. The server's files are snapshotted first ("Before version change",
// 72 hours); on a large server that outlasts the request, and the change shows
// as started (R-N4 B8). Modpack-managed servers don't get the controls: the
// modpack manifest pins their loader+version. `versions` is the live Mojang
// list passed from the page; it falls back to the static list when absent.
// The line for a change whose snapshot outlasted the request: it is running,
// and done is not yet a claim the panel can make.
const VERSION_CHANGE_STARTED =
  "Version change started. The server's current files are saved first, which takes a few minutes on a large server. Start it once that finishes; the Audit tab shows how it ended.";

export function VersionChange({ id, type, version, blocked, modpackManaged, versions, javaRuntime }: {
  id: string; type: string; version: string; blocked: boolean; modpackManaged: boolean; versions?: string[];
  /** Java feature release ("21", "25", …) as sent by the API in
   *  server.javaRuntime; "" or absent for a server whose image is not an itzg
   *  Minecraft image (VELOCITY, PUMPKIN), in which case the line is dropped
   *  rather than guessed. Never derived in this file: the version→JRE rule
   *  lives in provision.JavaRuntimeForVersion, is the same rule that picks the
   *  container's image tag, and moves with Minecraft releases — a copy here
   *  would become a second, stale answer to the same question. */
  javaRuntime?: string;
}) {
  const [t, setT] = useState(type);
  const [v, setV] = useState(version);
  const [pending, start] = useTransition();
  const [err, setErr] = useState("");
  const [ok, setOk] = useState("");
  const confirm = useConfirm();

  // Answers "how do I change the Java version?" where it was actually looked
  // for — a customer was pointed at Settings → Core & version, found only the
  // Minecraft version, and the thread ran on. Says the release AND why there
  // is no control for it, because naming it alone just moves the question.
  //
  // Describes the server as it is configured now, not the pending dropdown
  // selection: `version` is the applied version, and re-deriving a JRE for the
  // unsaved choice would need the mapping duplicated here. Applying a version
  // change refreshes the page and this line with it.
  const javaLine = javaRuntime ? (
    <p className="mono fs-xs" style={{ color: "var(--text-mute)", margin: 0 }}>
      Runs on Java {javaRuntime}. Each server image ships one JRE and we pick the
      image from your Minecraft version, so Java isn&apos;t a separate setting.
    </p>
  ) : null;

  if (modpackManaged) {
    return (
      <div style={{ display: "grid", gap: 6 }}>
        <p className="mono fs-xs" style={{ color: "var(--text-mute)", margin: 0 }}>
          Core &amp; version are managed by the modpack.
        </p>
        {javaLine}
      </div>
    );
  }

  // The current value may predate the live list (snapshots, admin edits) — keep
  // it selectable instead of silently snapping to something else.
  const types = ALL_TYPES.some(([val]) => val === type) ? ALL_TYPES : ([[type, type], ...ALL_TYPES] as [string, string][]);
  const opts = versionOptions(versions);
  const list = opts.includes(version) ? opts : [version, ...opts];
  const unchanged = t === type && v === version;
  // Only treat as a downgrade when BOTH versions are in the list (newest-first
  // after the LATEST sentinel) and the target is older. If the current version
  // is off-list (indexOf === -1), don't force the DOWNGRADE type-to-confirm onto
  // a legitimate upgrade.
  const curIdx = opts.indexOf(version);
  const isDowngrade = curIdx !== -1 && opts.indexOf(v) > curIdx;

  return (
    <div style={{ display: "grid", gap: 10 }}>
      <div style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
        <label className="mono fs-xs">Core{" "}
          <select value={t} disabled={pending || blocked} onChange={e => { setT(e.target.value); setErr(""); setOk(""); }} className="field">
            {types.map(([val, label]) => <option key={val} value={val}>{label}</option>)}
          </select>
        </label>
        <label className="mono fs-xs">Version{" "}
          <select value={v} disabled={pending || blocked} onChange={e => { setV(e.target.value); setErr(""); setOk(""); }} className="field">
            {list.map(ver => <option key={ver} value={ver}>{ver}</option>)}
          </select>
        </label>
        <button className="btn" disabled={pending || blocked || unchanged}
          title={blocked ? "Stop the server first" : ""}
          onClick={async () => {
            if (isDowngrade) {
              const ok = await confirm({
                tone: "danger",
                icon: <IconAlert size={16} />,
                title: "Downgrade core version",
                requireText: "DOWNGRADE",
                body: "Downgrading can corrupt or refuse to load the world. Changes apply on the next start.",
                consequences: [
                  "Worlds saved on a newer version may fail to load on the older one.",
                  "A backup snapshot is taken first, but recovery is not always possible.",
                  "This cannot be undone without re-upgrading manually.",
                ],
                confirmLabel: "Downgrade",
              });
              if (!ok) return;
            }
            start(async () => {
              const r = await updateServerVersionAction(id, t, v);
              setErr(r.error ?? "");
              setOk(r.error ? "" : r.pending ? VERSION_CHANGE_STARTED : "Saved. Applies on next start.");
            });
          }}>
          {pending ? "Applying…" : "Apply"}
        </button>
      </div>
      {javaLine}
      {blocked && <p className="mono fs-xs" style={{ color: "var(--text-mute)", margin: 0 }}>Stop the server to change its core or version.</p>}
      {err && <p style={{ color: "var(--bad)", margin: 0 }}>{err}</p>}
      {ok && <p style={{ color: "var(--good)", margin: 0 }}>{ok}</p>}
    </div>
  );
}
