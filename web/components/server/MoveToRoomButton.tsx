"use client";
import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { moveToNodeWithRoomAction } from "@/app/actions";
import { Button } from "@/components/ui";

// The control ServerBar renders when the API's live answer
// (server.canMoveToNodeWithRoom) says a rescue move is available right now
// (ADR-0073). A separate "use client" leaf, not inlined into ServerBar
// itself, for the same reason ServerControls/DeleteButton are separate from
// the mostly-server-rendered bar/page around them: this is the one piece
// that needs a click handler and the server action it calls.
//
// Deliberately no optimistic "moving" state here: MoveServerToNodeWithRoom
// returns as soon as the move is accepted and runs the pipeline in the
// background, so the `moving` field on ITS OWN response is timing-dependent
// (the goroutine may not have taken servermove.Inflight's latch yet —
// internal/api/ownermove.go). router.refresh() just asks the page to
// re-fetch; the moving state ServerBar shows afterward comes from that
// SUBSEQUENT read of the server, the same way Start/Stop/Restart above
// already let LivePoller/router.refresh() catch up to a transitional state
// instead of guessing one from the click.
export function MoveToRoomButton({ id }: { id: string }) {
  const [pending, start] = useTransition();
  const [msg, setMsg] = useState("");
  const router = useRouter();

  return (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
      <Button
        size="md"
        disabled={pending}
        busy={pending}
        busyLabel="Moving…"
        onClick={() =>
          start(async () => {
            const r = await moveToNodeWithRoomAction(id);
            setMsg(r.error ?? "");
            if (!r.error) router.refresh();
          })
        }
      >
        Move to a machine with room
      </Button>
      {msg && (
        <span role="alert" className="mono fs-sm" style={{ color: "var(--bad)"}}>
          {msg}
        </span>
      )}
    </span>
  );
}
