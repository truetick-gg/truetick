"use client";
import { useState, useEffect, useRef } from "react";
import { IconMenu, IconClose } from "@/components/icons";
import { FREE_PLAN_ENDED } from "@/lib/pricing";

// Log in first: at ≤600px it lives only in this menu, and it is what a
// returning visitor opens the menu for (UI/UX audit 2026-09-23).
const LINKS: [string, string][] = [
  ["/login", "Log in"],
  ["/#panel", "Features"], ["/pricing", "Pricing"], ["/free", "Free"], ["/minecraft-server-cost", "Calculator"],
  ["/guides", "Guides"], ["/help", "Help"], ["/compare", "Compare"], ["/benchmarks", "Benchmarks"],
  ["/help/import-world", "Migration"], ["/#faq", "FAQ"], ["/developers", "Developers"],
  ["https://docs.truetick.gg", "Docs"], ["/blog", "Blog"], ["/status", "Status"],
];

// Burger menu for ≤1200px where .nav-links is hidden. Plain anchors: section
// links must use native hash scrolling (scroll-margin handles the sticky nav).
export function MobileNav() {
  const [open, setOpen] = useState(false);
  const wrapRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") setOpen(false); };
    const onPointer = (e: PointerEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("pointerdown", onPointer);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("pointerdown", onPointer);
    };
  }, [open]);

  return (
    <div className="nav-burger-wrap" ref={wrapRef}>
      <button type="button" className="btn btn-ghost nav-burger" aria-label="Menu"
        aria-expanded={open} onClick={() => setOpen(o => !o)}>
        {open ? <IconClose size={20} /> : <IconMenu size={20} />}
      </button>
      {open && (
        <div className="nav-burger-menu mono">
          {LINKS.filter(([href]) => !(FREE_PLAN_ENDED && href === "/free")).map(([href, label]) => (
            <a key={href} href={href} onClick={() => setOpen(false)}>{label}</a>
          ))}
        </div>
      )}
    </div>
  );
}
