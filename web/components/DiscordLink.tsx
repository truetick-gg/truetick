"use client";
import { useState, useTransition } from "react";
import { createDiscordLinkCodeAction, unlinkDiscordAction } from "@/app/actions";

// discordInvite: join the TrueTick server (the bot lives there) — "#" when unset.
// botInvite: OAuth2 link to add the bot to the user's own server — "" when unset.
export function DiscordLink({ linked, discordInvite, botInvite }: { linked: boolean; discordInvite: string; botInvite: string }) {
  const [code, setCode] = useState<string>("");
  const [msg, setMsg] = useState<string>("");
  const [pending, start] = useTransition();

  function genCode() {
    setMsg("");
    start(async () => {
      const r = await createDiscordLinkCodeAction();
      if (r.error) { setMsg(r.error); return; }
      setCode(r.code ?? "");
    });
  }
  function unlink() {
    start(async () => {
      const r = await unlinkDiscordAction();
      setMsg(r.error ?? "Unlinked.");
    });
  }

  if (linked) {
    return (
      <div className="mono">
        <p style={{ marginTop: 0 }}>Your Discord is linked.</p>
        <button className="btn" onClick={unlink} disabled={pending}>
          {pending ? "Unlinking…" : "Unlink"}
        </button>
        {msg && <p className="fs-sm">{msg}</p>}
      </div>
    );
  }

  const hasServer = discordInvite && discordInvite !== "#";
  return (
    <div className="mono">
      <p style={{ marginTop: 0, color: "var(--text-mute)" }}>
        Manage your servers from Discord: status, start/stop, balance, and DMs when a server wakes,
        sleeps or runs low. Three steps:
      </p>
      <ol className="fs-md" style={{ color: "var(--text-mute)", margin: "0 0 14px", paddingLeft: 18 }}>
        <li>Generate a link code below.</li>
        <li>Open our Discord (the bot is already there){botInvite ? ", or add the bot to your own server" : ""}.</li>
        <li>In any channel, run <code>/link &lt;code&gt;</code>.</li>
      </ol>
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center" }}>
        <button className="btn btn-primary" onClick={genCode} disabled={pending}>
          {pending ? "Generating…" : "Generate link code"}
        </button>
        {hasServer && (
          <a className="btn" href={discordInvite} target="_blank" rel="noopener noreferrer">Open our Discord</a>
        )}
        {botInvite && (
          <a className="btn" href={botInvite} target="_blank" rel="noopener noreferrer">Add bot to your server</a>
        )}
      </div>
      {code && (
        <p style={{ marginTop: 12 }}>
          In Discord: <code>/link {code}</code>{" "}
          <span className="fs-sm" style={{ color: "var(--text-mute)"}}>(expires in 10 min)</span>
        </p>
      )}
      {msg && <p className="fs-sm">{msg}</p>}
    </div>
  );
}
