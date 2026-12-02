"use client";

// Danger pane — Settings tab's "Danger" subtab: downgrade core version +
// delete server (+ reset world, for servers that have one).
//
// Own file (unlike ServerSettings.tsx's other inline *Pane helpers) so it can
// be unit-tested directly — task-15 review round 1: mounting the whole
// ServerSettings component just to reach this one subtab would mean faking
// every other pane's server-action imports for no reason relevant to this
// pane's own honesty gate. Mirrors the existing ResourcesPane/ExtraPorts/
// BedrockCrossplay precedent of extracting a Settings subtab into its own
// file.
import { IconAlert, IconReload } from "@/components/icons";
import { DeleteButton } from "@/components/DeleteButton";
import { ResetWorldButton } from "@/components/ResetWorldButton";
import { VersionChange } from "@/components/VersionChange";
import { isProxyType } from "@/lib/minecraft";

export function DangerPane({
  id,
  hostname,
  type,
  version,
  versions,
  blocked,
  modpackManaged,
}: {
  id: string;
  hostname: string;
  type: string;
  version: string;
  versions?: string[];
  blocked: boolean;
  modpackManaged: boolean;
}) {
  // A VELOCITY proxy has no world at all (task-15 review round 1, live QA
  // 2026-08-15): this pane used to unconditionally offer "Regenerate the
  // world…"/Reset World and describe Delete as removing "its world" for
  // every server type, proxy included. `type` already flows in here (used
  // below by VersionChange); isProxyType is the single source for this
  // check (web/lib/minecraft.ts), same as StatusChip/HibernatedHero.
  const proxy = isProxyType(type);
  return (
    <div style={{ maxWidth: 620 }}>
      <div className="divlabel">Danger</div>

      {/* Downgrade — VersionChange with useConfirm tone:danger + requireText:"DOWNGRADE". */}
      {!modpackManaged && (
        <div className="danger" style={{ marginBottom: 14 }}>
          <h3>
            <span className="ico-sq">
              <IconReload size={16} />
            </span>
            Downgrade core version
          </h3>
          <p className="fs-md" style={{ color: "var(--text-dim)", margin: "0 0 14px", maxWidth: "56ch" }}>
            Rolling back below the current version can corrupt a world saved on
            a newer version. A backup is snapshotted first, but recovery is not
            always possible.
          </p>
          <VersionChange
            id={id}
            type={type}
            version={version}
            versions={versions}
            blocked={blocked}
            modpackManaged={modpackManaged}
          />
        </div>
      )}

      <div className="danger">
        <h3>
          <span className="ico-sq">
            <IconAlert size={16} />
          </span>
          Delete server
        </h3>
        <p className="fs-md" style={{ color: "var(--text-dim)", margin: "0 0 14px", maxWidth: "56ch" }}>
          Permanently deletes <b style={{ color: "var(--text)" }}>{hostname.split(".")[0]}</b>
          {proxy ? "" : " and its world"}. Download a backup first if you want to keep it.
        </p>
        {!proxy && (
          <div style={{ marginBottom: 18 }}>
            <p className="fs-md" style={{ color: "var(--text-dim)", margin: "0 0 14px", maxWidth: "56ch" }}>
              Regenerate the world with the current <b style={{ color: "var(--text)" }}>level type</b> /{" "}
              <b style={{ color: "var(--text)" }}>generator settings</b>. Stop the server first.
            </p>
            <ResetWorldButton id={id} hostname={hostname} />
          </div>
        )}
        <DeleteButton id={id} hostname={hostname} serverType={type} />
      </div>
    </div>
  );
}
