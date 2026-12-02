"use client";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useId,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { Button } from "./Button";
import { FieldLabel, FieldHint } from "./Field";
import { ModalBack, isTopmostModal } from "./ModalShell";

export type PromptOpts = {
  title: string;
  label?: string;
  initial?: string;
  confirmLabel?: string;
  placeholder?: string;
  /**
   * Returns an error message, or null when the value is fine. Gates the
   * confirm button and is shown under the field, live as the value changes.
   *
   * Required, not optional: an optional validator means a call site that
   * forgets to pass one silently accepts anything — worse than the
   * window.prompt this primitive replaces, since the old code at least
   * reported a rejection into a status line after the fact. Every real call
   * site has a validator to pass (entryNameError, for the file browser); make
   * the omission impossible to write rather than merely unlikely to happen.
   */
  validate: (value: string) => string | null;
};

type Req = { opts: PromptOpts; resolve: (v: string | null) => void };

const Ctx = createContext<(o: PromptOpts) => Promise<string | null>>(() =>
  Promise.resolve(null),
);

export const usePrompt = () => useContext(Ctx);

// Whole-branch review round 6 (H4, Important): same fix, same reasoning, as
// Confirm.tsx's own DismissCtx — see that file's comment. A New Folder/
// Rename/Copy prompt left open across a server switch is the identical
// hazard one level over: confirming it still creates/renames/copies on
// whichever server was current when the prompt opened, not the one now on
// screen.
const DismissCtx = createContext<() => void>(() => {});

export const usePromptDismissAll = () => useContext(DismissCtx);

export function PromptProvider({ children }: { children: ReactNode }) {
  const [stack, setStack] = useState<Req[]>([]);

  const prompt = useCallback(
    (opts: PromptOpts) =>
      new Promise<string | null>((resolve) => {
        setStack((s) => [...s, { opts, resolve }]);
      }),
    [],
  );

  // Resolves every pending request `null` — the SAME resolution a Cancel
  // click or Escape already produces — see Confirm.tsx's own dismissAll for
  // why resolving (not silently dropping) matters.
  const dismissAll = useCallback(() => {
    setStack((s) => {
      for (const req of s) req.resolve(null);
      return [];
    });
  }, []);

  const top = stack[stack.length - 1];

  const close = useCallback(
    (req: Req) => setStack((s) => s.filter((x) => x !== req)),
    [],
  );

  return (
    <Ctx.Provider value={prompt}>
      <DismissCtx.Provider value={dismissAll}>
        {children}
        {top && <Dialog key={stack.length} req={top} onClose={close} />}
      </DismissCtx.Provider>
    </Ctx.Provider>
  );
}

function Dialog({ req, onClose }: { req: Req; onClose: (r: Req) => void }) {
  const { opts } = req;

  const [value, setValue] = useState(opts.initial ?? "");

  const inputRef = useRef<HTMLInputElement>(null);
  const cancelRef = useRef<HTMLButtonElement>(null);
  const confirmRef = useRef<HTMLButtonElement>(null);
  const backRef = useRef<HTMLDivElement>(null);
  const titleId = useId();

  // Validated on every keystroke, not just on submit — this is the whole
  // point of the primitive: window.prompt has no field to validate WHILE it
  // is open, so the caller finds out only after the dialog has already
  // closed and the owner has stopped looking.
  const error = opts.validate(value);
  const ready = !error;

  function finish(result: boolean) {
    if (!result) {
      req.resolve(null);
      onClose(req);
      return;
    }
    // Belt-and-suspenders alongside the disabled confirm button: Enter is
    // handled by a separate keydown listener below, so it needs its own
    // guard against slipping an invalid value through.
    if (!ready) return;
    req.resolve(value);
    onClose(req);
  }

  // Auto-focus the field on mount, with the existing text selected — so
  // retyping a bad name (the common case: the owner is here because a
  // validator rejected something) is a single keystroke, not select-all-then-
  // type. Same 30ms defer as Confirm.tsx uses for its autofocus.
  useEffect(() => {
    const t = setTimeout(() => {
      inputRef.current?.focus();
      inputRef.current?.select();
    }, 30);
    return () => clearTimeout(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // Keyboard shortcuts: Escape = cancel (always), Enter = confirm (only when
  // valid). Re-subscribed every render (no dep array) so `ready`/`finish`
  // stay current — mirrors Confirm.tsx's Dialog.
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      // The top layer owns the key: Confirm.tsx mounts its own `.modal-back`
      // and its own window keydown listener, and — unlike window.prompt,
      // which blocked the JS thread — a Confirm can now render on top of a
      // still-open Prompt (FileBrowser.del()'s "Measuring…" gap, the
      // per-file overwrite confirm in uploadFiles()). Without this check,
      // one keypress reached both listeners: Enter deleted AND renamed,
      // Escape cancelled both. See ModalShell.tsx's isTopmostModal.
      if (!isTopmostModal(backRef.current)) return;
      if (e.key === "Escape") {
        finish(false);
        return;
      }
      if (
        e.key === "Enter" &&
        ready &&
        // Ignore Enter while focus sits on EITHER dialog button, not just
        // Confirm — that button's own click already handles Enter via the
        // browser's native activation. Excluding only the confirm button
        // left a race: focus Cancel, press Enter, and this shortcut used to
        // fire finish(true) with whatever text was in the field — an
        // unconfirmed create/rename — while the browser's own click on
        // Cancel was about to separately fire finish(false). Two
        // conflicting resolutions for one keypress, and the wrong one could
        // win. See Prompt.test.tsx "Enter on a focused Cancel button".
        document.activeElement !== confirmRef.current &&
        document.activeElement !== cancelRef.current
      ) {
        finish(true);
      }
    }
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  return (
    <ModalBack ref={backRef} labelledBy={titleId} onBackdropClick={() => finish(false)}>
      <h3 id={titleId} className="card-h">{opts.title}</h3>

      <FieldLabel>
        {opts.label ?? opts.title}
        <input
          ref={inputRef}
          className="field field--block"
          value={value}
          onChange={(e) => setValue(e.target.value)}
          placeholder={opts.placeholder}
          autoCapitalize="off"
          autoCorrect="off"
          spellCheck={false}
        />
      </FieldLabel>
      {error && <FieldHint tone="bad">{error}</FieldHint>}

      <div
        className="modal-acts"
        style={{
          display: "flex",
          gap: 10,
          marginTop: 20,
          justifyContent: "flex-end",
        }}
      >
        <Button ref={cancelRef} onClick={() => finish(false)}>
          Cancel
        </Button>
        <Button
          ref={confirmRef}
          variant="primary"
          disabled={!ready}
          onClick={() => finish(true)}
        >
          {opts.confirmLabel ?? "OK"}
        </Button>
      </div>
    </ModalBack>
  );
}
