"use client";
import { useEffect, useState, useTransition } from "react";
import { removeMemberAction, setMemberRoleAction, setMemberServersAction } from "@/app/actions";
import type { Member } from "@/lib/api";
import { useConfirm } from "@/components/ui";
import { IconAlert } from "@/components/icons";

type ServerOption = { id: string; hostname: string };

interface MemberRowProps {
  member: Member;
  isSelf: boolean;
  /** True when this member is the only owner left — hide role toggle + remove to protect the account. */
  isLastOwner: boolean;
  /** The account's own servers (from listServers), for naming a "limited" member's scope and driving the checkbox editor. */
  servers: ServerOption[];
}

// Honesty (project hard rule): a server name shown here always comes from
// `servers` (the account's own list, fetched server-side) keyed by an id the
// API itself returned in member.serverIds. An id with no match — e.g. a
// server deleted after the scope was granted — is dropped rather than shown
// as a blank or fabricated name.
function accessNames(member: Member, servers: ServerOption[]): string[] {
  const byId = new Map(servers.map((s) => [s.id, s.hostname]));
  return member.serverIds.map((id) => byId.get(id)).filter((h): h is string => Boolean(h));
}

export function MemberRow({ member, isSelf, isLastOwner, servers }: MemberRowProps) {
  const [msg, setMsg] = useState("");
  const [isError, setIsError] = useState(false);
  const [removePending, startRemove] = useTransition();
  const [rolePending, startRole] = useTransition();
  const [accessMsg, setAccessMsg] = useState("");
  const [accessError, setAccessError] = useState(false);
  const [accessPending, startAccess] = useTransition();
  const [editingAccess, setEditingAccess] = useState(false);
  const [picked, setPicked] = useState<string[]>(member.serverIds);
  const pending = removePending || rolePending;
  const confirm = useConfirm();

  const isLimited = member.role === "limited";
  const names = accessNames(member, servers);
  // owner/member reach every server by construction (no scope row exists for
  // them) — "All servers" states that plainly rather than printing an empty
  // scope list that would read as "reaches nothing".
  const accessSummary = !isLimited ? "All servers" : names.length > 0 ? names.join(", ") : "No servers yet";

  // Server state wins over an in-flight local edit. member.serverIds is a
  // fresh array literal on every render (page.tsx re-fetches on every
  // revalidatePath), so compare by VALUE, not identity, or this would fire
  // on every unrelated re-render and stomp whatever the owner is mid-picking.
  // When it fires for a real change — another owner or another browser tab
  // saved a different scope while this editor sat open — reload `picked`
  // from the fresh value instead of keeping the stale selection: "Save
  // access" must never silently revert someone else's access change. Losing
  // an unsaved, in-progress pick here is the correct trade-off for an
  // access-control list — the owner sees the true current scope and picks
  // again, rather than unknowingly undoing it.
  const serverIdsKey = member.serverIds.slice().sort().join(",");
  useEffect(() => {
    setPicked(member.serverIds);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [serverIdsKey]);

  async function handleRemove() {
    const ok = await confirm({
      tone: "danger",
      icon: <IconAlert size={16} />,
      title: `Remove ${member.email}?`,
      body: "This removes them from the account. They will lose access to all servers.",
      confirmLabel: "Remove",
    });
    if (!ok) return;
    setMsg("");
    setIsError(false);
    startRemove(async () => {
      const r = await removeMemberAction(member.userId);
      if (r.error) {
        setIsError(true);
        setMsg(r.error);
      }
      // On success the page will revalidate (server action calls revalidatePath);
      // the row disappears from the table automatically.
    });
  }

  function handleRoleChange(nextRole: string) {
    setMsg("");
    setIsError(false);
    startRole(async () => {
      const r = await setMemberRoleAction(member.userId, nextRole);
      if (r.error) {
        setIsError(true);
        setMsg(r.error);
      } else if (nextRole === "limited") {
        // Land the row on an empty scope and open the picker immediately —
        // a fresh "limited" member has no servers yet, and the owner should
        // not have to hunt for a second control to grant any.
        setPicked([]);
        setAccessMsg("");
        setAccessError(false);
        setEditingAccess(true);
      }
    });
  }

  function openAccessEditor() {
    setPicked(member.serverIds);
    setAccessMsg("");
    setAccessError(false);
    setEditingAccess(true);
  }

  function toggleServer(id: string) {
    setPicked((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  }

  function handleSaveAccess() {
    setAccessMsg("");
    setAccessError(false);
    startAccess(async () => {
      const r = await setMemberServersAction(member.userId, picked);
      if (r.error) {
        setAccessError(true);
        setAccessMsg(r.error);
      } else {
        setEditingAccess(false);
      }
    });
  }

  // The account holder (this is their home account) can't be removed or
  // demoted by anyone — the API refuses (ADR-0085), so offer nothing.
  const canModify = !isSelf && !isLastOwner && !member.accountHolder;
  // A holder demoted before ADR-0085 keeps exactly one control: the API still
  // allows promoting them back, and nothing else repairs the account.
  const canRestoreHolder = !isSelf && !!member.accountHolder && member.role !== "owner";

  return (
    <tr style={{ borderTop: "2px solid var(--line)" }}>
      <td style={{ padding: "10px 8px 10px 0" }}>
        {member.email}
        {isSelf && <span className="mono fs-xs" style={{ marginLeft: 8, color: "var(--text-mute)" }}>(you)</span>}
      </td>
      <td style={{ padding: "10px 8px" }}>
        <span className="mono" style={{ fontSize: 13, color: member.role === "owner" ? "var(--grass-bright)" : "var(--text-dim)" }}>
          {member.role}
        </span>
        {member.accountHolder && (
          <span className="mono fs-xs" style={{ marginLeft: 8, color: "var(--text-mute)" }}>account holder</span>
        )}
      </td>
      <td style={{ padding: "10px 8px" }}>
        <span className="mono fs-sm" style={{ color: "var(--text-dim)" }}>{accessSummary}</span>
        {/* owner/member have no per-server scope by construction — the editor
            only ever appears for a "limited" row. */}
        {isLimited && canModify && (
          <span style={{ marginLeft: 8 }}>
            <button className="btn fs-xs"
              style={{ padding: "2px 8px" }}
              disabled={pending || accessPending}
              onClick={editingAccess ? () => setEditingAccess(false) : openAccessEditor}>
              {editingAccess ? "Cancel" : "Edit access"}
            </button>
          </span>
        )}
        {isLimited && canModify && editingAccess && (
          <div className="mono" style={{ marginTop: 8, display: "flex", flexDirection: "column", gap: 8, maxWidth: 340 }}>
            {servers.length === 0 ? (
              <span className="fs-xs" style={{ color: "var(--text-mute)" }}>No servers on this account yet.</span>
            ) : (
              <div style={{ display: "flex", flexWrap: "wrap", gap: "6px 14px" }}>
                {servers.map((s) => (
                  <label className="fs-xs" key={s.id} style={{ display: "flex", alignItems: "center", gap: 6, color: "var(--text-dim)", cursor: "pointer" }}>
                    <input
                      type="checkbox"
                      checked={picked.includes(s.id)}
                      onChange={() => toggleServer(s.id)}
                      disabled={accessPending}
                      style={{ accentColor: "var(--grass)" }}
                    />
                    {s.hostname}
                  </label>
                ))}
              </div>
            )}
            <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
              <button className="btn btn-primary btn-sm"
                disabled={accessPending}
                onClick={handleSaveAccess}>
                {accessPending ? "Saving…" : "Save access"}
              </button>
              {accessMsg && (
                <span role="alert" style={{ fontSize: 12, color: accessError ? "var(--bad)" : "var(--grass-bright)" }}>
                  {accessMsg}
                </span>
              )}
            </div>
          </div>
        )}
      </td>
      <td style={{ padding: "10px 8px", whiteSpace: "nowrap" }}>
        <span style={{ display: "inline-flex", gap: 6, alignItems: "center", flexWrap: "wrap" }}>
          {canModify && (
            <>
              {isLimited ? (
                <button className="btn btn-sm"
                  disabled={pending}
                  onClick={() => handleRoleChange("member")}>
                  {rolePending ? "Saving…" : "Make member"}
                </button>
              ) : (
                <>
                  <button className="btn btn-sm"
                    disabled={pending}
                    onClick={() => handleRoleChange(member.role === "owner" ? "member" : "owner")}>
                    {rolePending ? "Saving…" : member.role === "owner" ? "Make member" : "Make owner"}
                  </button>
                  <button className="btn btn-sm"
                    disabled={pending}
                    onClick={() => handleRoleChange("limited")}>
                    {rolePending ? "Saving…" : "Limit to servers"}
                  </button>
                </>
              )}
              <button className="btn btn-sm btn-danger"
                disabled={pending}
                onClick={handleRemove}>
                {removePending ? "Removing…" : "Remove"}
              </button>
            </>
          )}
          {canRestoreHolder && (
            <button className="btn btn-sm"
              disabled={pending}
              onClick={() => handleRoleChange("owner")}>
              {rolePending ? "Saving…" : "Make owner"}
            </button>
          )}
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
