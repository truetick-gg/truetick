"use client";
import { useEffect, useState, type CSSProperties } from "react";
import { Button } from "@/components/ui";
import { checkIcon, convertToIconPng, pngDataUrl, type FitMode, type IconCheck } from "@/lib/server-icon";
import { parseMotd, motdLineCount, type MotdSpan } from "@/lib/motd-render";

// ServerListCard: how the server looks in the Minecraft multiplayer list —
// preview (icon + MOTD), the state of the server-icon.png on disk, and an
// uploader that turns any image into the 64×64 PNG Minecraft requires
// (ADR-0080). The control-plane still validates every upload.

type Current =
  | { kind: "loading" }
  | { kind: "unknown" } // read failed: say nothing rather than guess
  | { kind: "absent" }
  | { kind: "ok"; url: string }
  | { kind: "bad"; check: Exclude<IconCheck, { kind: "ok" }> };

type Pending = { png: Uint8Array<ArrayBuffer>; url: string; srcW: number; srcH: number; file: File; mode: FitMode };

const REPLACE = "Choose an image to replace it.";

function badText(c: Exclude<IconCheck, { kind: "ok" }>): string {
  switch (c.kind) {
    case "not-png":
      return c.format === "unknown"
        ? `server-icon.png is not a PNG. Minecraft can't read it and falls back to the default icon. ${REPLACE}`
        : `server-icon.png is a ${c.format} file, not a PNG. Minecraft can't read it and falls back to the default icon. ${REPLACE}`;
    case "bad-png":
      return `server-icon.png isn't a valid PNG. Minecraft can't read it and falls back to the default icon. ${REPLACE}`;
    case "wrong-size":
      return `server-icon.png is ${c.width}×${c.height}. Minecraft only reads 64×64 and falls back to the default icon. ${REPLACE}`;
  }
}

// placeholderInfo picks the accessible label (and whether to draw it as
// "we don't know yet" rather than "this is what players see") for the
// preview slot when there is no icon image to show. Only "absent" and "bad"
// mean the server list actually shows the default icon; "loading" and
// "unknown" (a failed read) mean the panel hasn't found that out yet, so
// they must not be labelled "Default icon" — that reads as a fact we don't
// have.
function placeholderInfo(kind: Current["kind"]): { label: string; unresolved: boolean } {
  switch (kind) {
    case "loading":
      return { label: "Checking the icon…", unresolved: true };
    case "unknown":
      return { label: "Icon unknown", unresolved: true };
    default:
      return { label: "Default icon", unresolved: false };
  }
}

const SLEEP_NOTE = [
  "While the server sleeps, the list shows a sleep notice instead.",
  "While the server sleeps, line 2 shows a sleep notice.",
  "While the server sleeps, both lines stay and the sleep notice moves to the player-count tooltip.",
] as const;

function spanStyle(s: MotdSpan): CSSProperties {
  const deco = [s.underline && "underline", s.strike && "line-through"].filter(Boolean).join(" ");
  return {
    color: s.color,
    fontWeight: s.bold ? 700 : undefined,
    fontStyle: s.italic ? "italic" : undefined,
    textDecoration: deco || undefined,
  };
}

export function ServerListCard({ id, motd, running, onRestart }: { id: string; motd: string; running: boolean; onRestart: () => void }) {
  const [current, setCurrent] = useState<Current>({ kind: "loading" });
  const [pending, setPending] = useState<Pending | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [saved, setSaved] = useState<"running" | "asleep" | null>(null);
  const base = `/dashboard/servers/${encodeURIComponent(id)}`;

  useEffect(() => {
    let alive = true;
    const controller = new AbortController();
    (async () => {
      try {
        const res = await fetch(`${base}/files/download?path=server-icon.png`, { cache: "no-store", signal: controller.signal });
        if (!alive) return;
        // The download route never redirects; a redirected answer is whatever
        // page fetch() was sent to (the login page, for a dead session), never
        // the icon — so it says nothing about the file.
        if (res.redirected) return setCurrent({ kind: "unknown" });
        if (res.status === 404) return setCurrent({ kind: "absent" });
        if (!res.ok) return setCurrent({ kind: "unknown" });
        const bytes = new Uint8Array(await res.arrayBuffer());
        if (!alive) return;
        const check = checkIcon(bytes);
        setCurrent(check.kind === "ok" ? { kind: "ok", url: pngDataUrl(bytes) } : { kind: "bad", check });
      } catch (e) {
        if (alive && (e as { name?: string })?.name !== "AbortError") setCurrent({ kind: "unknown" });
      }
    })();
    return () => {
      alive = false;
      controller.abort();
    };
  }, [base]);

  async function convert(file: File, mode: FitMode) {
    setErr("");
    setSaved(null);
    try {
      const c = await convertToIconPng(file, mode);
      setPending({ ...c, url: pngDataUrl(c.png), file, mode });
    } catch {
      setErr("Couldn't read this image. Try a PNG or JPG.");
    }
  }

  async function save() {
    if (!pending) return;
    setBusy(true);
    setErr("");
    try {
      const res = await fetch(`${base}/server-icon`, { method: "POST", body: pending.png });
      if (!res.ok) {
        setErr((await res.text()) || "Upload failed");
        return;
      }
      setCurrent({ kind: "ok", url: pending.url });
      setPending(null);
      setSaved(running ? "running" : "asleep");
    } catch {
      setErr("Upload failed. Check your connection and try again.");
    } finally {
      setBusy(false);
    }
  }

  const lines = parseMotd(motd);
  const icon = pending?.url ?? (current.kind === "ok" ? current.url : null);
  const placeholder = placeholderInfo(current.kind);
  const mute: CSSProperties = { fontSize: 12, color: "var(--text-mute)", margin: 0 };

  return (
    <div style={{ display: "grid", gap: 10 }}>
      <div
        aria-label="Server list preview"
        style={{ display: "flex", gap: 10, alignItems: "flex-start", padding: 10, border: "1px solid var(--line)", borderRadius: 8, background: "var(--surface-sunken)" }}
      >
        {icon ? (
          <img src={icon} alt="Server icon" width={64} height={64} style={{ imageRendering: "pixelated", flex: "none" }} />
        ) : (
          <div
            role="img"
            aria-label={placeholder.label}
            style={{
              width: 64,
              height: 64,
              flex: "none",
              borderRadius: 4,
              background: placeholder.unresolved ? "transparent" : "var(--line)",
              border: placeholder.unresolved ? "1px dashed var(--line)" : undefined,
            }}
          />
        )}
        <div className="fs-sm" style={{ fontFamily: "var(--f-pixel)", lineHeight: "18px", minWidth: 0 }}>
          {lines.length === 0 ? (
            <span style={{ color: "var(--text-mute)" }}>No description set</span>
          ) : (
            lines.map((spans, i) => (
              <div key={i} style={{ whiteSpace: "pre", overflow: "hidden", textOverflow: "clip" }}>
                {spans.map((s, j) => <span key={j} style={spanStyle(s)}>{s.text}</span>)}
              </div>
            ))
          )}
        </div>
      </div>
      <p className="mono" style={mute}>
        Preview (approximate font). {SLEEP_NOTE[motdLineCount(motd)]}
      </p>

      {current.kind === "absent" && <p className="mono" style={mute}>No icon yet, so the server list shows the default one.</p>}
      {current.kind === "bad" && <p style={{ color: "var(--bad)", margin: 0 }}>{badText(current.check)}</p>}

      <div style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
        <input
          type="file"
          accept="image/*"
          aria-label="Choose image"
          className="mono"
          disabled={busy}
          onChange={(e) => {
            const f = e.target.files?.[0];
            if (f) void convert(f, "fit");
            e.target.value = "";
          }}
        />
      </div>
      <p className="mono" style={mute}>Any PNG, JPG, WebP or GIF. We convert it to a 64×64 PNG.</p>

      {pending && (
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          {pending.srcW !== pending.srcH && (
            <>
              <Button aria-pressed={pending.mode === "fit"} disabled={busy} onClick={() => void convert(pending.file, "fit")}>Fit</Button>
              <Button aria-pressed={pending.mode === "fill"} disabled={busy} onClick={() => void convert(pending.file, "fill")}>Fill</Button>
            </>
          )}
          <Button variant="primary" busy={busy} onClick={() => void save()}>Save icon</Button>
          <Button variant="ghost" disabled={busy} onClick={() => setPending(null)}>Cancel</Button>
        </div>
      )}

      {err && <p style={{ color: "var(--bad)", margin: 0 }}>{err}</p>}
      {saved === "asleep" && <p style={{ color: "var(--good)", margin: 0 }}>Saved.</p>}
      {saved === "running" && (
        <div style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
          <p style={{ color: "var(--good)", margin: 0 }}>Saved. Players see it after a restart.</p>
          <Button onClick={onRestart}>Restart now</Button>
        </div>
      )}
    </div>
  );
}
