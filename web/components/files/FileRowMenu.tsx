"use client";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

// This component is inside a server-rendered page, so React renders it on the
// server too — where useLayoutEffect logs a warning, because there is no layout
// to read. In the browser it has to stay a LAYOUT effect: it measures the
// trigger and the popover and moves the popover, and doing that after paint
// would show the menu at the wrong place for one frame. So: layout effect in
// the browser, plain effect on the server (where neither ever runs).
const useIsoLayoutEffect = typeof window !== "undefined" ? useLayoutEffect : useEffect;

export type MenuItem = {
  label: string;
  onSelect: () => void;
  /** Renders as a link instead of a button — the browser owns the download. */
  href?: string;
  danger?: boolean;
};

// Where a fixed popover of `popHeight` should sit for a trigger at `trigger`.
// Hanging below the trigger is the default; a row at the bottom of the window
// would push the popover off-screen, and a FIXED element cannot be scrolled
// into view (a scroll closes it), so it flips above the trigger instead, and
// clamps to the viewport when it fits on neither side. popHeight is 0 on the
// first layout pass, before the popover has mounted — keep the anchor rather
// than guess a height, or every menu moves.
export function menuTop(
  trigger: { top: number; bottom: number },
  popHeight: number,
  viewportH: number,
  gap = 8,
): number {
  if (popHeight <= 0) return trigger.bottom;
  if (trigger.bottom + popHeight <= viewportH - gap) return trigger.bottom;
  const above = trigger.top - popHeight;
  if (above >= gap) return above;
  return Math.max(gap, viewportH - popHeight - gap);
}

// One row's actions, collapsed behind a single control. The row used to carry
// Download / Rename / Copy / Delete inline, which wrapped on narrow widths and
// left the file name only 60% of the row.
//
// The popover portals into document.body instead of rendering inline in the
// row: the row lives inside <ul style={{ overflow: "auto" }}>, and an
// overflow:auto ancestor clips absolutely-positioned descendants whose
// containing block is nested inside it — z-index cannot undo that clip. A
// fixed-position element portaled to document.body escapes the ancestor
// entirely. Its position is measured from the trigger button when the menu
// opens; a fixed element does not track its trigger as the page scrolls, so
// rather than drifting away from the row it was opened for, a scroll
// (listened on the capture phase, so scrolls inside the list are seen — a
// scroll on <ul> does not bubble to window) or a viewport resize closes the
// menu outright.
//
// Portalling to the end of document.body also takes the items OUT of the
// row's tab order: Tab from the trigger lands on the next row's trigger, not
// on Rename. role="menu"/role="menuitem" assert keyboard navigability, so the
// menu implements it — focus moves into the popover on open, arrows/Home/End
// walk it, and focus returns to the trigger when it closes.
export function FileRowMenu({ label, items, disabled = false }: { label: string; items: MenuItem[]; disabled?: boolean }) {
  const [open, setOpen] = useState(false);
  // `anchor` is the trigger's measured rect (set once per open); `top` is where
  // the popover actually lands, which needs the popover's own height and so can
  // only be settled after it has mounted.
  const [anchor, setAnchor] = useState<{ top: number; bottom: number; right: number } | null>(null);
  const [top, setTop] = useState(0);
  const btnRef = useRef<HTMLButtonElement>(null);
  const popRef = useRef<HTMLDivElement>(null);

  useIsoLayoutEffect(() => {
    if (!open) { setAnchor(null); return; }
    const rect = btnRef.current?.getBoundingClientRect();
    if (!rect) return;
    // Right-aligned to the trigger's right edge, same as the old
    // `position:absolute; right:0` look — expressed as a viewport-relative
    // `right` offset so we don't need the popover's own width up front.
    setAnchor({ top: rect.top, bottom: rect.bottom, right: window.innerWidth - rect.right });
    setTop(rect.bottom);
  }, [open]);

  // Second pass, once the popover exists and can be measured. Depends on
  // `anchor` only (not `top`), so it runs once per open and cannot loop.
  useIsoLayoutEffect(() => {
    if (!anchor || !popRef.current) return;
    setTop(menuTop(anchor, popRef.current.offsetHeight, window.innerHeight));
  }, [anchor]);

  // Focus the first item once the popover is on screen. Without this, opening
  // the menu leaves focus on the trigger and the items are unreachable.
  useEffect(() => {
    if (!anchor) return;
    popRef.current?.querySelector<HTMLElement>('[role="menuitem"]')?.focus();
  }, [anchor]);

  function close(restoreFocus: boolean) {
    setOpen(false);
    if (restoreFocus) btnRef.current?.focus();
  }

  // A mutation elsewhere (delete measuring, a bulk delete, an upload loop)
  // can start WHILE this menu happens to already be open — disabling the
  // trigger alone would not reach items already rendered in an open popover.
  // Force it closed the instant `disabled` flips true, same as any other
  // "something outside changed, this popover is no longer valid" case
  // (scroll/resize above).
  useEffect(() => {
    if (disabled && open) close(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [disabled]);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") close(true); };
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node;
      // The popover is portaled out of the wrapper div, so the outside-click
      // check has to know about both the trigger AND the (now detached)
      // popover — checking only the wrapper would close the menu on its own
      // items the instant they're clicked.
      if (btnRef.current?.contains(t) || popRef.current?.contains(t)) return;
      // No focus restore here: the owner is already reaching somewhere else,
      // and yanking focus back to a row would fight that.
      close(false);
    };
    const onClose = () => close(false);
    window.addEventListener("keydown", onKey);
    window.addEventListener("mousedown", onDown);
    window.addEventListener("scroll", onClose, true);
    window.addEventListener("resize", onClose);
    return () => {
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("mousedown", onDown);
      window.removeEventListener("scroll", onClose, true);
      window.removeEventListener("resize", onClose);
    };
  }, [open]);

  // Arrow-key navigation inside the popover. Focus is already in there, so the
  // keys are taken on the popover itself rather than from a window listener.
  function onMenuKey(e: React.KeyboardEvent<HTMLDivElement>) {
    const nodes = Array.from(popRef.current?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? []);
    if (nodes.length === 0) return;
    const i = nodes.indexOf(document.activeElement as HTMLElement);
    let next: number | null = null;
    if (e.key === "ArrowDown") next = i < 0 ? 0 : (i + 1) % nodes.length;
    else if (e.key === "ArrowUp") next = i <= 0 ? nodes.length - 1 : i - 1;
    else if (e.key === "Home") next = 0;
    else if (e.key === "End") next = nodes.length - 1;
    if (next === null) return;
    e.preventDefault();
    nodes[next].focus();
  }

  return (
    <div className="fm-menu" style={{ marginLeft: "auto", position: "relative" }}>
      <button
        ref={btnRef}
        className="mono fm-menu-btn"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={`Actions for ${label}`}
        disabled={disabled}
        onClick={() => (open ? close(true) : setOpen(true))}
      >
        ⋯
      </button>
      {open && anchor && typeof document !== "undefined" && createPortal(
        <div ref={popRef} className="fm-menu-pop" role="menu" onKeyDown={onMenuKey}
             style={{ position: "fixed", top, right: anchor.right }}>
          {items.map(it =>
            it.href ? (
              <a key={it.label} role="menuitem" className="mono fm-menu-item" href={it.href}
                 onClick={() => close(true)}>
                {it.label}
              </a>
            ) : (
              <button key={it.label} role="menuitem"
                className={"mono fm-menu-item" + (it.danger ? " danger" : "")}
                onClick={() => { close(true); it.onSelect(); }}>
                {it.label}
              </button>
            ),
          )}
        </div>,
        document.body,
      )}
    </div>
  );
}
