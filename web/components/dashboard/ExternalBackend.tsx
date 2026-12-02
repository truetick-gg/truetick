"use client";
import { useState, useTransition } from "react";
import { setExternalBackendAction } from "@/app/actions";
import { Button, CopyChip } from "@/components/ui";

// External backend (2026-07-21 design, internal/api/externalbackend_rpc.go):
// a deterministic PUBLIC port an external Velocity/BungeeCord proxy — running
// on ANOTHER host we don't control — dials to reach this server directly as a
// backend, bypassing our own hostname routing. Flat + Paper-family only; the
// RPC enforces this server-side (SetExternalBackend), mirrored here ONLY so
// the control isn't a dead end for an ineligible server — the eligibility
// check below must never be the only gate. Same shape as BedrockCrossplay.tsx
// (components/server/), but per task-6 brief this one lives in
// components/dashboard/ next to NetworkManager.
//
// Honesty invariant (rule #5): when ineligible, the control renders disabled
// WITH the reason — never hidden silently. When enabled, the copy states
// plainly that the port is public and the forwarding secret is the only
// thing gating access; no invented guarantee of privacy beyond that.
export function ExternalBackend({
  serverId,
  plan,
  engine,
  enabled,
  address,
  modpackManaged,
}: {
  serverId: string;
  plan: string;
  // Server.type (e.g. "PAPER", "PURPUR", "VANILLA", "FABRIC", ...).
  engine: string;
  enabled: boolean;
  // externalBackendAddress from the API — "<node public ip>:<port>", empty
  // when off/unknown OR when enabled but the node hasn't reported its public
  // IP yet (internal/api/service.go computes this empty in that case) — a
  // legitimate enabled+unknown-address state, not an error.
  address: string;
  // Whether the server runs a modpack (s.modpackPlatform truthy at the mount
  // site). provision.PaperFamilyPlain(type, modpackPlatform) — the RPC's
  // real gate — excludes modpack servers even when the engine is
  // Paper/Purpur, so this must be checked here too or a modpack-on-Paper
  // server looks eligible in the UI and is only rejected by the RPC on
  // click (task-6 review finding).
  modpackManaged: boolean;
}) {
  const [pending, start] = useTransition();
  const [err, setErr] = useState("");

  // Mirrors provision.PaperFamilyPlain(type, modpackPlatform) exactly — both
  // the type check AND the modpack exclusion.
  const paperFamily =
    ["PAPER", "PURPUR", ""].includes((engine ?? "").toUpperCase()) && !modpackManaged;
  const reasons: string[] = [];
  if (plan !== "flat") reasons.push("the flat plan");
  if (!paperFamily) reasons.push("a Paper or Purpur server");

  function handleToggle(next: boolean) {
    setErr("");
    start(async () => {
      const r = await setExternalBackendAction(serverId, next);
      if (r.error) setErr(r.error);
    });
  }

  if (reasons.length > 0) {
    return (
      <div style={{ maxWidth: 480 }}>
        <div className="divlabel">External backend</div>
        <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
          Requires {reasons.join(" and ")}. This lets an external Velocity proxy on another host dial
          this server directly.
        </p>
      </div>
    );
  }

  return (
    <div style={{ maxWidth: 480 }}>
      <div className="divlabel">External backend</div>
      <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
        Let an external Velocity proxy on another host dial this server directly, bypassing
        hostname routing.{" "}
        <a href="/guides/external-velocity-proxy" className="mono" style={{ color: "var(--grass-bright)" }}>
          Setup guide
        </a>
      </p>

      {enabled ? (
        <div style={{ display: "grid", gap: 12 }}>
          <div>
            <label className="field-label">Dial address</label>
            {address ? (
              <CopyChip text={address} />
            ) : (
              <span className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
                Dial address pending. It appears once the node reports its public IP.
              </span>
            )}
          </div>
          <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
            This opens a public port. Anyone can reach it; the only thing stopping a stranger from
            joining is your proxy&apos;s forwarding secret, so keep it private.
          </p>
          {err && (
            <p style={{ color: "var(--bad)", margin: 0 }} className="mono fs-sm">
              {err}
            </p>
          )}
          <Button disabled={pending} busy={pending} busyLabel="Disabling…" onClick={() => handleToggle(false)}>
            Disable
          </Button>
        </div>
      ) : (
        <div style={{ display: "grid", gap: 12 }}>
          {err && (
            <p style={{ color: "var(--bad)", margin: 0 }} className="mono fs-sm">
              {err}
            </p>
          )}
          <Button
            disabled={pending}
            busy={pending}
            busyLabel="Enabling…"
            onClick={() => handleToggle(true)}
            aria-label="Enable external backend"
          >
            Enable external backend
          </Button>
        </div>
      )}
    </div>
  );
}
