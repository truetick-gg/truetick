"use client";
import { useState, useTransition } from "react";
import { revokeInviteAction } from "@/app/actions";
import type { Invite } from "@/lib/api";

type ServerOption = { id: string; hostname: string };

export function InviteRow({ invite, servers }: { invite: Invite; servers: ServerOption[] }) {
  const [msg, setMsg] = useState("");
  const [isError, setIsError] = useState(false);
  const [pending, start] = useTransition();

  function handleRevoke() {
    setMsg("");
    setIsError(false);
    start(async () => {
      const r = await revokeInviteAction(invite.token);
      if (r.error) {
        setIsError(true);
        setMsg(r.error);
      }
      // Row disappears on success via page revalidation.
    });
  }

  const isLimited = invite.role === "limited";
  // Same honesty rule as MemberRow: name only what the API returned AND we
  // can match against the account's own server list.
  const names = isLimited
    ? invite.serverIds
        .map((id) => servers.find((s) => s.id === id)?.hostname)
        .filter((h): h is string => Boolean(h))
    : [];
  const accessSummary = !isLimited ? "All servers" : names.length > 0 ? names.join(", ") : "No servers yet";

  return (
    <tr style={{ borderTop: "2px solid var(--line)" }}>
      <td style={{ padding: "10px 8px 10px 0" }}>
        <span style={{ color: "var(--text-dim)" }}>{invite.email}</span>
      </td>
      <td style={{ padding: "10px 8px" }}>
        <span className="mono" style={{ fontSize: 13, color: invite.role === "owner" ? "var(--grass-bright)" : "var(--text-dim)" }}>
          {invite.role}
        </span>
      </td>
      <td style={{ padding: "10px 8px" }}>
        <span className="mono fs-sm" style={{ color: "var(--text-dim)" }}>{accessSummary}</span>
      </td>
      <td style={{ padding: "10px 8px", whiteSpace: "nowrap" }}>
        <span style={{ display: "inline-flex", gap: 6, alignItems: "center" }}>
          <button className="btn btn-sm btn-danger"
            disabled={pending}
            onClick={handleRevoke}>
            {pending ? "Revoking…" : "Revoke"}
          </button>
          {msg && (
            <span role="alert" style={{ fontSize: 12, color: isError ? "var(--bad)" : "var(--grass-bright)" }}>
              {msg}
            </span>
          )}
        </span>
      </td>
    </tr>
  );
}
