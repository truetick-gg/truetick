"use client";
import { useState, useTransition } from "react";
import { setBedrockCrossplayAction } from "@/app/actions";
import { Button, CopyChip, useConfirm } from "@/components/ui";

// Bedrock crossplay one-click (flat-only). "enabled" comes straight from the
// server's bedrockCrossplay API flag (servers.bedrock_crossplay —
// internal/api/bedrock_rpc.go), passed in already resolved by the parent
// server component. No local "is it on" state here beyond the optimistic
// pending/error UI.
export function BedrockCrossplay({
  serverId,
  plan,
  enabled,
  bedrockHost,
  bedrockPort,
  pendingRestart,
}: {
  serverId: string;
  plan: string;
  enabled: boolean;
  bedrockHost: string;
  bedrockPort: number | null;
  pendingRestart: boolean;
}) {
  const confirm = useConfirm();
  const [pending, start] = useTransition();
  const [err, setErr] = useState("");

  if (plan !== "flat") {
    return (
      <div style={{ maxWidth: 480 }}>
        <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
          Crossplay requires the flat plan, because Bedrock joins can&apos;t wake a sleeping server.{" "}
          <a href="#plan-switch" className="mono" style={{ color: "var(--grass-bright)" }}>
            Switch to the flat plan
          </a>{" "}
          to enable Bedrock crossplay.
        </p>
      </div>
    );
  }

  function handleEnable() {
    setErr("");
    start(async () => {
      const r = await setBedrockCrossplayAction(serverId, true);
      if (r.error) setErr(r.error);
    });
  }

  async function handleDisable() {
    const ok = await confirm({
      tone: "danger",
      title: "Disable Bedrock crossplay?",
      body: "Geyser and Floodgate will be removed and the Bedrock port closed.",
      confirmLabel: "Disable",
    });
    if (!ok) return;
    setErr("");
    start(async () => {
      const r = await setBedrockCrossplayAction(serverId, false);
      if (r.error) setErr(r.error);
    });
  }

  return (
    <div style={{ maxWidth: 480 }}>
      <div className="divlabel">Bedrock crossplay</div>

      {enabled ? (
        <div style={{ display: "grid", gap: 12 }}>
          <p className="mono fs-sm" style={{ color: "var(--good)" }}>
            ✅ Enabled: Geyser + Floodgate installed
          </p>
          {bedrockPort != null && (
            <div>
              <label className="field-label">Bedrock address</label>
              <CopyChip text={`${bedrockHost}:${bedrockPort}`} />
            </div>
          )}
          {pendingRestart && (
            <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
              Restart to apply.
            </p>
          )}
          {err && (
            <p style={{ color: "var(--bad)", margin: 0 }} className="mono fs-sm">
              {err}
            </p>
          )}
          <Button disabled={pending} busy={pending} busyLabel="Disabling…" onClick={handleDisable}>
            Disable
          </Button>
        </div>
      ) : (
        <div style={{ display: "grid", gap: 12 }}>
          <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
            Let friends on phones and consoles join via Bedrock.
          </p>
          {err && (
            <p style={{ color: "var(--bad)", margin: 0 }} className="mono fs-sm">
              {err}
            </p>
          )}
          <Button
            disabled={pending}
            busy={pending}
            busyLabel="Enabling…"
            onClick={handleEnable}
            aria-label="Enable Bedrock crossplay"
          >
            Enable Bedrock crossplay
          </Button>
        </div>
      )}
    </div>
  );
}
