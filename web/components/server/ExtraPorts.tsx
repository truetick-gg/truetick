"use client";
import { useState, useTransition } from "react";
import { addServerPortAction, removeServerPortAction } from "@/app/actions";
import { Button, CopyChip, useConfirm } from "@/components/ui";
import type { Server } from "@/lib/api";

type Port = NonNullable<Server["ports"]>[number];

// The Simple Voice Chat default. Only a row on this port AND protocol may
// claim the platform wires it in automatically — matching the backend
// trigger exactly (internal/provision/voicechat.go: ContainerPort ==
// voiceChatContainerPort && Proto == "udp"; a tcp/24454 row never matches
// there, so the panel must not claim it here either). And only
// conditionally even then: the wiring fires once the plugin has WRITTEN
// its config file on first boot, not merely once it's installed — there is
// a window between "installed" and "config exists" where the line must not
// claim more than reality.
//
// One constant, two consumers: the "Voice" preset that CREATES the row and
// the note below that CLAIMS we wire it. Written as two literals they drift,
// and the drift is silent in the direction that hurts — the preset would
// keep creating rows while the note kept claiming wiring for a number the
// backend never matches.
const VOICE_CONTAINER_PORT = 24454;

// wakeDependent marks presets whose player traffic cannot wake a sleeping
// server (Bedrock/RakNet has no wake-proxy support) — filtered out on metered
// below by the flag itself, not by matching the display label.
const PRESETS: { label: string; proto: "tcp" | "udp"; containerPort: number; wakeDependent?: boolean }[] = [
  { label: "Geyser", proto: "udp", containerPort: 19132, wakeDependent: true },
  { label: "Voice", proto: "udp", containerPort: VOICE_CONTAINER_PORT },
  { label: "Web-map", proto: "tcp", containerPort: 8100 },
];

export function ExtraPorts({
  id,
  plan,
  state,
  hostname,
  ports,
}: {
  id: string;
  plan: string;
  state: string;
  hostname: string;
  ports: NonNullable<Server["ports"]>;
}) {
  const confirm = useConfirm();
  const [pending, start] = useTransition();
  const [label, setLabel] = useState("");
  const [proto, setProto] = useState<"tcp" | "udp">("tcp");
  const [containerPort, setContainerPort] = useState<string>("");
  const [addErr, setAddErr] = useState<string>("");
  const [removeErr, setRemoveErr] = useState<string>("");

  // Allowlist, not a blocklist (ADR-0055): only flat and metered get extra
  // ports. Anything else — free, or an unrecognized/future plan value —
  // refuses by default instead of silently granting a public binding.
  if (plan !== "flat" && plan !== "metered") {
    return (
      <div style={{ maxWidth: 480 }}>
        <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
          Extra ports need a paid plan. Switch billing to metered or flat to add voice, map, or other service ports.
        </p>
      </div>
    );
  }

  const metered = plan === "metered";
  const presets = metered ? PRESETS.filter((p) => !p.wakeDependent) : PRESETS;
  // The chip reports only what the panel knows — server.state — and asserts
  // nothing about the Docker binding itself. Reason (ADR-0039 §4): add/remove
  // only takes effect on the next start/restart, because Docker cannot add a
  // port binding to a live container, so "server running" is not a claim that
  // THIS port is already listening.
  const portState =
    state === "running"
      ? "server running"
      : state === "hibernated"
        ? metered
          ? "closed · server asleep"
          : "closed · server stopped" // flat doesn't scale to zero — the owner stopped it
        : "closed · server isn't running";

  function applyPreset(p: typeof PRESETS[number]) {
    setLabel(p.label);
    setProto(p.proto);
    setContainerPort(String(p.containerPort));
  }

  function handleAdd() {
    const cp = parseInt(containerPort, 10);
    setAddErr("");
    start(async () => {
      const r = await addServerPortAction(id, proto, cp, label);
      if (r.error) setAddErr(r.error);
      else {
        setLabel("");
        setContainerPort("");
        setProto("tcp");
      }
    });
  }

  async function handleRemove(slot: number) {
    const ok = await confirm({
      tone: "danger",
      title: "Remove port?",
      body: "This port mapping will be removed. Restart the server to apply.",
      confirmLabel: "Remove port",
    });
    if (!ok) return;
    setRemoveErr("");
    start(async () => {
      const r = await removeServerPortAction(id, slot);
      if (r.error) setRemoveErr(r.error);
    });
  }

  return (
    <div style={{ maxWidth: 540 }}>
      <div className="divlabel">Extra ports</div>

      <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginBottom: 16 }}>
        {metered
          ? "Extra ports answer only while the server is running. Traffic on them can't wake a sleeping server, so join in Java first. Restart to apply changes."
          : "Extra ports answer only while the server is running. Restart to apply changes."}
      </p>

      {/* Port list */}
      {ports.length === 0 ? (
        <p className="mono fs-sm" style={{ color: "var(--text-mute)", marginBottom: 16 }}>
          No extra ports configured.
        </p>
      ) : (
        <ul style={{ listStyle: "none", padding: 0, margin: "0 0 16px", display: "grid", gap: 8 }}>
          {ports.map((p: Port) => (
            <li
              key={p.slot}
              style={{
                display: "flex",
                alignItems: "center",
                gap: 10,
                flexWrap: "wrap",
              }}
              aria-label={`${hostname}:${p.hostPort}/${p.proto} — ${p.label}`}
            >
              <CopyChip text={`${hostname}:${p.hostPort}`} />
              <span className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
                {p.proto}/{p.label}
              </span>
              <span className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
                in-plugin port {p.containerPort}
                {p.proto === "udp" && p.containerPort === VOICE_CONTAINER_PORT
                  ? " · we set this in Simple Voice Chat's config on the next start"
                  : ""}
              </span>
              <span className="mono" style={{ fontSize: 12, color: state === "running" ? "var(--good)" : "var(--text-mute)" }}>
                {portState}
              </span>
              <Button
                disabled={pending}
                onClick={() => handleRemove(p.slot)}
              >
                Remove
              </Button>
            </li>
          ))}
        </ul>
      )}

      {removeErr && (
        <p style={{ color: "var(--bad)", margin: "0 0 12px" }} className="mono fs-sm">
          {removeErr}
        </p>
      )}

      {/* Presets */}
      <div className="divlabel" style={{ marginTop: 0 }}>Presets</div>
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap", marginBottom: 16 }}>
        {presets.map((preset) => (
          <Button
            key={preset.label}
            disabled={pending}
            onClick={() => applyPreset(preset)}
          >
            {preset.label}
          </Button>
        ))}
      </div>

      {/* Add port form */}
      <div className="divlabel">Add port</div>
      <div style={{ display: "grid", gap: 10, maxWidth: 420 }}>
        <div style={{ display: "grid", gap: 4 }}>
          <label className="field-label" htmlFor="ep-label">Label</label>
          <input
            id="ep-label"
            className="field"
            type="text"
            value={label}
            onChange={(e) => setLabel(e.target.value)}
            placeholder={metered ? "e.g. Voice" : "e.g. Geyser"}
            maxLength={64}
          />
        </div>
        <div style={{ display: "flex", gap: 10 }}>
          <div style={{ display: "grid", gap: 4, flex: 1 }}>
            <span className="field-label">Protocol</span>
            <button
              type="button"
              className="field"
              style={{ cursor: "pointer", padding: "4px 10px", textAlign: "left" }}
              onClick={() => setProto(p => p === "tcp" ? "udp" : "tcp")}
              aria-label={`Protocol: ${proto.toUpperCase()} (click to toggle)`}
            >
              {proto.toUpperCase()}
            </button>
          </div>
          <div style={{ display: "grid", gap: 4, flex: 1 }}>
            <label className="field-label" htmlFor="ep-port">Container port</label>
            <input
              id="ep-port"
              className="field"
              type="number"
              min={1}
              max={65535}
              value={containerPort}
              onChange={(e) => setContainerPort(e.target.value)}
              placeholder={metered ? "24454" : "19132"}
            />
          </div>
        </div>
        {addErr && (
          <p style={{ color: "var(--bad)", margin: 0 }} className="mono fs-sm">
            {addErr}
          </p>
        )}
        <Button
          disabled={pending || !label.trim() || !containerPort}
          busy={pending}
          busyLabel="Adding…"
          onClick={handleAdd}
          aria-label="Add port"
        >
          Add port
        </Button>
      </div>
    </div>
  );
}
