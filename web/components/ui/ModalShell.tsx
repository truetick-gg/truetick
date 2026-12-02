import { forwardRef, useEffect, type KeyboardEvent, type ReactNode } from "react";
import { Card } from "./Card";

// Shared outer chrome for a modal dialog: full-bleed backdrop + centered
// card, with clicks inside the card kept from bubbling to the backdrop —
// otherwise every click anywhere in the dialog (including the confirm
// button itself) would also fire the backdrop's cancel.
//
// Confirm.tsx and Prompt.tsx diverge a lot in their content — title/icon/
// body/consequences/requireText/busy-run vs. a single live-validated field —
// but this wrapper is byte-for-byte identical between them, so it lives once
// rather than as two copies that can drift apart.
//
// Forwards a ref to the `.modal-back` element itself so a caller can pass it
// to isTopmostModal below — Confirm.tsx and Prompt.tsx each run their own
// window keydown listener, and each provider can have a dialog mounted at
// the same time (a Prompt left open while a Confirm renders on top of it,
// e.g. FileBrowser.del()'s "Measuring…" gap). Without knowing which one is
// visually on top, both listeners react to the same keypress.
export const ModalBack = forwardRef<
  HTMLDivElement,
  {
    onBackdropClick: () => void;
    /** id of the element that names the dialog (its title). */
    labelledBy?: string;
    children: ReactNode;
  }
>(function ModalBack({ onBackdropClick, labelledBy, children }, ref) {
  // Dialog semantics, Tab kept inside, focus handed back on close (UI/UX audit
  // 2026-09-23): every destructive action goes through this shell, and it had
  // none of the three — Tab walked into the page behind it.
  useEffect(() => {
    const opener = document.activeElement as HTMLElement | null;
    return () => { if (opener && opener !== document.body && document.contains(opener)) opener.focus(); };
  }, []);
  function trapTab(e: KeyboardEvent<HTMLDivElement>) {
    if (e.key !== "Tab") return;
    const items = Array.from(e.currentTarget.querySelectorAll<HTMLElement>(FOCUSABLE));
    if (!items.length) { e.preventDefault(); return; } // busy: every control disabled
    const first = items[0], last = items[items.length - 1];
    if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  }
  return (
    <div ref={ref} className="modal-back" onClick={onBackdropClick}>
      <Card className="modal" style={{ padding: 24 }} onClick={(e) => e.stopPropagation()}
        role="dialog" aria-modal="true" aria-labelledby={labelledBy} onKeyDown={trapTab} tabIndex={-1}>
        {children}
      </Card>
    </div>
  );
});

// The one place the "top layer owns the key" rule lives (FileBrowser.tsx's
// Expand-mode Escape handler states the same rule in a comment, for the same
// reason, against a different pair of layers — a `.modal-back` dialog and a
// FileRowMenu `[role="menu"]`). `.modal-back` has no z-index tiering between
// instances (components.css: every one is z-index: 200), so with two mounted
// at once the later one in DOM order is the one actually painted on top —
// query live at keydown time, not a value captured at mount, since which
// dialog is topmost can change after this one opened.
//
// Assumption worth knowing before you extend this: DOM order here is fixed by
// provider nesting, not by which dialog opened last. ConfirmProvider wraps
// PromptProvider and renders `{children}` before its own dialog, so a Confirm
// is always last — which is correct for every path that exists today, because
// the only way two dialogs coexist is a Prompt already open when a Confirm
// arrives (a Confirm's own backdrop blocks the clicks that would open a
// Prompt). Open a Prompt from inside a Confirm's `run:` callback while that
// Confirm is still showing and this returns the wrong answer: the Prompt would
// be painted on top but judged not-topmost, and its Enter would go nowhere.
const FOCUSABLE = 'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

export function isTopmostModal(el: HTMLElement | null): boolean {
  if (!el) return false;
  const backs = document.querySelectorAll(".modal-back");
  return backs.length > 0 && backs[backs.length - 1] === el;
}
