import type { ServerBuild } from "@/lib/api";
import { ALL_TYPES } from "@/lib/minecraft";

// BuildInfo shows the jar actually installed on the server's owning node's
// disk (Task 5) — read from itzg's manifest there, not a cache the control
// node keeps (it can't see an agent node's disk at all).
//
// Honesty invariant: installedBuild "" means nothing provably installed
// (never baked, version just changed, custom jar, or a type ReadInstalled
// doesn't support yet) — render NOTHING, not "unknown". updateAvailable is
// only ever true when BOTH installedBuild and latestBuild are real (enforced
// server-side, internal/api/files.go GetServerBuild), so an unknown latest
// can never render as "up to date" — there is no such branch here at all.

// typeLabel names the server core for the build line, from the SAME map the
// create form and version-change UI use (web/lib/minecraft.ts ALL_TYPES) —
// one label source, not a second copy that can drift from it. Unrecognized/
// missing type falls back to "PAPER"'s label, mirroring internal/provision's
// own "" -> PAPER default (BuildEnv, mcbuilds.normalizeType).
//
// internal/provision.ReadInstalled populates Build for PAPER and PURPUR
// manifests; Vanilla's Build is always "" (readVanillaInstalled has no
// manifest to read a build id from), so it never reaches this component at
// all — hardcoding "Paper" here used to be an honesty bug once ReadInstalled
// learned the Purpur manifest and this label wasn't updated to match (2026-07
// whole-branch review finding: a Purpur server rendered "Paper build 2568").
function typeLabel(type?: string): string {
  const found = ALL_TYPES.find(([value]) => value === (type || "PAPER"));
  return found ? found[1] : "Paper";
}

export function BuildInfo({ build, type }: { build?: ServerBuild; type?: string }) {
  if (!build?.installedBuild) return null;
  return (
    <>
      <div className="gv mute fs-xs" style={{ marginTop: 2 }}>
        {typeLabel(type)} build {build.installedBuild}
        {build.updateAvailable ? ` · Update available: ${build.latestBuild}` : ""}
      </div>
      <div className="gv mute fs-2xs" style={{ marginTop: 2 }}>
        Build updates apply when you start or restart the server.
      </div>
    </>
  );
}
