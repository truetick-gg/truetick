"use client";
import { useEffect, useState, useTransition } from "react";
import { addServerModAction, listModVersionsAction } from "@/app/actions";
import type { ModVersion } from "@/lib/api";
import { Button } from "@/components/ui";
import { formatDate } from "@/lib/formatDate";

// Picks the build of one catalog project this server installs. The list comes
// from ListModVersions: this server's loader and Minecraft version only, betas
// included — a pin by id skips itzg's own compatibility check, so a build for
// another version is never offered. Saving is AddServerMod again: the row is
// upserted with the new versionSpec ("" = not pinned).
//
// allowUnpinned is false when the caller already knows the project has no
// stable build here (an add refused as pre-release-only). The picker also
// drops "not pinned" itself on Modrinth when no listed build is a release:
// that is the one choice itzg cannot resolve there (catalog ErrPrereleaseOnly).
export function ModVersionPicker({ serverId, source, projectId, name, current, currentLabel = "", allowUnpinned, onSaved, onCancel }: {
  serverId: string; source: string; projectId: string; name: string;
  // currentLabel: the stored pin's version number, when one was recorded.
  current: string; currentLabel?: string; allowUnpinned: boolean;
  onSaved: () => void; onCancel: () => void;
}) {
  const [versions, setVersions] = useState<ModVersion[] | null>(null);
  const [partial, setPartial] = useState(false);
  const [loadErr, setLoadErr] = useState("");
  const [choice, setChoice] = useState(current);
  const [err, setErr] = useState("");
  const [pending, start] = useTransition();

  useEffect(() => {
    let live = true;
    listModVersionsAction(serverId, source, projectId).then(r => {
      if (!live) return;
      if (r.error) { setLoadErr(r.error); return; }
      const vs = r.versions ?? [];
      setVersions(vs);
      setPartial(r.partial === true);
      // A pin stored by version number (API) is the same build as the listed
      // id: select the listed option instead of showing the build twice.
      const same = current ? vs.find(v => v.number === current && v.id !== current) : undefined;
      if (same) setChoice(same.id);
      // Nothing pinned and "not pinned" not offered: start on the newest build
      // rather than on an option that isn't in the list.
      else if (!current && !unpinnedOffered(source, vs, allowUnpinned) && vs.length > 0) setChoice(vs[0].id);
    });
    return () => { live = false; };
  }, [serverId, source, projectId, current, allowUnpinned]);

  function save() {
    start(async () => {
      setErr("");
      const r = await addServerModAction(serverId, { source, projectId, name, versionSpec: choice });
      if (r.error) { setErr(r.error); return; }
      onSaved();
    });
  }

  const note = (text: string, color = "var(--text-mute)") => (
    <p className="mono" style={{ fontSize: 12, color, margin: 0 }}>{text}</p>
  );
  if (loadErr) {
    return (
      <div style={{ display: "grid", gap: 6 }}>
        {note(loadErr, "var(--bad)")}
        <span><Button onClick={onCancel}>Close</Button></span>
      </div>
    );
  }
  if (!versions) return note("Loading versions…");

  const matchesCurrent = (v: ModVersion) => !!current && (v.id === current || v.number === current);
  // The stored pin is not among the listed builds: removed by its author, a
  // build for the Minecraft version this server ran before, or — on a partial
  // list — an older file. Kept selectable so the select states what is stored.
  const orphan = !!current && !versions.some(matchesCurrent);
  const offerUnpinned = unpinnedOffered(source, versions, allowUnpinned);
  if (versions.length === 0 && !orphan) {
    return (
      <div style={{ display: "grid", gap: 6 }}>
        {note(partial
          ? `None of the newest files ${sourceName(source)} lists for this server's loader and Minecraft version is a build of ${name}.`
          : `${name} has no builds for this server's loader and Minecraft version.`)}
        <span><Button onClick={onCancel}>Close</Button></span>
      </div>
    );
  }

  const chosen = versions.find(v => v.id === choice);
  const unchanged = choice === current || (!!chosen && matchesCurrent(chosen));
  return (
    <div style={{ display: "grid", gap: 8 }}>
      <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
        <select className="field" aria-label={`Version of ${name}`} value={choice}
          onChange={e => setChoice(e.target.value)} disabled={pending} style={{ minWidth: 0, maxWidth: "100%" }}>
          {offerUnpinned ? (
            <option value="">{source === "modrinth" ? "Latest release (not pinned)" : "Not pinned"}</option>
          ) : null}
          {orphan ? <option value={current}>{currentLabel || current} (pinned, not listed)</option> : null}
          {versions.map(v => <option key={v.id} value={v.id}>{versionLabel(v)}</option>)}
        </select>
        <Button disabled={pending || unchanged} onClick={save}>{pending ? "Saving…" : "Save"}</Button>
        <Button disabled={pending} onClick={onCancel}>Cancel</Button>
      </div>
      {orphan && choice === current
        ? note(`${currentLabel || current} is pinned but not among the builds listed for this server's loader and Minecraft version${partial ? " (or is older than the newest files listed)" : ""}.`, "var(--warn)")
        : null}
      {partial ? note(`${sourceName(source)} has more files for this Minecraft version than were read, so only the newest are listed here.`) : null}
      {chosen && chosen.type && chosen.type !== "release" ? (
        note(`${chosen.number} is marked ${chosen.type} by its author. The server installs exactly this build on every start until you change it here.`, "var(--warn)")
      ) : null}
      {err ? <p style={{ color: "var(--bad)", margin: 0 }}>{err}</p> : null}
    </div>
  );
}

function sourceName(source: string): string {
  return source === "curseforge" ? "CurseForge" : "Modrinth";
}

// "Not pinned" resolves to the latest release on Modrinth (itzg's
// versionType=release); with no release among the builds it cannot resolve at
// all. An untyped build counts as stable, as in catalog.pickBuild.
function unpinnedOffered(source: string, versions: ModVersion[], allowUnpinned: boolean): boolean {
  if (!allowUnpinned) return false;
  if (source !== "modrinth" || versions.length === 0) return true;
  return versions.some(v => v.type === "release" || v.type === "");
}

export function versionLabel(v: ModVersion): string {
  const parts = [v.number || v.id];
  if (v.type) parts.push(v.type);
  if (v.publishedUnix) parts.push(formatDate(new Date(v.publishedUnix * 1000).toISOString()));
  return parts.join(" · ");
}
