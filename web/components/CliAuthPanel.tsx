"use client";
import { useState, useTransition } from "react";
import { approveDeviceCodeAction } from "@/app/actions";
import { Button, SectionCard } from "@/components/ui";

export function CliAuthPanel({
  code: initialCode,
}: {
  code?: string;
}) {
  const [manualCode, setManualCode] = useState("");
  const [error, setError] = useState("");
  const [done, setDone] = useState(false);
  const [pending, start] = useTransition();

  // Use the URL-supplied code if present; otherwise use the manual input.
  const effectiveCode = initialCode ?? manualCode;

  function submit(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    start(async () => {
      const r = await approveDeviceCodeAction(effectiveCode);
      if (r.error) {
        setError(r.error);
      } else {
        setDone(true);
      }
    });
  }

  if (done) {
    return (
      // Same card as the form it replaces; the grass glow is the success cue
      // the old hand-drawn green border carried.
      <SectionCard className="card-glow" style={{ maxWidth: 480 }}>
        <p className="mono fs-sm"
          style={{
            color: "var(--grass)",
            marginBottom: 8,
            textTransform: "uppercase",
            letterSpacing: "0.05em",
          }}>
          Device authorized
        </p>
        <p className="mono fs-sm" style={{ color: "var(--text-dim)" }}>
          Your terminal is now connected. Return to your terminal to continue.
        </p>
      </SectionCard>
    );
  }

  return (
    <SectionCard style={{ maxWidth: 480 }}>
      <form onSubmit={submit}>
        {initialCode ? (
          // Code supplied via URL: display it prominently, no input needed.
          <div style={{ marginBottom: 20 }}>
            <p className="mono fs-xs"
              style={{
                color: "var(--text-mute)",
                textTransform: "uppercase",
                letterSpacing: "0.05em",
                marginBottom: 6,
              }}>
              Authorization code
            </p>
            <div
              className="mono"
              style={{
                fontSize: 22,
                fontWeight: 700,
                letterSpacing: "0.12em",
                color: "var(--text)",
                background: "var(--well)",
                border: "2px solid var(--line-soft)",
                padding: "12px 16px",
                display: "inline-block",
              }}
            >
              {initialCode}
            </div>
            <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 8 }}>
              Make sure this matches the code shown in your terminal.
            </p>
          </div>
        ) : (
          // No code in URL: prompt user to enter it manually.
          <div style={{ marginBottom: 20 }}>
            <label
              htmlFor="cli-auth-code" className="mono fs-xs"
              style={{
                display: "block",
                color: "var(--text-mute)",
                marginBottom: 4,
                textTransform: "uppercase",
                letterSpacing: "0.05em",
              }}>
              Enter the code shown in your terminal
            </label>
            <input
              id="cli-auth-code"
              className="field field--block"
              value={manualCode}
              onChange={(e) => setManualCode(e.target.value)}
              placeholder="e.g. ABCD-1234"
              disabled={pending}
              required
              aria-label="Authorization code"
              style={{ maxWidth: 240 }}
            />
          </div>
        )}

        {error && (
          <p
            role="alert" className="mono fs-xs"
            style={{ color: "var(--bad)", marginBottom: 12 }}>
            {error}
          </p>
        )}

        <Button
          type="submit"
          variant="primary"
          disabled={pending || (!initialCode && !manualCode.trim())}
          busy={pending}
          busyLabel="Authorizing…"
        >
          Authorize this device
        </Button>
      </form>
    </SectionCard>
  );
}
