"use client";

import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { streamTurn, setAssistantAvailable, type AssistantEvent, type ActionView } from "@/lib/assistant";
import styles from "./AssistantPanel.module.css";

export const ASSISTANT_OPEN_EVENT = "assistant:open";

type Turn = { events: AssistantEvent[] };

// Groups a flat event list into turns that start at each "user" event. A
// support reply starts its own group too: a turn's footer (untraced-number
// warning, Undo, "Measured by") must stay under the assistant's answer, not
// read as part of what support wrote.
function toTurns(events: AssistantEvent[]): Turn[] {
  const turns: Turn[] = [];
  for (const e of events) {
    if (e.type === "user" || e.type === "support" || turns.length === 0) turns.push({ events: [] });
    turns[turns.length - 1].events.push(e);
  }
  return turns;
}

const REASONS: Record<string, string> = {
  budget_exhausted: "This month's assistant budget is used up.",
  platform_budget_exhausted: "The assistant has reached its usage limit for this month.",
  refusal: "The model declined to answer this one.",
  provider_error: "The assistant is unavailable right now.",
  platform_unmeasured: "The platform side wasn't measured, so we can't rule ourselves out.",
};

// Generic fallbacks for action failures whose response carries no curated
// body (only 409/400/503 do — see the proxy route's comment). Used only
// when the response text is empty; when the control plane DOES send a
// curated string (busy 409, "nothing to send yet" 400, email-down 503) that
// string is shown verbatim instead of these.
const ACTION_FALLBACK: Record<"new" | "delete" | "solved", string> = {
  new: "Couldn't start a new conversation. Try again.",
  delete: "Couldn't delete the conversation. Try again.",
  solved: "Couldn't record that. Try again.",
};
const ESCALATE_FALLBACK = "Couldn't send. Use the support email or Discord.";
const CHANGE_FALLBACK = "Couldn't do that right now. Try again.";

// What the owner reads on an action card, by the action's CURRENT status.
function statusLine(a: { status?: string; reason?: string; result?: string }): string {
  switch (a.status) {
    case "pending": return `Waiting for your OK: ${a.reason ?? "this change needs your approval"}.`;
    case "applying": return "Applying…";
    case "applied": return a.result || "Done.";
    case "failed": return `Not changed: ${a.result || "it failed"}`;
    case "dismissed": return "Dismissed. Nothing was changed.";
    case "undoing": return "Undoing…";
    case "undone": return `Undone. ${a.result ?? ""}`.trim();
    case "expired": return "Expired. Nothing was changed. Ask again if you still want it.";
    default: return "";
  }
}

export function AssistantPanel({ serverId }: { serverId: string }) {
  const [available, setAvailable] = useState<boolean | null>(null);
  const [open, setOpen] = useState(false);
  const [events, setEvents] = useState<AssistantEvent[]>([]);
  const [budget, setBudget] = useState<number | null>(null);
  const [draft, setDraft] = useState("");
  const [busy, setBusy] = useState(false);
  const [sent, setSent] = useState<"" | "sent" | "failed">("");
  const [actionError, setActionError] = useState("");
  const [actions, setActions] = useState<Record<string, ActionView>>({});
  // Undoable changes from this person's earlier conversations on this server
  // — their transcript is no longer shown, but Undo must still be reachable.
  const [recent, setRecent] = useState<ActionView[]>([]);
  const [writes, setWrites] = useState(false);
  const endRef = useRef<HTMLDivElement>(null);

  async function load() {
    try {
      const res = await fetch(`/dashboard/servers/${encodeURIComponent(serverId)}/assistant`, { cache: "no-store" });
      if (!res.ok) { setAvailable(false); setAssistantAvailable(serverId, false); return; }
      const body = (await res.json()) as { events: AssistantEvent[]; budgetLeftPct: number | null; actions?: ActionView[]; recent?: ActionView[]; writes?: boolean };
      setRecent(body.recent ?? []);
      setEvents(body.events);
      setActions(Object.fromEntries((body.actions ?? []).map((a) => [a.id, a])));
      setWrites(Boolean(body.writes));
      // Never show a default: the GET route returns budgetLeftPct: null when
      // the budget can't be computed honestly (store error), and only a
      // number is ever rendered below.
      setBudget(typeof body.budgetLeftPct === "number" ? body.budgetLeftPct : null);
      setAvailable(true);
      setAssistantAvailable(serverId, true);
    } catch {
      // Network-level failure (offline, DNS, etc.) — fail closed, same as a
      // 404: no assistant surface rather than a half-loaded, un-actionable one.
      setAvailable(false);
      setAssistantAvailable(serverId, false);
    }
  }

  useEffect(() => {
    void load();
    const onOpen = (e: Event) => {
      setOpen(true);
      const prompt = (e as CustomEvent<{ prompt: string }>).detail?.prompt;
      if (prompt) setDraft(prompt);
    };
    window.addEventListener(ASSISTANT_OPEN_EVENT, onOpen);
    return () => window.removeEventListener(ASSISTANT_OPEN_EVENT, onOpen);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [serverId]);

  useEffect(() => {
    // jsdom (the test environment) has no scrollIntoView at all — every real
    // browser does, but this guard keeps a test render from throwing instead
    // of silently no-op'ing the way a real absence would (same pattern as
    // DiagnosticsPanel.tsx's own scrollIntoView guard).
    endRef.current?.scrollIntoView?.({ block: "end" });
  }, [events]);

  async function send() {
    const text = draft.trim();
    if (!text || busy) return;
    setBusy(true);
    setDraft("");
    setActionError("");
    setEvents((ev) => [...ev, { type: "user", text }]);
    try {
      for await (const e of streamTurn(serverId, text)) {
        if (e.type === "status") continue;
        if (e.budgetLeftPct !== undefined) setBudget(e.budgetLeftPct);
        setEvents((ev) => [...ev, e]);
      }
    } catch {
      // A turn can run up to 240s server-side; the SSE connection dropping
      // mid-turn (network hiccup, tab backgrounded, etc.) makes reader.read()
      // reject, which — unguarded — escaped the fire-and-forget `void send()`
      // in the submit handler and left `busy` stuck true (Send permanently
      // disabled, reading "Working…", for the rest of the session).
      setEvents((ev) => [...ev, { type: "error", text: "Connection lost. Try again." }]);
    } finally {
      setBusy(false);
    }
  }

  async function action(a: "new" | "delete" | "escalate" | "solved", extra: Record<string, unknown> = {}) {
    setActionError("");
    let res: Response;
    try {
      res = await fetch(`/dashboard/servers/${encodeURIComponent(serverId)}/assistant`, {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ action: a, ...extra }),
      });
    } catch {
      // Network-level failure — same "keep the transcript, say so" rule as a
      // curated error response below, just with no curated text to show.
      if (a === "escalate") { setSent("failed"); setActionError(ESCALATE_FALLBACK); }
      else setActionError(ACTION_FALLBACK[a]);
      return;
    }
    if (a === "new" || a === "delete") {
      if (res.ok) { setEvents([]); setBudget(null); return; }
      // Keep the transcript on a failed new/delete (409 busy, or anything
      // else) — clearing it on a call that did NOT succeed would lose the
      // owner's own conversation for nothing.
      const curated = await res.text().catch(() => "");
      setActionError(curated || ACTION_FALLBACK[a]);
      return;
    }
    if (a === "escalate") {
      // "Sent" is shown ONLY when the control plane actually accepted it
      // (204/ok) — never assumed from having fired the request.
      if (res.ok) { setSent("sent"); return; }
      const curated = await res.text().catch(() => "");
      setActionError(curated || ESCALATE_FALLBACK);
      setSent("failed");
      return;
    }
    if (a === "solved" && !res.ok) {
      const curated = await res.text().catch(() => "");
      setActionError(curated || ACTION_FALLBACK.solved);
    }
  }

  // Apply / Dismiss an approval card, or Undo a turn. On success the thread is
  // re-read, so every card shows the state the control plane actually holds —
  // never one assumed from having clicked.
  async function change(payload: Record<string, unknown>) {
    if (busy) return;
    setBusy(true);
    setActionError("");
    try {
      const res = await fetch(`/dashboard/servers/${encodeURIComponent(serverId)}/assistant`, {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(payload),
      });
      if (!res.ok) setActionError((await res.text().catch(() => "")) || CHANGE_FALLBACK);
      await load();
    } catch {
      setActionError(CHANGE_FALLBACK);
    } finally {
      setBusy(false);
    }
  }

  if (!available) return null;

  return (
    <>
      <button type="button" className="btn" onClick={() => setOpen(true)}>Ask about this server</button>
      {/* Portaled to <body>: rendered in place, the drawer sat inside .srv-bar
          (sticky, z-index 30 — its own stacking context), so the site nav hid
          its header and the support widget's button covered Send. */}
      {open && createPortal(
        <aside className={styles.panel} aria-label="Server assistant">
          <header className={styles.head}>
            <strong>Server assistant</strong>
            <button type="button" className={`btn btn-ghost ${styles.small}`} onClick={() => action("new")} disabled={busy}>New conversation</button>
            <button type="button" className={`btn btn-ghost ${styles.small}`} onClick={() => action("delete")} disabled={busy}>Delete conversation</button>
            <button type="button" className={`btn btn-ghost ${styles.small}`} aria-label="Close" onClick={() => setOpen(false)}>×</button>
          </header>
          <div className={styles.log}>
            {events.length === 0 && (
              <div className={styles.empty}>
                <p>This is an AI assistant, not a person. It reads this server's metrics, lag diagnoses, logs and files, plus our Help Center, and explains what it finds.</p>
                {writes ? (
                  <>
                    <p>When you ask, it can change this server: server.properties, plugin and server config files, the Voice and Web-map extra ports, the MOTD, and start, stop or restart. Some changes wait for your click instead: security settings (online-mode, whitelist, hardcore, resource packs, command blocks), ops, whitelist and ban files, proxy and restart settings, the configs of login and permission plugins it recognises, Skript scripts and the plugin configs it recognises as running console commands, installing a plugin, opening any other port, console commands, a longer sleep timeout, and a stop or restart while players are online or when it can&apos;t tell who is.</p>
                    <p>Changes other than console commands, start, stop and restart can be undone with &quot;Undo turn&quot; for 7 days, unless you delete the conversation. Undo restores settings, files and ports, not the world. It has no tool to delete files, worlds or backups, or to touch billing or members, and a console command runs only after you read it and click Apply.</p>
                  </>
                ) : (
                  <p>In this version it can&apos;t change anything on your server: no files, settings, plugins, restarts, billing or members.</p>
                )}
                <p>What you ask, and what it reads from this server, is sent to Anthropic to generate replies. Conversations are kept for 30 days; our support team reads one when you send it to a human.</p>
              </div>
            )}
            {toTurns(events).map((t, i) => (
              <TurnView key={i} turn={t} actions={actions} busy={busy}
                onDecide={(actionId, decision) => change({ action: "apply", actionId, decision })}
                onUndo={(turnId) => change({ action: "undo", turnId })} />
            ))}
            <div ref={endRef} />
          </div>
          {recent.length > 0 && (
            <div className={styles.recent}>
              <p className={styles.note}>Earlier changes you can still undo:</p>
              {Object.entries(recent.reduce<Record<string, ActionView[]>>((m, a) => { (m[a.turnId] ??= []).push(a); return m; }, {})).map(([turnId, acts]) => (
                <div key={turnId} className={styles.undoRow}>
                  <span>{acts.map((a) => a.summary).join("; ")}</span>
                  <button type="button" className={`btn btn-ghost ${styles.small}`} disabled={busy} onClick={() => change({ action: "undo", turnId })}>Undo</button>
                </div>
              ))}
            </div>
          )}
          {actionError && <p className={styles.actionError}>{actionError}</p>}
          {typeof budget === "number" && <p className={styles.budget}>{budget}% of this month&apos;s assistant budget left. Long investigations use it faster.</p>}
          <div className={styles.actions}>
            <button type="button" className={`btn btn-ghost ${styles.small}`} onClick={() => action("escalate", { note: "" })}>Send to a human</button>
            <button type="button" className={`btn btn-ghost ${styles.small}`} onClick={() => action("solved", { solved: true })}>Solved</button>
            <button type="button" className={`btn btn-ghost ${styles.small}`} onClick={() => action("solved", { solved: false })}>Not solved</button>
            {/* A failed escalate already surfaces through actionError above
                (curated text, or ESCALATE_FALLBACK) — this would otherwise
                print the same sentence twice. */}
            {sent === "sent" && <span>Sent. We&apos;ll reply by email, and here while this conversation is open.</span>}
          </div>
          <form className={styles.input} onSubmit={(e) => { e.preventDefault(); void send(); }}>
            <textarea value={draft} onChange={(e) => setDraft(e.target.value)} placeholder="Why is my server lagging?" disabled={busy} />
            <button type="submit" className="btn btn-primary" disabled={busy || !draft.trim()}>{busy ? "Working…" : "Send"}</button>
          </form>
        </aside>,
        document.body,
      )}
    </>
  );
}

// inline renders the two Markdown marks the model uses most — **bold** and
// `code` — as React elements (escaped by React; no HTML is ever injected).
// Everything else stays literal text; line breaks come from pre-wrap.
export function inline(text: string) {
  return text.split(/(\*\*[^*\n]+\*\*|`[^`\n]+`)/g).map((part, i) => {
    if (part.startsWith("**") && part.endsWith("**") && part.length > 4) return <strong key={i}>{part.slice(2, -2)}</strong>;
    if (part.startsWith("`") && part.endsWith("`") && part.length > 2) return <code key={i}>{part.slice(1, -1)}</code>;
    return part;
  });
}

type TurnProps = {
  turn: Turn;
  actions: Record<string, ActionView>;
  busy: boolean;
  onDecide: (actionId: string, decision: "apply" | "dismiss") => void;
  onUndo: (turnId: string) => void;
};

function TurnView({ turn, actions, busy, onDecide, onUndo }: TurnProps) {
  const [measured, setMeasured] = useState(false);
  const results = turn.events.filter((e) => e.type === "tool_result");
  const done = turn.events.find((e) => e.type === "done");
  // "Undo turn" is offered only when the control plane says at least one of
  // this turn's changes can still be undone (applied, has a backup, inside
  // the 7-day window).
  const undoTurn = turn.events
    .filter((e) => e.type === "action" && e.actionId && actions[e.actionId]?.undoable)
    .map((e) => e.turnId)
    .find(Boolean);
  return (
    <div className={styles.turn}>
      {turn.events.map((e, i) => {
        if (e.type === "user") return <p key={i} className={styles.user}>{e.text}</p>;
        if (e.type === "text") return <p key={i} className={styles.reply}>{inline(e.text ?? "")}</p>;
        if (e.type === "tool_call") return <span key={i} className={styles.chip}>{e.tool}</span>;
        if (e.type === "action") {
          const cur = (e.actionId && actions[e.actionId]) || undefined;
          const st = { status: cur?.status ?? e.status, reason: cur?.reason ?? e.reason, result: cur?.result ?? e.result };
          const diff = cur?.diff ?? e.diff;
          return (
            <div key={i} className={styles.action} data-status={st.status}>
              <strong>{cur?.summary ?? e.text}</strong>
              {diff && <pre className={styles.diff}>{diff}</pre>}
              <p className={styles.actionStatus}>{statusLine(st)}</p>
              {st.status === "pending" && e.actionId && (
                <div className={styles.actionButtons}>
                  <button type="button" className={`btn btn-primary ${styles.small}`} disabled={busy} onClick={() => onDecide(e.actionId!, "apply")}>Apply</button>
                  <button type="button" className={`btn btn-ghost ${styles.small}`} disabled={busy} onClick={() => onDecide(e.actionId!, "dismiss")}>Dismiss</button>
                </div>
              )}
            </div>
          );
        }
        if (e.type === "support") return <div key={i} className={styles.support}><span className={styles.supportFrom}>TrueTick support</span><p>{e.text}</p></div>;
        if (e.type === "escalation") return <p key={i} className={styles.escalation}>{REASONS[e.reason ?? ""] ?? e.text}</p>;
        if (e.type === "error") return <p key={i} className={styles.error}>{e.text}</p>;
        if (e.type === "done" && e.text) return <p key={i} className={styles.note}>{e.text}</p>;
        return null;
      })}
      {done?.untracedNumbers?.map((n) => (
        <p key={n} className={styles.untraced}>{n} was not found in any measurement in this conversation. Treat it with care.</p>
      ))}
      {undoTurn && (
        <div className={styles.undoRow}>
          <button type="button" className={`btn btn-ghost ${styles.small}`} disabled={busy} onClick={() => onUndo(undoTurn)}>Undo turn</button>
          <span className={styles.note}>Restores settings and files, not the world.</span>
        </div>
      )}
      {results.length > 0 && (
        <button type="button" className={styles.measuredToggle} onClick={() => setMeasured((m) => !m)}>
          Measured by ({results.length})
        </button>
      )}
      {measured && results.map((r, i) => (
        <details key={i} open className={styles.raw}>
          <summary>{r.tool}{r.isError ? " (failed)" : ""}</summary>
          <pre>{r.result}</pre>
        </details>
      ))}
    </div>
  );
}
