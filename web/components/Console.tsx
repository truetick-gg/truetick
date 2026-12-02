"use client";
import { useRef, useState, useEffect, useTransition } from "react";
import { runCommandAction, getServerLogsAction } from "@/app/actions";
import { downloadUrl } from "@/lib/files";
import { IconDownload } from "@/components/icons";
import { cx } from "@/components/ui";

// Static vanilla command list for autocomplete. `stop`/`restart` are
// intentionally absent — the server blocks them anyway.
const COMMANDS = [
  "say ", "time set day", "time set night", "weather clear", "weather rain",
  "gamemode survival ", "gamemode creative ", "gamemode adventure ",
  "tp ", "give ", "kick ", "ban ", "pardon ", "whitelist add ", "whitelist remove ",
  "whitelist on", "whitelist off", "op ", "deop ", "difficulty peaceful",
  "difficulty easy", "difficulty normal", "difficulty hard", "list", "seed",
  "kill ", "effect give ", "xp add ", "setworldspawn", "spawnpoint ", "gamerule ",
];

const MAX_SUGGESTIONS = 6;
const MAX_LINES = 2000;
const POLL_MS = 3000;

// Our metrics poller opens a fresh RCON connection every few seconds to read
// /tps,/mspt,list — the MC server logs each connect/disconnect, which floods the
// live console with pure infra noise. Drop those churn lines from the view. The
// raw downloaded log (Download log) keeps everything.
const RCON_NOISE = /Thread RCON Client \/[\d.]+(?::\d+)? (?:started|shutting down)\b/i;

// What the owner is told about how their command travelled. Only the RCON path
// gets a line: there, a plugin that answers asynchronously (LuckPerms and
// friends) is dropped by the RCON sender and its reply never reaches this view.
// An empty/unknown delivery means an older control-plane binary mid rolling
// deploy — internal/cluster/remote.go already normalizes an older AGENT's
// empty Delivery to "rcon" before it ever reaches here — and that is the RCON
// path too.
export function consoleNotice(delivery: string): string {
  if (delivery === "console") return "";
  return "Delivered over RCON, so a plugin's reply may not appear here. Restart the server to switch this console to the server's own console.";
}

export function Console({ id, state }: { id: string; state: string }) {
  const running = state === "running";
  const [log, setLog] = useState<string[]>([]);
  const [missing, setMissing] = useState(false);
  const [live, setLive] = useState(true);
  const [cmd, setCmd] = useState("");
  const [open, setOpen] = useState(false);
  const [highlight, setHighlight] = useState(0);
  const [pending, start] = useTransition();
  const [history, setHistory] = useState<string[]>([]);
  const [histIdx, setHistIdx] = useState(-1);
  const inputRef = useRef<HTMLInputElement>(null);
  const logRef = useRef<HTMLPreElement>(null);
  const rootRef = useRef<HTMLDivElement>(null);
  const cursorRef = useRef("");
  const visibleRef = useRef(true);
  const liveRef = useRef(live);
  liveRef.current = live;
  // Follow the tail only while the reader is at the bottom — it used to jump
  // down on every new line, so nobody could read back while the server logged
  // (UI/UX audit 2026-09-23). Output that lands while they are scrolled up
  // raises a jump button instead.
  const atBottomRef = useRef(true);
  const [unseen, setUnseen] = useState(false);
  const toBottom = () => {
    const el = logRef.current;
    if (el) el.scrollTop = el.scrollHeight;
    atBottomRef.current = true;
    setUnseen(false);
  };
  // The cap trims the front. For a reader scrolled up that would slide newer
  // lines under them (the pixel offset stays, the text moves up), so while
  // they read the log may grow to twice the cap; it trims back once they are
  // at the bottom again.
  const cap = (l: string[]) => l.slice(-(atBottomRef.current ? MAX_LINES : 2 * MAX_LINES));
  const onLogScroll = () => {
    const el = logRef.current;
    if (!el) return;
    atBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
    if (atBottomRef.current) setUnseen(false);
  };

  // Autoscroll on new lines.
  useEffect(() => {
    if (atBottomRef.current) { if (logRef.current) logRef.current.scrollTop = logRef.current.scrollHeight; }
    else if (log.length) setUnseen(true);
  }, [log]);

  // Pause polling when this tab panel is hidden (Tabs keep panels mounted via display:none).
  useEffect(() => {
    const el = rootRef.current;
    if (!el || typeof IntersectionObserver === "undefined") return;
    const io = new IntersectionObserver(([e]) => { visibleRef.current = e.isIntersecting; });
    io.observe(el);
    return () => io.disconnect();
  }, []);

  // Poll the docker-logs tail and append new lines.
  useEffect(() => {
    cursorRef.current = "";
    let stopped = false;
    const tick = async () => {
      if (stopped || !liveRef.current || document.hidden || !visibleRef.current) return;
      const r = await getServerLogsAction(id, cursorRef.current);
      if (stopped || r.error) return;
      if (r.containerMissing) { setMissing(true); return; }
      setMissing(false);
      if (r.lines && r.lines.length) {
        const fresh = r.lines.filter(line => !RCON_NOISE.test(line));
        if (fresh.length) setLog(l => cap([...l, ...fresh]));
      }
      if (r.cursor) cursorRef.current = r.cursor;
    };
    tick();
    const t = setInterval(tick, POLL_MS);
    return () => { stopped = true; clearInterval(t); };
  }, [id]);

  // Players type "/gamemode" reflexively — match without the slash, insert without it.
  const query = cmd.trimStart().replace(/^\//, "");
  const suggestions = query ? COMMANDS.filter(c => c.startsWith(query) && c.trim() !== query).slice(0, MAX_SUGGESTIONS) : [];
  const showDropdown = open && suggestions.length > 0;

  function pick(s: string) { setCmd(s); setOpen(false); inputRef.current?.focus(); }

  function onKeyDown(e: React.KeyboardEvent<HTMLInputElement>) {
    if (e.key === "Escape") { setOpen(false); return; }
    if (!showDropdown) {
      if (e.key === "ArrowUp") {
        e.preventDefault();
        setHistIdx(i => { const next = Math.min(i + 1, history.length - 1); if (next >= 0) setCmd(history[history.length - 1 - next]); return next; });
        return;
      }
      if (e.key === "ArrowDown") {
        e.preventDefault();
        setHistIdx(i => { const next = i - 1; if (next < 0) { setCmd(""); return -1; } setCmd(history[history.length - 1 - next]); return next; });
        return;
      }
      return;
    }
    if (e.key === "ArrowDown") { e.preventDefault(); setHighlight(h => (h + 1) % suggestions.length); }
    else if (e.key === "ArrowUp") { e.preventDefault(); setHighlight(h => (h - 1 + suggestions.length) % suggestions.length); }
    else if (e.key === "Tab" || e.key === "Enter") { e.preventDefault(); pick(suggestions[Math.min(highlight, suggestions.length - 1)]); }
  }

  function submit(e: React.FormEvent) {
    e.preventDefault();
    if (pending || !running) return;
    const c = cmd.trim();
    if (!c) return;
    setCmd(""); setOpen(false); setHistIdx(-1);
    setHistory(h => [...h.slice(-49), c]);
    atBottomRef.current = true; // running a command means "show me the result"
    setLog(l => cap([...l, `> ${c}`]));
    start(async () => {
      const r = await runCommandAction(id, c);
      const lines: string[] = [];
      if (r.error) lines.push(`! ${r.error}`);
      else {
        if (r.output) lines.push(r.output);
        const notice = consoleNotice(r.delivery ?? "");
        if (notice) lines.push(`! ${notice}`);
      }
      if (lines.length) setLog(l => cap([...l, ...lines]));
      inputRef.current?.focus();
    });
  }

  const placeholder = missing
    ? "No console output yet. Start the server."
    : "Waiting for output…";

  return (
    <div ref={rootRef}>
      <div style={{ display: "flex", gap: 8, alignItems: "center", marginBottom: 8 }}>
        <button type="button" className="btn btn-sm" onClick={() => setLive(v => !v)}>
          {live ? "⏸ Pause" : "▶ Live"}
        </button>
        <button type="button" className="btn btn-sm" onClick={() => { setLog([]); atBottomRef.current = true; setUnseen(false); }}>Clear</button>
        <a className="btn btn-sm" href={downloadUrl(id, "logs/latest.log")}>
          <IconDownload size={14} /> Download log
        </a>
      </div>
      <div style={{ position: "relative" }}>
        <pre ref={logRef} onScroll={onLogScroll} className={cx("mono", "styled-scroll")} style={{ background: "var(--well)", border: "2px solid var(--line)", padding: 12, height: 320, overflow: "auto", whiteSpace: "pre-wrap", margin: 0 }}>
          {log.join("\n") || placeholder}
        </pre>
        {/* Polite live region: a screen-reader user scrolled up hears that output arrived. */}
        <div aria-live="polite" style={{ position: "absolute", right: 14, bottom: 12 }}>
          {unseen ? (
            <button type="button" className="btn btn-sm" onClick={toBottom}>
              New output <span aria-hidden="true">↓</span>
            </button>
          ) : null}
        </div>
      </div>
      <form onSubmit={submit} style={{ display: "flex", gap: 8, marginTop: 8 }}>
        <div style={{ position: "relative", flex: 1 }}>
          {showDropdown && running && (
            <ul className="mono" id="console-suggestions" role="listbox" style={{ position: "absolute", bottom: "100%", left: 0, right: 0, listStyle: "none", margin: "0 0 4px", padding: 0, zIndex: 10, background: "var(--well)", border: "2px solid var(--line)" }}>
              {suggestions.map((s, i) => (
                <li key={s} id={`console-opt-${i}`} role="option" aria-selected={i === highlight}
                  onMouseDown={e => e.preventDefault()} onClick={() => pick(s)} onMouseEnter={() => setHighlight(i)}
                  style={{ padding: "6px 10px", cursor: "pointer", fontSize: 13, background: i === highlight ? "var(--line)" : "transparent", color: "var(--text)" }}>
                  {s.trimEnd()}
                </li>
              ))}
            </ul>
          )}
          <input ref={inputRef} className="field" value={cmd} disabled={!running}
            onChange={e => { setCmd(e.target.value); setOpen(true); setHighlight(0); setHistIdx(-1); }}
            onKeyDown={onKeyDown} onBlur={() => setOpen(false)}
            placeholder={running ? "command" : "Start the server to run commands"} autoComplete="off" spellCheck={false}
            aria-label="Console command" role="combobox" aria-expanded={showDropdown}
            aria-autocomplete="list" aria-controls="console-suggestions"
            aria-activedescendant={showDropdown ? `console-opt-${highlight}` : undefined}
            style={{ width: "100%", boxSizing: "border-box" }} />
        </div>
        <button className="btn btn-primary" type="submit" disabled={pending || !running}>Run</button>
      </form>
    </div>
  );
}
