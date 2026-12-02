"use client";
import { useState, useTransition } from "react";
import { approveAppDeviceAction, denyAppDeviceAction } from "@/app/actions";
import { Button, SectionCard } from "@/components/ui";
import type { DeviceGrant } from "@/lib/api";

// Every bullet this screen can show maps to an RPC the resulting app token can
// actually call (WhoAmI + ListMyServers — internal/api's tta_ token
// allowlist, ADR-0084). An unknown scope prints its raw string rather than
// being silently hidden: honesty-invariant forbids understating what a token
// can do just as much as overstating it.
//
// Fix round 1 item 3: the servers:list line understated what ListMyServers
// actually returns — not just status and a join address, but software (type),
// version, region, live player count and the caller's role on the server.
// Widened to name all of it. (The owning account's name was dropped from
// MyServer in the final review — it was the owner's signup email — so the
// copy no longer promises it.)
const SCOPE_TEXT: Record<string, string> = {
  "servers:list": "See the servers you own or were invited to (their status, software and version, region, players online and your role) and how to join them",
};

export function AppConsentPanel({ code, grant, email }: {
  code: string;
  grant: DeviceGrant;
  email: string;
}) {
  const [error, setError] = useState("");
  const [outcome, setOutcome] = useState<"allowed" | "denied" | null>(null);
  const [pending, start] = useTransition();

  function allow() {
    setError("");
    start(async () => {
      const r = await approveAppDeviceAction(code);
      if (r.error) setError(r.error);
      else setOutcome("allowed");
    });
  }
  function deny() {
    setError("");
    start(async () => {
      const r = await denyAppDeviceAction(code);
      if (r.error) setError(r.error);
      else setOutcome("denied");
    });
  }

  if (outcome === "allowed") {
    return (
      // Same card as the form it replaces; the grass glow is the success cue
      // the old hand-drawn green border carried (matches CliAuthPanel).
      <SectionCard className="card-glow" style={{ maxWidth: 480 }}>
        <p className="mono fs-sm"
          style={{ color: "var(--grass)", marginBottom: 8, textTransform: "uppercase", letterSpacing: "0.05em" }}>
          Signed in
        </p>
        <p className="mono fs-sm" style={{ color: "var(--text-dim)" }}>
          You&apos;re signed in. Return to {grant.clientName}.
        </p>
      </SectionCard>
    );
  }
  if (outcome === "denied") {
    return (
      <SectionCard style={{ maxWidth: 480 }}>
        <p className="mono fs-sm" style={{ color: "var(--text-dim)" }}>
          Access denied. You can close this tab.
        </p>
      </SectionCard>
    );
  }

  return (
    <SectionCard style={{ maxWidth: 480 }}>
      <h1 className="section-title" style={{ margin: "0 0 8px", fontSize: 22 }}>
        Sign in to {grant.clientName}
      </h1>
      <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginBottom: 4 }}>
        Signed in as {email}
      </p>
      {/^https?:\/\//i.test(grant.homepageUrl) ? (
        <p className="mono fs-xs" style={{ marginBottom: 16 }}>
          {/* homepageUrl is developer-supplied app-registration data (Tasks 1-5),
              not something this session typed — an http(s)-only scheme check
              before it ever reaches an href keeps a "javascript:" homepage
              from a malicious client registration from executing on click. */}
          <a href={grant.homepageUrl} target="_blank" rel="noopener noreferrer" style={{ color: "var(--grass-bright)" }}>
            {grant.homepageUrl}
          </a>
        </p>
      ) : null}

      <p className="mono fs-sm" style={{ color: "var(--text)", marginTop: 20, marginBottom: 8 }}>
        {grant.clientName} will be able to:
      </p>
      <ul className="mono fs-sm" style={{ color: "var(--text-dim)", margin: "0 0 12px", paddingLeft: 20 }}>
        {/* WhoAmI is reachable by every app token regardless of granted
            scopes (internal/api's tta_ allowlist, ADR-0084) — always naming
            this, independent of `scopes`, is what keeps the list from
            understating what the token can read (honesty-invariant). */}
        <li>See your email address</li>
        {grant.scopes.map((sc) => (
          <li key={sc}>{SCOPE_TEXT[sc] ?? sc}</li>
        ))}
      </ul>
      <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginBottom: 20 }}>
        It will not be able to start, stop, change or delete servers, or see billing.
      </p>

      <div style={{ marginBottom: 20 }}>
        <div
          className="mono"
          style={{
            fontSize: 18, fontWeight: 700, letterSpacing: "0.06em", color: "var(--text)",
            background: "var(--well)", border: "2px solid var(--line-soft)", padding: "12px 16px", display: "inline-block",
          }}
        >
          Code: {code}
        </div>
        <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 8 }}>
          Make sure this matches the code shown in {grant.clientName}.
        </p>
        {/* RFC 8628 §5.4: a client_id is public, so anyone can start a flow
            under a real app's name and send the victim the code. Only the
            user knows whether they started this — say so plainly. */}
        <p className="mono fs-xs" style={{ color: "var(--text)", marginTop: 8 }}>
          Only continue if you started signing in to {grant.clientName} yourself just now.
        </p>
      </div>

      {error && (
        <p role="alert" className="mono fs-xs" style={{ color: "var(--bad)", marginBottom: 12 }}>
          {error}
        </p>
      )}

      <div style={{ display: "flex", gap: 12 }}>
        <Button type="button" variant="primary" disabled={pending} busy={pending} busyLabel="Signing in…" onClick={allow}>
          Allow
        </Button>
        <Button type="button" variant="ghost" disabled={pending} onClick={deny}>
          Deny
        </Button>
      </div>

      <p className="mono fs-2xs" style={{ color: "var(--text-mute)", marginTop: 20 }}>
        You can revoke access any time in Profile → Integrations → Connected apps.
      </p>
    </SectionCard>
  );
}
