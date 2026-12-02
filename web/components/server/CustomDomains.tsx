"use client";
import { useState, useTransition } from "react";
import { addServerDomainAction, removeServerDomainAction } from "@/app/actions";
import { Button, CopyChip, useConfirm } from "@/components/ui";
import type { ServerDomain, ServerDomainSetup } from "@/lib/api";

// Machine codes the backend's verifier reports (internal/domainverify), mapped
// to plain English IN ONE PLACE. This is the only place in the panel that may
// turn a code into words — see the honesty-invariant rule this feature was
// built under: say what we actually observed, never "error". An unrecognised
// code (a future verifier addition this build doesn't know about yet) must
// render something non-committal, never a guess and never the raw code.
const ERROR_TEXT: Record<string, string> = {
  not_pointing_at_us: "This domain does not point at us yet.",
  nxdomain: "We could not find this domain in DNS.",
  resolve_timeout: "We could not reach DNS for this domain. We will try again.",
};

function describeError(code: string): string {
  if (!code) return "We could not verify this domain. We will try again.";
  return ERROR_TEXT[code] ?? "We could not verify this domain. We will try again.";
}

function stateLine(d: ServerDomain): string {
  if (d.state === "verified") return "Working: traffic to this domain reaches this server.";
  if (d.state === "failed") return describeError(d.lastError);
  // pending: never checked yet, or checked and not seen pointing at us so
  // far. No duration promised anywhere — we do not control the customer's
  // zone TTL. The check re-runs on its own; this page shows the result when
  // it lands.
  return "Checking: we have not seen this domain point at us yet. We check again automatically.";
}

// Crude heuristic, not a public-suffix-list lookup: a bare two-label name
// (e.g. "clan.com") has no subdomain to hang a CNAME on. Multi-part public
// suffixes (co.uk) are out of scope here — this is a nudge, not a validator;
// the DNS provider gives the definitive answer when the customer tries.
function isApex(domain: string): boolean {
  return domain.split(".").filter(Boolean).length <= 2;
}

// Absolute, not relative ("2 hours ago") — a relative phrasing would itself
// trip the no-duration-language rule this feature is built under. Explicit
// locale + UTC timezone so the rendered string is deterministic regardless
// of the viewer's (or a test's) local settings — no date library needed for
// that. Falls back to the raw value on an unparseable timestamp rather than
// throwing or hiding it.
function formatCheckedAt(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return new Intl.DateTimeFormat("en-US", {
    year: "numeric", month: "short", day: "numeric",
    hour: "2-digit", minute: "2-digit", hour12: false,
    timeZone: "UTC", timeZoneName: "short",
  }).format(d);
}

export function CustomDomains({
  id,
  plan,
  domains,
  setup,
}: {
  id: string;
  plan: string;
  domains: ServerDomain[];
  setup: ServerDomainSetup;
}) {
  const confirm = useConfirm();
  const [pending, start] = useTransition();
  const [domainInput, setDomainInput] = useState("");
  const [addErr, setAddErr] = useState("");
  const [removeErr, setRemoveErr] = useState("");

  // Allowlist, not a blocklist (mirrors ExtraPorts/ADR-0055 and the backend's
  // own gate in AddServerDomain): only flat and metered may claim a domain.
  // Free, and any unrecognised/future plan value, is refused by default
  // rather than admitted because it merely isn't "free".
  if (plan !== "flat" && plan !== "metered") {
    return (
      <div style={{ maxWidth: 480 }}>
        <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
          Custom domains need a paid plan. Switch billing to metered or flat to point your own domain at this server.
        </p>
      </div>
    );
  }

  const hasCname = !!setup.cnameTarget;
  const hasA = !!setup.aRecordIp;
  const noSetup = !hasCname && !hasA;

  function handleAdd() {
    setAddErr("");
    start(async () => {
      const r = await addServerDomainAction(id, domainInput.trim());
      if (r.error) setAddErr(r.error);
      else setDomainInput("");
    });
  }

  async function handleRemove(domain: string) {
    const ok = await confirm({
      tone: "danger",
      title: "Remove domain?",
      body: `${domain} will stop working as an address for this server.`,
      confirmLabel: "Remove domain",
    });
    if (!ok) return;
    setRemoveErr("");
    start(async () => {
      const r = await removeServerDomainAction(id, domain);
      if (r.error) setRemoveErr(r.error);
    });
  }

  return (
    <div style={{ maxWidth: 560 }}>
      <div className="divlabel">Custom domains</div>
      <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginBottom: 16 }}>
        Point your own domain at this server. There is no code to paste: ownership is proved by the
        domain resolving to us. Create one of the records below with your DNS provider; we
        check automatically and this page shows the result when it lands.
      </p>

      {/* Domain list */}
      {domains.length === 0 ? (
        <p className="mono fs-sm" style={{ color: "var(--text-mute)", marginBottom: 16 }}>
          No custom domains yet.
        </p>
      ) : (
        <ul style={{ listStyle: "none", padding: 0, margin: "0 0 16px", display: "grid", gap: 10 }}>
          {domains.map((d) => (
            <li
              key={d.domain}
              style={{ display: "flex", flexDirection: "column", gap: 4 }}
              aria-label={`${d.domain} — ${d.state}`}
            >
              <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                <CopyChip text={d.domain} />
                <span
                  className="mono"
                  style={{ fontSize: 12, color: d.state === "verified" ? "var(--good)" : d.state === "failed" ? "var(--bad)" : "var(--text-mute)" }}
                >
                  {stateLine(d)}
                </span>
                <Button disabled={pending} onClick={() => handleRemove(d.domain)}>
                  Remove
                </Button>
              </div>
              {isApex(d.domain) && (
                <span className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
                  This is a root domain (an apex), and a CNAME can&apos;t be created there. Make sure you used
                  the A record or SRV entry below, not a CNAME.
                </span>
              )}
              {d.lastCheckedAt && (
                <span className="mono fs-2xs" style={{ color: "var(--text-mute)" }}>
                  Last checked: {formatCheckedAt(d.lastCheckedAt)}
                </span>
              )}
            </li>
          ))}
        </ul>
      )}

      {removeErr && (
        <p style={{ color: "var(--bad)", margin: "0 0 12px" }} className="mono fs-sm">
          {removeErr}
        </p>
      )}

      {/* Add domain form */}
      <div className="divlabel">Add a domain</div>
      <div style={{ display: "grid", gap: 10, maxWidth: 420, marginBottom: 20 }}>
        <div style={{ display: "grid", gap: 4 }}>
          <label className="field-label" htmlFor="cd-domain">Domain</label>
          <input
            id="cd-domain"
            className="field"
            type="text"
            value={domainInput}
            onChange={(e) => setDomainInput(e.target.value)}
            placeholder="mc.yourdomain.com"
            maxLength={253}
          />
        </div>
        {addErr && (
          <p style={{ color: "var(--bad)", margin: 0 }} className="mono fs-sm">
            {addErr}
          </p>
        )}
        <Button
          disabled={pending || !domainInput.trim()}
          busy={pending}
          busyLabel="Adding…"
          onClick={handleAdd}
          aria-label="Add domain"
        >
          Add domain
        </Button>
      </div>

      {/* Setup instructions — the exact record to create, straight from the
          same RPC response the verifier itself checks against (Correction A:
          no separate hostname/IP prop — this comes from `setup`, so the
          instruction can never drift from what verification accepts). Either
          value may be "" (unknown node IP, or no public domain configured on
          this control-plane) — that row is omitted entirely, never a
          placeholder or a dash. */}
      <div className="divlabel">How to point a domain at us</div>
      {noSetup ? (
        <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
          Setup details aren&apos;t available for this server right now.
        </p>
      ) : (
        <div style={{ display: "grid", gap: 14 }}>
          {hasCname && (
            <div>
              <div className="mono fs-xs" style={{ color: "var(--text-mute)", marginBottom: 4 }}>
                CNAME: for a subdomain (e.g. mc.yourdomain.com). A CNAME cannot be created at your
                domain&apos;s root (its apex, e.g. yourdomain.com). If your domain has no subdomain, use
                the A record or SRV entry below instead.
              </div>
              <CopyChip text={setup.cnameTarget} />
            </div>
          )}
          {hasA && (
            <div>
              <div className="mono fs-xs" style={{ color: "var(--text-mute)", marginBottom: 4 }}>
                A: for a root domain (its apex, e.g. yourdomain.com).
              </div>
              <CopyChip text={setup.aRecordIp} />
            </div>
          )}
          {hasCname && (
            <div>
              <div className="mono fs-xs" style={{ color: "var(--text-mute)", marginBottom: 4 }}>
                SRV: an alternative to CNAME. Create <code>_minecraft._tcp.&lt;your domain&gt;</code>{" "}
                targeting the value below on port 25565.
              </div>
              <CopyChip text={setup.cnameTarget} />
            </div>
          )}
        </div>
      )}
    </div>
  );
}
