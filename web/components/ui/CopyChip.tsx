"use client";
import { useEffect, useRef, useState } from "react";
import { IconCopy, IconCheck } from "@/components/icons";

// One-click copy for the server connect address (the single most copied string
// in the panel). preventDefault/stopPropagation so it stays usable inside the
// <Link>-wrapped server cards.
//
// Rendered as a plain <button className="chip chip-copy"> rather than the Chip
// primitive — Chip renders a <span>, but this element needs native button
// semantics (type, onClick with stopPropagation, keyboard activation).
export function CopyChip({ text }: { text: string }) {
  const [copied, setCopied] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => () => { if (timer.current) clearTimeout(timer.current); }, []);
  async function copy(e: React.MouseEvent) {
    e.preventDefault();
    e.stopPropagation();
    try { await navigator.clipboard.writeText(text); } catch { return; }
    setCopied(true);
    if (timer.current) clearTimeout(timer.current);
    timer.current = setTimeout(() => setCopied(false), 1500);
  }
  return (
    <button type="button" className="chip chip-copy" onClick={copy} aria-label={`Copy ${text}`}>
      <span className="mono">{text}</span>
      <span aria-hidden="true" className={`chip-copy-icon ${copied ? "cc-ok" : "cc-idle"}`}>
        {copied ? <><IconCheck size={16} /> copied</> : <IconCopy size={16} />}
      </span>
    </button>
  );
}
