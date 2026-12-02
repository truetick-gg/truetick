import type { ReactNode } from "react";
import Link from "next/link";
import { CopyChip, StatusChip, GrassCube } from "@/components/ui";
import { MoveToRoomButton } from "./MoveToRoomButton";
import { ReadyChime } from "@/components/ReadyChime";
import { startHintAction as hintActionFor } from "@/lib/startHint";

// One row carrying everything that identifies this server: cube, name, state,
// the address a player dials, and the primary controls. It replaces .srv-top +
// ConnectBar, which between them printed the hostname three times and the status
// chip once more than anyone needs (ADR-0072 — measured on prod 2026-08-28: the
// two blocks cost 173px before a single metric was on screen).
//
// Secondary actions (Switch plan, Delete server) sit behind a <details> menu
// rather than as peers of Stop/Restart. Delete in particular was a red button on
// the first screen of every visit while ALSO being the primary action of
// Settings -> Danger; one destructive control deserves one place to reach for it,
// and the one with a confirm dialog around it is the one that stays.
//
// <details> and not a React-state popover on purpose: this renders inside a
// server component, the menu has to work before hydration, and Escape / click-
// outside / focus handling we would otherwise write by hand is the browser's.
//
// The port is part of the string a player pastes, so it is part of what the copy
// chip hands over — the old bar showed "port 25565" as a separate muted word and
// copied a hostname without it.
export function ServerBar({
  id, displayName, hostname, state, baked, startError, serverType, transitional,
  costLine, controls, overflow, bedrockEnabled, bedrockPort, startHint = "",
  moving = false, moveSizeMb, moveOffer, renaming = false, notice,
}: {
  id: string;
  displayName: string;
  hostname: string;
  state: string;
  baked: boolean;
  startError?: string;
  serverType?: string;
  transitional: boolean;
  /** "" when there is nothing true to say about cost in this state. */
  costLine: string;
  controls: ReactNode;
  overflow: ReactNode;
  bedrockEnabled: boolean;
  bedrockPort: number | null;
  /** Why Start is refused, when it is. Rendered as a row of its own rather than
   *  inside the action cluster: at ~50 characters it used to wrap the whole bar
   *  onto a second line and push Stop/Restart out of alignment (QA on DEV).
   *  Empty string = nothing is blocked, or the blocked state isn't the one the
   *  visible control is about (a server mid-`starting` is not "at capacity"). */
  startHint?: string;
  /** A servermove.Inflight move is running for this server (ADR-0073) — it is
   *  offline and the control-plane operations in cluster.Router's
   *  refuseIfMoving are refused (SFTP is not: it bypasses the control plane).
   *  Replaces the power controls AND the overflow menu with a moving line,
   *  rather than merely adding a hint next to buttons that no longer work. */
  moving?: boolean;
  /** Live-measured size (MB) of the move currently in flight. 0/undefined =
   *  not measured — the moving line omits the number entirely, never "0 MB". */
  moveSizeMb?: number;
  /** The API's LIVE answer (server.canMoveToNodeWithRoom) that a rescue move
   *  is available right now — undefined when it is not. This is NOT re-derived
   *  here or by the caller from any other field: it is the control plane's own
   *  admission answer for this server's node, computed with the paid/free core
   *  split that the panel's fits() cannot see (capacityToPB does not put those
   *  numbers on the wire). Rendering the control off the panel's own estimate
   *  instead is the mismatch that let a paying customer press an enabled Start
   *  and get a 429 (larchsmp2, 2026-08-28) — see page.tsx's moveOffer
   *  derivation and lib/capacity.ts's startSlotFree. */
  moveOffer?: { sizeMb: number };
  /** A rename is in progress or held (ADR-0083) — server.renaming. It holds
   *  this id on the SAME shared latch a move does, so it is offline and
   *  every write is refused the same way; the power controls AND the
   *  overflow menu are replaced with a renaming line, same as `moving`
   *  above. moving and renaming never both read true. No duration is shown:
   *  a held rename settles itself in the background with no measured ETA
   *  to print (honesty invariant). */
  renaming?: boolean;
  /** Shown as a full-width first row inside the sticky bar — the stale-data
   *  notice (lib/serverViewCache.ts) must stay visible while the user is
   *  scrolled into their work. */
  notice?: ReactNode;
}) {
  return (
    <div className="srv-bar">
      {notice ? <div className="sb-notice">{notice}</div> : null}
      <span className="sb-cube"><GrassCube size={22} /></span>
      <h1 className="sb-name">{displayName}</h1>
      <span className={transitional ? "status-pulse" : ""}>
        <StatusChip state={state} baked={baked} startError={startError} serverType={serverType} />
      </span>
      {/* Renders nothing: chimes/retitles the tab when a start it watched lands.
          Lives here because this bar is on the page in every state. */}
      <ReadyChime state={state} name={displayName} />
      {/* Addresses are ONE group, so a crossplay server's second chip wraps with
          the first instead of shoving the action cluster onto its own line — the
          same defect the refusal hint had. CopyChip prints the address itself;
          a separate label beside it printed "host:port" twice (QA on DEV).
          The Java chip is only labelled when there is a second kind to tell it
          apart from: on the 39-in-53 servers without crossplay, "JAVA" over the
          one address on the page is a word that distinguishes nothing. */}
      <span className="sb-addrs">
        <span className="sb-addr">
          {bedrockEnabled && bedrockPort != null && <span className="sb-kind">Java</span>}
          <CopyChip text={`${hostname}:25565`} />
        </span>
        {/* Same hostname, a different (UDP) port — exactly as ConnectBar had it. */}
        {bedrockEnabled && bedrockPort != null && (
          <span className="sb-addr">
            <span className="sb-kind">Bedrock</span>
            <CopyChip text={`${hostname}:${bedrockPort}`} />
          </span>
        )}
      </span>
      {costLine ? <span className="sb-cost">{costLine}</span> : null}
      <span className="sb-acts">
        {/* While a move or a rename is in flight the server is offline and
            every write to it is refused — Start/Stop/Restart would just 400.
            The moving/renaming line below replaces them rather than sitting
            next to a cluster of buttons that no longer do anything. */}
        {moving || renaming ? null : controls}
        {/* The overflow goes with them, symmetrically (whole-branch review,
            IMPORTANT 5). It carries DeleteButton, and a delete mid-move
            destroys the source directory the pipeline is still copying FROM —
            servermove.Move takes no server lock. The control-plane refuses it
            now (cluster.Router.Deprovision joined refuseIfMoving), but the
            line right below this row tells the customer their server "is
            offline until this finishes", which is exactly the moment someone
            frustrated reaches for Delete; a button whose only possible outcome
            is an error message is not one worth showing. It comes back by
            itself the moment `moving`/`renaming` goes false. Same reasoning
            covers renaming: RenamePath/file mutations are refused the same
            way while the rename holds the id. */}
        {moving || renaming ? null : (
          <details className="sb-more">
            <summary aria-label="More server actions">⋯</summary>
            <div className="sb-menu">{overflow}</div>
          </details>
        )}
      </span>
      {moving ? (
        <p className="sb-hint">
          Moving your server to another machine{moveSizeMb ? ` (${moveSizeMb} MB)` : ""}. It is offline until this finishes.
        </p>
      ) : renaming ? (
        <p className="sb-hint">Renaming your server. It is offline until this finishes.</p>
      ) : moveOffer ? (
        <p className="sb-hint">
          This machine is full, but your region has room on another one. Moving takes your server
          offline for about the time it takes to copy its files{moveOffer.sizeMb ? ` (${moveOffer.sizeMb} MB)` : ""}.{" "}
          <MoveToRoomButton id={id} />
        </p>
      ) : startHint ? (
        <p className="sb-hint">
          {startHint}
          {hintActionFor(startHint) ? (
            <>
              {" "}
              <Link href={hintActionFor(startHint)!.href} className="sb-hint-link">{hintActionFor(startHint)!.label} <span aria-hidden="true">→</span></Link>
            </>
          ) : null}
        </p>
      ) : null}
    </div>
  );
}
