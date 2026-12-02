"use client";
import { useState, useTransition } from "react";
import { createInviteAction } from "@/app/actions";

type ServerOption = { id: string; hostname: string };

// Per-server invite scope (ADR-0077): an owner picks "Whole account" (role
// stays member/owner, no scope) or "Selected servers" (role goes as
// "limited", scope = the picked ids). createInviteAction already refuses a
// "limited" invite with an empty scope server-side — the submit button being
// disabled in that state keeps the account's owner from ever seeing that
// message; it is not a second copy of it.
export function CreateInviteForm({ servers }: { servers: ServerOption[] }) {
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<"member" | "owner">("member");
  const [scope, setScope] = useState<"all" | "selected">("all");
  const [picked, setPicked] = useState<string[]>([]);
  const [msg, setMsg] = useState("");
  const [isError, setIsError] = useState(false);
  const [pending, start] = useTransition();

  function toggleServer(id: string) {
    setPicked((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  }

  function submit(e: React.FormEvent) {
    e.preventDefault();
    setMsg("");
    setIsError(false);
    start(async () => {
      const effectiveRole = scope === "all" ? role : "limited";
      const serverIds = scope === "all" ? [] : picked;
      const r = await createInviteAction(email.trim(), effectiveRole, serverIds);
      if (r.error) {
        setIsError(true);
        setMsg(r.error);
      } else {
        setMsg("Invite sent");
        setEmail("");
        setRole("member");
        setScope("all");
        setPicked([]);
      }
    });
  }

  const scopedButEmpty = scope === "selected" && picked.length === 0;

  return (
    <form onSubmit={submit} className="mono" style={{ display: "flex", flexDirection: "column", gap: 10 }}>
      <input
        className="field"
        type="email"
        value={email}
        onChange={(e) => setEmail(e.target.value)}
        placeholder="friend@example.com"
        disabled={pending}
        required
        aria-label="Email to invite"
        style={{ minWidth: 220, maxWidth: 320 }}
      />

      <div style={{ display: "flex", gap: 16, flexWrap: "wrap" }}>
        <label className="fs-sm" style={{ display: "flex", alignItems: "center", gap: 6, color: "var(--text-dim)", cursor: "pointer" }}>
          <input
            type="radio"
            name="invite-scope"
            checked={scope === "all"}
            onChange={() => setScope("all")}
            disabled={pending}
          />
          Whole account
        </label>
        <label className="fs-sm" style={{ display: "flex", alignItems: "center", gap: 6, color: "var(--text-dim)", cursor: "pointer" }}>
          <input
            type="radio"
            name="invite-scope"
            checked={scope === "selected"}
            onChange={() => setScope("selected")}
            disabled={pending}
          />
          Selected servers
        </label>
      </div>

      {scope === "all" ? (
        <select
          className="field"
          value={role}
          onChange={(e) => setRole(e.target.value as "member" | "owner")}
          disabled={pending}
          aria-label="Role"
          style={{ maxWidth: 160 }}
        >
          <option value="member">Member</option>
          <option value="owner">Owner</option>
        </select>
      ) : servers.length === 0 ? (
        <span className="fs-sm" style={{ color: "var(--text-mute)" }}>No servers on this account yet.</span>
      ) : (
        <div style={{ display: "flex", flexWrap: "wrap", gap: "8px 16px" }}>
          {servers.map((s) => (
            <label className="fs-sm" key={s.id} style={{ display: "flex", alignItems: "center", gap: 6, color: "var(--text-dim)", cursor: "pointer" }}>
              <input
                type="checkbox"
                checked={picked.includes(s.id)}
                onChange={() => toggleServer(s.id)}
                disabled={pending}
                style={{ accentColor: "var(--grass)" }}
              />
              {s.hostname}
            </label>
          ))}
        </div>
      )}

      <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
        <button className="btn btn-primary" type="submit" disabled={pending || !email.trim() || scopedButEmpty}>
          {pending ? "Sending…" : "Send invite"}
        </button>
        {msg && (
          <span role="alert" style={{ fontSize: 13, color: isError ? "var(--bad)" : "var(--grass-bright)" }}>
            {msg}
          </span>
        )}
      </div>
    </form>
  );
}
