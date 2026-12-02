"use client";
import { useEffect, useRef, useState } from "react";

// A "?" that carries a qualifier the number itself doesn't need on screen.
// Deliberately a BUTTON and not a title attribute: a title is unreachable by
// keyboard, invisible on touch, and cannot be read by anyone who doesn't
// already suspect there is something to hover.
export function InfoPopover({ label, text }: { label: string; text: string }) {
  const [open, setOpen] = useState(false);
  const box = useRef<HTMLSpanElement>(null);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") setOpen(false); };
    const onDown = (e: MouseEvent) => {
      if (box.current && !box.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("mousedown", onDown);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("mousedown", onDown);
    };
  }, [open]);

  return (
    <span className="info-pop" ref={box}>
      <button type="button" aria-label={label} aria-expanded={open} onClick={() => setOpen((v) => !v)}>?</button>
      {open && <span className="info-pop-panel mono" role="note">{text}</span>}
    </span>
  );
}
