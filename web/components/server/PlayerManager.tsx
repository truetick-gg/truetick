"use client";
import { useState, useEffect, useRef, useTransition } from "react";
import {
  getServerPlayersAction,
  setWhitelistEntryAction,
  setOpEntryAction,
  setBanEntryAction,
  setIpBanEntryAction,
  setWhitelistEnforcedAction,
  kickPlayerAction,
} from "@/app/actions";
import { Button, Toggle, PaneHead, GrassCube, ScrollArea } from "@/components/ui";
import { IconUsers } from "@/components/icons";
import type { PlayerLists } from "@/lib/api";

// ---------- shared sub-component ----------

/**
 * A reusable "add + list with per-row remove" section.
 * Renders an optional section header (divlabel), the list of current entries as
 * .lrow rows with a per-row action button, and an add-field row.
 */
function ListSection({
  heading,
  addLabel,
  addPlaceholder,
  addAriaLabel,
  reasonPlaceholder,
  entries,
  renderEntry,
  rowActionLabel,
  rowAriaLabel,
  onAdd,
  onRowAction,
  busy,
  addErr,
}: {
  heading: string;
  addLabel: string;
  addPlaceholder: string;
  addAriaLabel: string;
  reasonPlaceholder?: string;
  entries: string[];
  renderEntry: (entry: string) => string; // what to display in the list
  rowActionLabel: string;
  rowAriaLabel: (entry: string) => string;
  onAdd: (value: string, reason: string) => void;
  onRowAction: (entry: string) => void;
  busy: boolean;
  addErr?: string;
}) {
  const [value, setValue] = useState("");
  const [reason, setReason] = useState("");

  // Slugify heading for valid HTML id attributes (spaces → hyphens)
  const slug = heading.toLowerCase().replace(/\s+/g, "-");

  function handleAdd() {
    if (!value.trim()) return;
    onAdd(value.trim(), reason.trim());
    setValue("");
    setReason("");
  }

  return (
    <div style={{ marginBottom: 24 }}>
      <div className="divlabel">{heading}</div>

      {/* Entry list */}
      <ScrollArea maxHeight={280}>
        {entries.length === 0 ? (
          <p className="mono" style={{ fontSize: 13, color: "var(--text-mute)", margin: "0 0 12px" }}>
            None.
          </p>
        ) : (
          <div style={{ display: "grid", gap: 8, margin: "0 0 12px" }}>
            {entries.map((entry) => (
              <div className="lrow" key={entry}>
                <IconUsers size={16} className="lr-ico" />
                <div className="lr-name" style={{ minWidth: 0, wordBreak: "break-word" }}>
                  {renderEntry(entry)}
                </div>
                <span className="lr-end">
                  <Button
                    disabled={busy}
                    aria-label={rowAriaLabel(entry)}
                    onClick={() => onRowAction(entry)}
                  >
                    {rowActionLabel}
                  </Button>
                </span>
              </div>
            ))}
          </div>
        )}
      </ScrollArea>

      {/* Add form */}
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "flex-end" }}>
        <div style={{ display: "grid", gap: 4 }}>
          <label className="field-label" htmlFor={`pm-add-${slug}`}>{addLabel}</label>
          <input
            id={`pm-add-${slug}`}
            className="field"
            type="text"
            value={value}
            placeholder={addPlaceholder}
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && handleAdd()}
            disabled={busy}
            style={{ minWidth: 180 }}
          />
        </div>
        {reasonPlaceholder != null && (
          <div style={{ display: "grid", gap: 4 }}>
            <label className="field-label" htmlFor={`pm-reason-${slug}`}>Reason (optional)</label>
            <input
              id={`pm-reason-${slug}`}
              className="field"
              type="text"
              value={reason}
              placeholder={reasonPlaceholder}
              onChange={(e) => setReason(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && handleAdd()}
              disabled={busy}
              style={{ minWidth: 160 }}
            />
          </div>
        )}
        <Button
          disabled={busy || !value.trim()}
          busy={busy}
          busyLabel="…"
          aria-label={addAriaLabel}
          onClick={handleAdd}
        >
          {addAriaLabel}
        </Button>
      </div>

      {addErr && (
        <p style={{ color: "var(--bad)", fontSize: 13, margin: "8px 0 0" }} className="mono">
          {addErr}
        </p>
      )}
    </div>
  );
}

// ---------- main component ----------

// Matches the control-plane's statsInterval, the cadence at which the metrics
// tile's player count is itself re-sampled over RCON — polling faster would
// only add RCON dials without showing anything newer.
export const PLAYERS_POLL_MS = 5000;

/**
 * The Players pane subtitle.
 *
 * The online count is what the server CLAIMS in its `list` response, never
 * lists.online.length: a server can truncate its own name list. One on prod did —
 * 63 claimed, 14 named plus a literal "..." — and this header read a permanent
 * "15 online" beside a tile reading 63 (ADR-0048). When the server names fewer
 * players than it claims, say so rather than let the two numbers silently disagree.
 * No claim at all (RCON silent) → say the count is unavailable; a "0 online" there
 * would be invented.
 */
function onlineSub(running: boolean, lists: PlayerLists): string {
  if (!running) return "online list appears while the server is running";
  if (!lists.onlineCountKnown) return "player count unavailable: your server didn't answer";
  const claimed = lists.onlineCount ?? 0;
  const named = lists.online.length;
  return named < claimed
    ? `${claimed} online (your server named only ${named})`
    : `${claimed} online`;
}

export function PlayerManager({ id, running }: { id: string; running: boolean }) {
  const [lists, setLists] = useState<PlayerLists | null>(null);
  const [loadErr, setLoadErr] = useState("");
  const [pending, start] = useTransition();

  // Per-section inline errors
  const [wlErr, setWlErr] = useState("");
  const [opErr, setOpErr] = useState("");
  const [banErr, setBanErr] = useState("");
  const [ipErr, setIpErr] = useState("");
  const [onlineErr, setOnlineErr] = useState("");

  // Mirror of `pending` for the poll loop: the interval closure would otherwise
  // capture the value from the render that created it.
  const busyRef = useRef(false);
  useEffect(() => { busyRef.current = pending; }, [pending]);

  // Starts true so the poll still runs where IntersectionObserver is absent
  // (jsdom) rather than silently never ticking.
  const rootRef = useRef<HTMLDivElement>(null);
  const visibleRef = useRef(true);

  // Pause polling when this tab panel is hidden (Tabs keep panels mounted via
  // display:none). Without it every open server page dials RCON every 5s for a
  // pane nobody is looking at. Same guard as Console's log tail.
  // Keyed on `ready`, not []: until the first load lands this renders an early
  // "Loading…" return, so rootRef is still null on mount and there'd be nothing
  // to observe. `ready` only ever flips false→true, so the observer is built once.
  const ready = lists != null;
  useEffect(() => {
    const el = rootRef.current;
    if (!el || typeof IntersectionObserver === "undefined") return;
    const io = new IntersectionObserver(([e]) => { visibleRef.current = e.isIntersecting; });
    io.observe(el);
    return () => io.disconnect();
  }, [ready]);

  useEffect(() => {
    let stopped = false;
    getServerPlayersAction(id).then((r) => {
      if (stopped) return;
      if (r.error) setLoadErr(r.error);
      else if (r.lists) setLists(r.lists);
    });
    return () => { stopped = true; };
  }, [id]);

  // Keep the online list live while the server runs. The page's LivePoller only
  // re-renders server components; it never re-runs the mount effect above, so
  // without this the list froze at page-load while the metrics tile kept
  // counting — two different player counts on one screen.
  // Skipped while a mutation is in flight so a poll can't clobber its fresher
  // result, while the browser tab is in the background, and while this panel is
  // hidden behind another tab.
  useEffect(() => {
    if (!running) return; // sleeping server: no RCON to poll, honest-empty is static
    let stopped = false;
    const tick = async () => {
      if (stopped || document.hidden || !visibleRef.current || busyRef.current) return;
      const r = await getServerPlayersAction(id);
      if (stopped || r.error || !r.lists) return; // transient blip: keep last known, don't blank the pane
      setLists(r.lists);
    };
    const t = setInterval(tick, PLAYERS_POLL_MS);
    return () => { stopped = true; clearInterval(t); };
  }, [id, running]);

  function mutate(
    fn: () => Promise<{ lists?: PlayerLists; error?: string }>,
    setErr: (e: string) => void,
  ) {
    setErr("");
    start(async () => {
      const r = await fn();
      if (r.error) setErr(r.error);
      else if (r.lists) setLists(r.lists);
    });
  }

  if (loadErr) {
    return (
      <p style={{ color: "var(--bad)", fontSize: 13 }} className="mono">
        Failed to load player data: {loadErr}
      </p>
    );
  }

  if (!lists) {
    return (
      <p className="mono" style={{ fontSize: 13, color: "var(--text-mute)" }}>
        Loading…
      </p>
    );
  }

  return (
    <div ref={rootRef} style={{ maxWidth: 640 }}>
      <PaneHead title="Players" sub={onlineSub(running, lists)} />

      {/* ---- Whitelist ---- */}
      <div style={{ marginBottom: 24 }}>
        <div className="divlabel">Whitelist</div>
        <Toggle
          on={lists.whitelistEnforced}
          label="Enforce whitelist"
          sub="Only listed players may join"
          onChange={(next) => mutate(() => setWhitelistEnforcedAction(id, next), setWlErr)}
        />
        <div style={{ marginTop: 12 }}>
          <ListSection
            heading="Whitelist players"
            addLabel="Player name"
            addPlaceholder="Player name"
            addAriaLabel="Add to whitelist"
            entries={lists.whitelist.map((e) => e.name)}
            renderEntry={(n) => n}
            rowActionLabel="Remove"
            rowAriaLabel={(n) => `Remove ${n}`}
            onAdd={(name) => mutate(() => setWhitelistEntryAction(id, name, true), setWlErr)}
            onRowAction={(name) => mutate(() => setWhitelistEntryAction(id, name, false), setWlErr)}
            busy={pending}
            addErr={wlErr}
          />
        </div>
      </div>

      {/* ---- Operators ---- */}
      <ListSection
        heading="Operators"
        addLabel="Player name"
        addPlaceholder="Player name"
        addAriaLabel="Add operator"
        entries={lists.ops.map((e) => e.name)}
        renderEntry={(n) => n}
        rowActionLabel="De-op"
        rowAriaLabel={(n) => `De-op ${n}`}
        onAdd={(name) => mutate(() => setOpEntryAction(id, name, true), setOpErr)}
        onRowAction={(name) => mutate(() => setOpEntryAction(id, name, false), setOpErr)}
        busy={pending}
        addErr={opErr}
      />

      {/* ---- Player bans ---- */}
      <ListSection
        heading="Player bans"
        addLabel="Player name"
        addPlaceholder="Player name"
        addAriaLabel="Ban player"
        reasonPlaceholder="Reason"
        entries={lists.banned.map((e) => `${e.name}${e.reason ? ` — ${e.reason}` : ""}`)}
        renderEntry={(n) => n}
        rowActionLabel="Pardon"
        rowAriaLabel={(n) => `Pardon ${n.split(" — ")[0]}`}
        onAdd={(name, reason) => mutate(() => setBanEntryAction(id, name, true, reason), setBanErr)}
        onRowAction={(entry) => {
          const name = entry.split(" — ")[0];
          mutate(() => setBanEntryAction(id, name, false, ""), setBanErr);
        }}
        busy={pending}
        addErr={banErr}
      />

      {/* ---- IP bans ---- */}
      <ListSection
        heading="IP bans"
        addLabel="IP address"
        addPlaceholder="e.g. 1.2.3.4"
        addAriaLabel="Ban IP"
        reasonPlaceholder="Reason"
        entries={lists.bannedIps.map((e) => `${e.ip}${e.reason ? ` — ${e.reason}` : ""}`)}
        renderEntry={(n) => n}
        rowActionLabel="Pardon"
        rowAriaLabel={(n) => `Pardon ${n.split(" — ")[0]}`}
        onAdd={(ip, reason) => mutate(() => setIpBanEntryAction(id, ip, true, reason), setIpErr)}
        onRowAction={(entry) => {
          const ip = entry.split(" — ")[0];
          mutate(() => setIpBanEntryAction(id, ip, false, ""), setIpErr);
        }}
        busy={pending}
        addErr={ipErr}
      />

      {/* ---- Online players ---- */}
      <div style={{ marginBottom: 24 }}>
        <div className="divlabel" style={{ display: "flex", alignItems: "center", gap: 10 }}>
          <span>Online</span>
          {running && (
            <Button
              disabled={pending}
              onClick={() => mutate(() => getServerPlayersAction(id), setOnlineErr)}
            >
              Refresh
            </Button>
          )}
        </div>

        <ScrollArea maxHeight={280}>
          {!running ? (
            <div className="rest" style={{ border: "2px solid var(--line)", background: "var(--surface)" }}>
              <GrassCube size={40} />
              <p>The server is offline. Start the server to see who&apos;s online.</p>
            </div>
          ) : lists.online.length === 0 ? (
            <p className="mono" style={{ fontSize: 13, color: "var(--text-mute)", margin: "0 0 12px" }}>
              No players online.
            </p>
          ) : (
            <div style={{ display: "grid", gap: 8 }}>
              {lists.online.map((name) => (
                <div className="lrow" key={name}>
                  <IconUsers size={18} className="lr-ico" />
                  <div className="lr-name">{name}</div>
                  <span className="lr-end">
                    <KickRow
                      name={name}
                      pending={pending}
                      onKick={(reason) => mutate(() => kickPlayerAction(id, name, reason), setOnlineErr)}
                    />
                  </span>
                </div>
              ))}
            </div>
          )}
        </ScrollArea>

        {onlineErr && (
          <p style={{ color: "var(--bad)", fontSize: 13, margin: "8px 0 0" }} className="mono">
            {onlineErr}
          </p>
        )}
      </div>
    </div>
  );
}

/** Inline kick row with an optional reason field. */
function KickRow({
  name,
  pending,
  onKick,
}: {
  name: string;
  pending: boolean;
  onKick: (reason: string) => void;
}) {
  const [reason, setReason] = useState("");
  return (
    <>
      <input
        className="field field--sm"
        type="text"
        value={reason}
        placeholder="Reason (optional)"
        onChange={(e) => setReason(e.target.value)}
        disabled={pending}
        style={{ width: 150 }}
        aria-label={`Kick reason for ${name}`}
      />
      <Button
        disabled={pending}
        variant="danger"
        aria-label={`Kick ${name}`}
        onClick={() => {
          onKick(reason.trim());
          setReason("");
        }}
      >
        Kick
      </Button>
    </>
  );
}
