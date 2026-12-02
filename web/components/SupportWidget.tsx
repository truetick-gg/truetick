"use client";

import { useEffect, useRef, useState } from "react";
import { usePathname } from "next/navigation";
import { DISCORD_INVITE } from "@/lib/links";
import styles from "./SupportWidget.module.css";

type Result = { ok?: boolean; error?: string };

// Floating support entry: Discord (fastest) + an email mini-form relayed
// through the control-plane. Mounted by both the marketing and dashboard
// layouts; defaultEmail prefills the reply address for logged-in users.
// Honesty: no invented response times, no fake "online" indicator.
export function SupportWidget({ action, defaultEmail = "" }: {
  action: (form: FormData) => Promise<Result>;
  defaultEmail?: string;
}) {
  const [open, setOpen] = useState(false);
  const [sending, setSending] = useState(false);
  const [result, setResult] = useState<Result | null>(null);
  const [sentTo, setSentTo] = useState("");
  const rootRef = useRef<HTMLDivElement>(null);
  const pathname = usePathname();

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") setOpen(false); };
    const onDown = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("mousedown", onDown);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("mousedown", onDown);
    };
  }, [open]);

  async function onSubmit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const form = new FormData(e.currentTarget);
    setSentTo(String(form.get("email") || ""));
    setSending(true);
    try {
      // The server action catches its own errors, but the transport itself can
      // still reject (network/RPC failure) — recover instead of a stuck button.
      setResult(await action(form));
    } catch {
      setResult({ error: "Could not send right now. Try again shortly." });
    } finally {
      setSending(false);
    }
  }

  return (
    <div ref={rootRef} className={styles.root}>
      {open && (
        <div className={styles.panel} role="dialog" aria-label="Support">
          {/* Same data-umami-event name across all five, disambiguated by
              data-umami-event-article (mirrors HelpLink.tsx's
              data-umami-event-section) — otherwise every click collapses into
              one undifferentiated count and we can't tell which article
              actually intercepts a ticket. */}
          <div className={styles.common}>
            <span className={styles.commonHead}>Common questions</span>
            <a href="/help/panel-tour" target="_blank" rel="noopener" data-umami-event="help-support" data-umami-event-article="panel-tour">Where is everything in the panel?</a>
            <a href="/help/connect-and-share" target="_blank" rel="noopener" data-umami-event="help-support" data-umami-event-article="connect-and-share">How do I connect and share my server?</a>
            <a href="/help/wake-hibernate" target="_blank" rel="noopener" data-umami-event="help-support" data-umami-event-article="wake-hibernate">Why did my server go to sleep?</a>
            <a href="/help/install-plugins-mods" target="_blank" rel="noopener" data-umami-event="help-support" data-umami-event-article="install-plugins-mods">How do I install plugins or mods?</a>
            <a href="/help/wallet-billing" target="_blank" rel="noopener" data-umami-event="help-support" data-umami-event-article="wallet-billing">How does topping up work?</a>
          </div>
          <a href={DISCORD_INVITE} target="_blank" rel="noopener noreferrer"
             className={styles.discordBtn} data-umami-event="support-discord">
            Open Discord (fastest)
          </a>
          <div className={styles.divider}>or send us an email</div>
          {result?.ok ? (
            <p className={styles.sent} role="status">Sent. We&apos;ll reply to {sentTo}.</p>
          ) : (
            <form onSubmit={onSubmit}>
              {/* Honeypot: invisible to humans, dropped server-side when filled. */}
              <input className={styles.hp} type="text" name="website" defaultValue=""
                     tabIndex={-1} autoComplete="off" aria-hidden="true" />
              <input type="hidden" name="page" value={pathname ?? ""} />
              <input className={styles.input} type="email" name="email" required maxLength={254}
                     placeholder="you@example.com" defaultValue={defaultEmail} aria-label="Your email" />
              <textarea className={styles.input} name="message" required maxLength={5000} rows={4}
                        placeholder="What's up?" aria-label="Message" />
              {result?.error && <p className={styles.error} role="alert">{result.error}</p>}
              <button className={styles.sendBtn} type="submit" disabled={sending}
                      data-umami-event="support-send">
                {sending ? "Sending…" : "Send"}
              </button>
            </form>
          )}
          <a className={styles.mailto} href="mailto:support@truetick.gg">
            or write directly: support@truetick.gg
          </a>
        </div>
      )}
      <button className={styles.fab} type="button" aria-expanded={open} aria-label="Support"
              onClick={() => { setResult(null); setOpen(!open); }}
              data-umami-event={open ? undefined : "support-open"}>
        {open ? "×" : "?"}
      </button>
    </div>
  );
}
