"use client";
import { useEffect, useRef, useState } from "react";
import { adminServerLogsAction } from "@/app/actions";

const POLL_MS = 3000;
const MAX_LINES = 500;

// Read-only tail for admin forensics — no RCON input, mirrors Console.tsx's
// polling idiom (cursor ref, error-swallow) but adapted to the admin action's
// shape: adminServerLogsAction never throws, it returns { error } on failure
// (e.g. "Not allowed", "Could not load logs"), so a transient failure or a
// lost admin role just keeps the last known tail rather than clearing it.
export function AdminLogTail({ serverId }: { serverId: string }) {
  const [lines, setLines] = useState<string[]>([]);
  const [missing, setMissing] = useState(false);
  const cursor = useRef("");
  const preRef = useRef<HTMLPreElement>(null);

  useEffect(() => { if (preRef.current) preRef.current.scrollTop = preRef.current.scrollHeight; }, [lines]);

  useEffect(() => {
    let stop = false;
    const tick = async () => {
      try {
        const r = await adminServerLogsAction(serverId, cursor.current);
        if (stop) return;
        if (r.error) return; // transient failure or lost admin: keep last known tail
        cursor.current = r.cursor ?? "";
        setMissing(!!r.containerMissing);
        if (r.lines?.length) setLines((prev) => [...prev, ...r.lines!].slice(-MAX_LINES));
      } catch { /* transient poll errors: keep the last known tail */ }
    };
    tick();
    const t = setInterval(tick, POLL_MS);
    return () => { stop = true; clearInterval(t); };
  }, [serverId]);

  if (missing && lines.length === 0) {
    return <div className="mono" style={{ color: "var(--text-mute)" }}>No container — server has never started (or was deprovisioned).</div>;
  }
  return (
    <pre ref={preRef} className="block-2 mono fs-xs" style={{ padding: 12, maxHeight: 360, overflowY: "auto", whiteSpace: "pre-wrap" }}>
      {lines.length ? lines.join("\n") : "Waiting for log lines…"}
    </pre>
  );
}
