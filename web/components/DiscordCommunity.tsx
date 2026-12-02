"use client";
import { useEffect, useRef, useState, useTransition } from "react";
import { createGuildLinkCodeAction, unbindGuildServerAction } from "@/app/actions";
import { Button, Chip, useConfirm } from "@/components/ui";
import { IconAlert } from "@/components/icons";
import type { GuildBinding } from "@/lib/api";

// Community bot (bot B) guild binding for ONE server — /setup pairs a Discord
// guild to this server (chat bridge, /whitelist, /status). Modeled on
// DiscordLink.tsx (bot A, account-level link) but server-scoped, and with a
// live TTL countdown: the /setup code is single-use and short-lived, and the
// exact expiry comes back from CreateGuildLinkCode (linkCodeTTL server-side),
// never a hardcoded guess here.
// botInvite: OAuth2 link that adds the bot to the user's own guild — "" when
// NEXT_PUBLIC_DISCORD_BOT_INVITE is unset (same convention as DiscordLink.tsx).
// It carries scope=bot explicitly: Discord's own "Add App" button on the bot's
// profile installs with the app's *default* install settings instead, and a
// commands-only default leaves the guild with slash commands but no bot member
// — /setup then binds a guild the bridge can never post to (2026-07-26).
export function DiscordCommunity({ serverId, binding, botInvite }: { serverId: string; binding: GuildBinding; botInvite: string }) {
  const [code, setCode] = useState("");
  const [secondsLeft, setSecondsLeft] = useState(0);
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();
  const confirm = useConfirm();
  const deadlineRef = useRef(0);

  // Countdown ticks off the real deadline (Date.now() + expiresInSeconds captured
  // at generation), not a naive per-second decrement — immune to tab throttling.
  useEffect(() => {
    if (!code) return;
    const id = setInterval(() => {
      const left = Math.max(0, Math.round((deadlineRef.current - Date.now()) / 1000));
      setSecondsLeft(left);
      if (left <= 0) {
        setCode("");
        clearInterval(id);
      }
    }, 1000);
    return () => clearInterval(id);
  }, [code]);

  function genCode() {
    setMsg("");
    start(async () => {
      const r = await createGuildLinkCodeAction(serverId);
      if (r.error) { setMsg(r.error); return; }
      deadlineRef.current = Date.now() + (r.expiresInSeconds ?? 0) * 1000;
      setSecondsLeft(r.expiresInSeconds ?? 0);
      setCode(r.code ?? "");
    });
  }

  async function unbind() {
    const ok = await confirm({
      tone: "danger",
      icon: <IconAlert size={16} />,
      title: "Unbind this server's Discord?",
      body: "Chat bridge, /whitelist and /status for this server will stop working in Discord until you run /setup again.",
      confirmLabel: "Unbind",
    });
    if (!ok) return;
    setMsg("");
    start(async () => {
      const r = await unbindGuildServerAction(serverId);
      setMsg(r.error ?? "");
    });
  }

  if (binding.bound) {
    return (
      <div className="mono" style={{ maxWidth: 480 }}>
        <p style={{ marginTop: 0 }}>
          {binding.broken ? (
            <Chip dot="bad" style={{ display: "inline-flex" }}>Bridge broken: re-run /setup in Discord</Chip>
          ) : (
            <Chip dot="good" style={{ display: "inline-flex" }}>Bound</Chip>
          )}
        </p>
        <dl className="fs-sm" style={{ display: "grid", gridTemplateColumns: "auto 1fr", gap: "4px 12px", color: "var(--text-mute)", margin: "0 0 16px" }}>
          <dt style={{ margin: 0 }}>Guild ID</dt><dd style={{ margin: 0 }}>{binding.guildId}</dd>
          <dt style={{ margin: 0 }}>Bridge channel</dt><dd style={{ margin: 0 }}>{binding.bridgeChannelId || "not set"}</dd>
          <dt style={{ margin: 0 }}>Whitelist roles</dt><dd style={{ margin: 0 }}>{binding.whitelistRoleIds?.length ?? 0}</dd>
        </dl>
        <Button variant="danger" busy={pending} busyLabel="Unbinding…" onClick={unbind}>
          Unbind
        </Button>
        {msg && <p className="fs-sm">{msg}</p>}
      </div>
    );
  }

  return (
    <div className="mono" style={{ maxWidth: 480 }}>
      <p style={{ marginTop: 0, color: "var(--text-mute)" }}>
        Bind this server to a Discord guild for a chat bridge, /whitelist and /status.
        Any account member with access to this server can set this up. Two steps:
      </p>
      <ol className="fs-md" style={{ color: "var(--text-mute)", margin: "0 0 14px", paddingLeft: 18 }}>
        <li>Generate a code below.</li>
        <li>
          {botInvite ? (
            <a href={botInvite} target="_blank" rel="noopener noreferrer">Invite the bot to your Discord server</a>
          ) : (
            "Invite the bot to your Discord server"
          )}
          , then run <code>/setup code:XXXX-XXXX</code>.
        </li>
      </ol>
      <Button variant="primary" busy={pending} busyLabel="Generating…" onClick={genCode}>
        Generate code
      </Button>
      {code && (
        <p style={{ marginTop: 12 }}>
          Run <code>/setup code:{code}</code> in your Discord server (invite the bot first){" "}
          <span className="fs-sm" style={{ color: "var(--text-mute)"}}>
            (expires in {Math.floor(secondsLeft / 60)}:{String(secondsLeft % 60).padStart(2, "0")})
          </span>
        </p>
      )}
      {msg && <p className="fs-sm">{msg}</p>}
    </div>
  );
}
