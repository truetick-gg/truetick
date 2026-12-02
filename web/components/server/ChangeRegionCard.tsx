"use client";
import { useEffect, useRef, useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { changeServerRegionAction } from "@/app/actions";
import { Button, SectionCard } from "@/components/ui";
import type { ServerMoveRegion } from "@/lib/api";

// The region control (ADR-0079). Deliberately a two-step: picking a region
// only opens the confirmation below it, because the cost — the server is
// offline for the whole copy, and every player's latency changes — is the
// owner's to accept knowingly, not something a single click should commit to.
//
// No duration and no ping figure appear anywhere in here. We have never
// measured a cross-ocean world copy, and a number we have not measured must
// not be printed (project hard rule 5) — the confirmation says the server is
// unavailable while its world is copied, and stops there. The world size
// below IS measured (it is the server's own move_size_mb, ListServerMoveRegions'
// answer) and is the one number this card is allowed to show; 0 means "not
// measured" on the wire, not "0 MB", so it prints nothing when it is 0.
export function ChangeRegionCard({
  id,
  hostname,
  currentRegion,
  regions,
  sizeMb,
  hasExtraPorts,
  hasCustomDomains,
}: {
  id: string;
  /** The server's real public address. The card used to print the literal
   *  placeholder "<id>.truetick.gg" at an owner who has the actual name right
   *  above this card (whole-branch review, MINOR 3). */
  hostname: string;
  currentRegion: string;
  regions: ServerMoveRegion[];
  sizeMb: number;
  hasExtraPorts: boolean;
  /** Whether this server has custom domains on file. A custom domain may be
   *  pointed at the OWNING NODE's IP via an A record (internal/api/domains.go
   *  hands that IP out as a setup option), and a region change changes the
   *  node and therefore the IP — nothing repoints a record living in the
   *  customer's own DNS. Not a move blocker, which would be a larger product
   *  decision than this branch takes; a named consequence. */
  hasCustomDomains: boolean;
}) {
  const [chosen, setChosen] = useState<ServerMoveRegion | null>(null);
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();
  const router = useRouter();
  const confirmRef = useRef<HTMLButtonElement>(null);

  const currentLabel = regions.find((r) => r.region === currentRegion)?.label ?? currentRegion;

  function pick(r: ServerMoveRegion) {
    setMsg("");
    setChosen(r);
  }

  // Escape closes the panel — same shape as SupportWidget.tsx's own
  // keydown handler: listener only lives while the panel is open, removed
  // the moment it isn't, so a closed panel never swallows the key.
  //
  // Deliberately a no-op while `pending`: the move has already been sent by
  // then, and Escape closing the panel would read as "I cancelled it" when
  // there is no cancelling a request already in flight (ChangeServerRegion
  // returns immediately and runs the copy on a detached context). Doing
  // nothing here mirrors the Cancel button right below, which is `disabled`
  // for the identical reason for the identical window.
  useEffect(() => {
    if (!chosen) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !pending) setChosen(null);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [chosen, pending]);

  // Focus lands on the confirm button the moment the panel appears, so a
  // keyboard user is inside the thing that just opened rather than left back
  // at the top of the page (this panel isn't a browser-focus-trapped native
  // <dialog>, just a role="dialog" region — an explicit initial focus is the
  // one piece of that contract a plain div doesn't get for free).
  useEffect(() => {
    if (chosen) confirmRef.current?.focus();
  }, [chosen]);

  function move() {
    if (!chosen) return;
    const target = chosen;
    start(async () => {
      const res = await changeServerRegionAction(id, target.region);
      setMsg(res.error ?? "");
      if (!res.error) {
        setChosen(null);
        router.refresh();
      }
    });
  }

  return (
    <SectionCard title="Region" sub={`This server runs in ${currentLabel}.`} data-testid="change-region">
      <ul style={{ listStyle: "none", padding: 0, margin: 0, display: "grid", gap: 8 }}>
        {regions.map((r) => (
          <li key={r.region} style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
            <Button disabled={!r.eligible || pending} onClick={() => pick(r)}>
              {r.label}
            </Button>
            {!r.eligible && r.reason && (
              <span role="note" className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
                {r.reason}
              </span>
            )}
          </li>
        ))}
      </ul>

      {chosen && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label={`Move this server to ${chosen.label}`}
          style={{ marginTop: 16, paddingTop: 16, borderTop: "2px solid var(--line)" }}
        >
          <p className="mono fs-sm" style={{ color: "var(--text-dim)", lineHeight: 1.6, margin: 0 }}>
            Moving this server to {chosen.label} copies its world{sizeMb > 0 ? ` (${sizeMb} MB)` : ""} to a machine there.
          </p>
          <ul className="mono fs-sm" style={{ color: "var(--text-dim)", lineHeight: 1.6, display: "grid", gap: 8, margin: "12px 0", paddingLeft: 18 }}>
            <li>The server stays unavailable while its world is copied.</li>
            <li>Player latency changes: the server will physically sit in {chosen.label}.</li>
            {hasExtraPorts && (
              <li>Its extra ports (Bedrock, voice chat) get new numbers on the new machine. Update anything that dials them.</li>
            )}
            <li>Off-site backup coverage depends on the machine it lands on and may change.</li>
            <li>
              Its address <code>{hostname}</code> does not change. An older region-shaped alias keeps working but stops
              reflecting the region.
            </li>
            {hasCustomDomains && (
              <li>
                A custom domain pointed at an <strong>A record</strong> will need re-pointing: that record holds the IP of the
                machine this server runs on, and it lands on a different one. A domain set up with the CNAME target is unaffected.
              </li>
            )}
          </ul>
          <div style={{ display: "flex", gap: 10 }}>
            <Button ref={confirmRef} variant="primary" disabled={pending} busy={pending} busyLabel="Moving…" onClick={move}>
              Move to {chosen.label}
            </Button>
            <Button variant="ghost" disabled={pending} onClick={() => setChosen(null)}>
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
