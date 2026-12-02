"use client";
import { useEffect, useRef, useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { checkServerNameAction, renameServerAction } from "@/app/actions";
import { Button, SectionCard } from "@/components/ui";
import { formatDay, isValidServerName, nameSuffix } from "@/lib/serverName";

// Rename (ADR-0083). Every date on this card comes from the API — the hold
// and cooldown durations live in internal/api/rename.go and nowhere here, so
// a changed policy can never leave this copy lying (honesty invariant).
//
// "Old addresses" moved OUT of this card (fix round 1, M10): it is visible to
// every member who can see the server, not only the ones this card is gated
// to (renameAvailable) — see ServerSettings.tsx, right under PaneHead.
const REASON: Record<string, string> = {
  invalid: "Use 1–63 lower-case letters, digits and hyphens, not starting or ending with a hyphen.",
  reserved: "That name is reserved. Pick another.",
  taken: "That name is taken.",
  held: "That name is reserved for another server for now.",
  // M8: the field is for a NEW name — the server's own current name is never
  // a valid answer to type into it, and checkServerNameAction short-circuits
  // on it client-side (matched here so the message is instant, not a 400ms
  // round trip).
  same: "That's already this server's name.",
  unknown: "Couldn't check that name. Try again.",
};

export function RenameServerCard({
  id,
  hostname,
  state,
  inNetwork,
  nextRenameAt,
  cooldownApplies,
  renameHoldUntil,
  renameNextIfNow,
  sftpEnabled,
  customDomains,
  renaming = false,
}: {
  id: string;
  hostname: string;
  /** The server's lifecycle state (fix round 1, I3) — RenameServer refuses
   *  anything but "hibernated" (internal/api/rename.go), and the card must
   *  name that exact reason rather than only covering "running". */
  state: string;
  inNetwork: boolean;
  nextRenameAt: string;
  /** Whether the rename cooldown (server.nextRenameAt) applies to THIS
   *  caller (fix round 1, I2). The API computes next_rename_at unconditionally
   *  from renamed_at — it exempts platform admins only inside RenameServer's
   *  own gate (canOwnerRename's !admin check), not in the field itself — so
   *  the panel must apply the SAME exemption before showing or enforcing it.
   *  Wired from page.tsx's own "is this session a platform admin" notion
   *  (session.role === "admin"), never re-derived here. */
  cooldownApplies: boolean;
  renameHoldUntil: string;
  renameNextIfNow: string;
  sftpEnabled: boolean;
  customDomains: string[];
  /** server.renaming (ADR-0083): a rename is in progress or held — the
   *  server is offline until it finishes. No duration is shown: a held
   *  rename settles itself in the background and there is no measured ETA
   *  to print (honesty invariant). Takes priority over every other block
   *  reason below — a server mid-rename is not simultaneously "running". */
  renaming?: boolean;
}) {
  const [name, setName] = useState("");
  const [check, setCheck] = useState<{ available: boolean; reason: string } | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();
  const router = useRouter();
  const confirmRef = useRef<HTMLButtonElement>(null);
  const suffix = nameSuffix(hostname);
  const cooling = cooldownApplies && nextRenameAt !== "" && new Date(nextRenameAt).getTime() > Date.now();
  // I3: every state RenameServer itself refuses, named specifically — mirrors
  // internal/api/rename.go's `srv.State != "hibernated"` switch in order
  // (state, then network, then cooldown).
  const blocked = renaming
    ? "A rename is in progress. The server is offline until it finishes."
    : state !== "hibernated"
      ? state === "installing"
        ? "Wait for the install to finish, then rename."
        : state === "install_failed"
          ? "Fix or reinstall the server before renaming it."
          : "Stop the server to rename it."
      : inNetwork
        ? "Servers in a network can't be renamed yet."
        : cooling
          ? `Next rename available ${formatDay(nextRenameAt)}.`
          : "";

  useEffect(() => {
    setCheck(null);
    const n = name.trim();
    if (!n) return;
    if (!isValidServerName(n)) {
      setCheck({ available: false, reason: "invalid" });
      return;
    }
    // M8: instant, client-side — never round-trips to ask about the server's
    // own current name.
    if (n === id) {
      setCheck({ available: false, reason: "same" });
      return;
    }
    // M6: ignore a stale in-flight answer — a fast second keystroke must not
    // let an earlier, slower response overwrite the newer one's result.
    let live = true;
    const t = setTimeout(async () => {
      const r = await checkServerNameAction(id, n);
      if (live) setCheck(r);
    }, 400);
    return () => {
      live = false;
      clearTimeout(t);
    };
  }, [id, name]);

  useEffect(() => {
    if (!confirming) return;
    confirmRef.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !pending) setConfirming(false);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [confirming, pending]);

  const newName = name.trim();
  const canAsk = !blocked && newName !== "" && isValidServerName(newName) && check?.available !== false;

  function rename() {
    start(async () => {
      const res = await renameServerAction(id, newName);
      if (res.error) {
        setMsg(res.error);
        return;
      }
      setConfirming(false);
      router.push(`/dashboard/servers/${res.newId}`);
    });
  }

  return (
    <SectionCard title="Server name" sub={hostname} data-testid="rename-server">
      <div style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
        <label className="mono" style={{ display: "flex", gap: 6, alignItems: "center" }}>
          <input
            aria-label="New name"
            className="mono"
            value={name}
            // M7: also disabled while the confirmation is open — the name is
            // committed to the dialog by then, editing it under the dialog
            // would desync what the dialog describes from what Rename sends.
            disabled={!!blocked || pending || confirming}
            onChange={(e) => {
              setMsg("");
              setName(e.target.value.toLowerCase());
            }}
            placeholder="new-name"
          />
          <span style={{ color: "var(--text-mute)" }}>{suffix}</span>
        </label>
        <Button disabled={!canAsk || pending} onClick={() => setConfirming(true)}>
          Rename
        </Button>
      </div>
      {blocked && (
        <p role="note" className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 8 }}>
          {blocked}
        </p>
      )}
      {!blocked && check && !check.available && (
        <p role="note" className="mono fs-xs" style={{ color: "var(--bad)", marginTop: 8 }}>
          {REASON[check.reason] ?? REASON.unknown}
        </p>
      )}

      {confirming && (
        <div role="dialog" aria-modal="true" aria-label={`Rename to ${newName}`} style={{ marginTop: 16, paddingTop: 16, borderTop: "2px solid var(--line)" }}>
          <p className="mono fs-sm" style={{ color: "var(--text-dim)", margin: 0 }}>
            Rename {id} → {newName}?
          </p>
          <ul className="mono fs-sm" style={{ color: "var(--text-dim)", lineHeight: 1.6, display: "grid", gap: 8, margin: "12px 0", paddingLeft: 18 }}>
            <li>
              Players connect at <code>{newName}{suffix}</code>
            </li>
            <li>
              {hostname} keeps working until {formatDay(renameHoldUntil)}, then it's released
            </li>
            <li>Your panel link changes (the old one redirects until {formatDay(renameHoldUntil)})</li>
            <li>The API, CLI and MCP use the new name from now on. Requests by the old name stop working.</li>
            {sftpEnabled && <li>SFTP login changes to &quot;{newName}&quot;</li>}
            {customDomains.map((d) => (
              <li key={d}>
                If {d} points at {hostname} by CNAME or SRV, point it at {newName}
                {suffix}.
              </li>
            ))}
            <li>Ports, worlds, plugins, backups and billing don&apos;t change</li>
          </ul>
          {/* I2: only printed when the cooldown actually applies to this
              caller — a platform admin is exempt (RenameServer's own gate),
              so telling them "you can rename again on <date>" would state a
              rule that doesn't bind them. */}
          {cooldownApplies && (
            <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
              You can rename again after {formatDay(renameNextIfNow)}.
            </p>
          )}
          <div style={{ display: "flex", gap: 10 }}>
            <Button ref={confirmRef} variant="primary" disabled={pending} busy={pending} busyLabel="Renaming…" onClick={rename}>
              Rename to {newName}
            </Button>
            <Button variant="ghost" disabled={pending} onClick={() => setConfirming(false)}>
              Cancel
            </Button>
          </div>
        </div>
      )}

      {msg && (
        <p role="alert" className="mono fs-sm" style={{ color: "var(--bad)", marginTop: 12 }}>
          {msg}
        </p>
      )}
    </SectionCard>
  );
}
