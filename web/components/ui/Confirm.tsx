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
import { FieldLabel } from "./Field";
import { ModalBack, isTopmostModal } from "./ModalShell";
import { IconClose, IconCheck, IconAlert } from "@/components/icons";

export type ConfirmOpts = {
  tone?: "default" | "danger";
  /** Pass a rendered icon element, e.g. <IconTrash size={16}/> */
  icon?: ReactNode;
  title: string;
  body?: string;
  consequences?: string[];
  /**
   * Disclosures that aren't part of what the action does — money it doesn't
   * give back, a figure that couldn't be loaded. Listed after `consequences`
   * with a warn mark: in the default tone every consequence gets a green check,
   * and a caveat under a green check reads as good news.
   */
  caveats?: string[];
  /** User must type this exact string before the confirm button is enabled. */
  requireText?: string;
  confirmLabel?: string;
  cancelLabel?: string;
  busyLabel?: string;
  /**
   * When set: clicking confirm shows busy state until this promise settles.
   * On rejection, error message is shown inside the modal (modal stays open).
   * On resolution, modal closes and resolves true.
   */
  run?: () => Promise<void>;
};

type Req = { opts: ConfirmOpts; resolve: (b: boolean) => void };

const Ctx = createContext<(o: ConfirmOpts) => Promise<boolean>>(() =>
  Promise.resolve(false),
);

export const useConfirm = () => useContext(Ctx);

// Whole-branch review round 6 (H4, Important): this provider lives ABOVE
// FileBrowser (wrapping the whole tree), and nothing dismissed its stack on
// an id change before this — a rename dialog (or any other confirm) opened
// while looking at server A stayed open, fully interactive, over server B's
// now-current list after a switch. Confirming it still mutated server A
// (every dialog's `run`/caller closure is frozen on whichever id was current
// when it opened), reachable via browser Back/Forward and keyboard
// navigation, not just a stray click. A SEPARATE context (not a change to
// `Ctx`'s own value shape) so every existing `useConfirm()` call site keeps
// working unchanged — this is additive, not a breaking change to the
// primitive every mutation hook in this codebase already depends on.
const DismissCtx = createContext<() => void>(() => {});

export const useConfirmDismissAll = () => useContext(DismissCtx);

export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [stack, setStack] = useState<Req[]>([]);

  const confirm = useCallback(
    (opts: ConfirmOpts) =>
      new Promise<boolean>((resolve) => {
        setStack((s) => [...s, { opts, resolve }]);
      }),
    [],
  );

  // Resolves every pending request `false` — the SAME resolution a Cancel
  // click or Escape already produces — rather than just clearing the stack
  // silently. Silently dropping them would leave whatever `await confirm(…)`
  // call is still awaiting each one hanging forever (a leaked promise); every
  // caller's OWN decline path (confirmOverwrite returning, rename()'s early
  // return, del()'s `if (!ok) return`, …) already exists and is exactly
  // right for "this question no longer applies" — resolving false routes a
  // dismissal through that same, already-tested path instead of inventing a
  // third outcome no caller has ever had to handle.
  //
  // ⚠️ One shape this does NOT cover, dormant today: a dialog opened with
  // `run:` executes its action INSIDE finish(true), so dismissing it mid-flight
  // resolves the caller's promise false while that action runs to completion —
  // the caller takes its decline branch for a mutation that actually happened.
  // Unreachable right now only because every `run:` confirm (ApiKeysPanel,
  // WalletTopUp, ConfirmDemo) lives on a route that cannot be mounted beside a
  // switching server pane. It stops being unreachable the first time a dialog
  // on the server-detail page adopts `run:`. If you are adding one there:
  // either skip a busy top-of-stack here, or give dismissal its own outcome
  // instead of borrowing decline.
  const dismissAll = useCallback(() => {
    setStack((s) => {
      for (const req of s) req.resolve(false);
      return [];
    });
  }, []);

  const top = stack[stack.length - 1];

  const close = useCallback(
    (req: Req) => setStack((s) => s.filter((x) => x !== req)),
    [],
  );

  return (
    <Ctx.Provider value={confirm}>
      <DismissCtx.Provider value={dismissAll}>
        {children}
        {top && <Dialog key={stack.length} req={top} onClose={close} />}
      </DismissCtx.Provider>
    </Ctx.Provider>
  );
}

function Dialog({
  req,
  onClose,
}: {
  req: Req;
  onClose: (r: Req) => void;
}) {
  const { opts } = req;
  const danger = opts.tone === "danger";
  const needText = !!opts.requireText;

  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  // Use a raw input ref for requireText case — avoids needing Field to forwardRef.
  const inputRef = useRef<HTMLInputElement>(null);
  const cancelRef = useRef<HTMLButtonElement>(null);
  const confirmRef = useRef<HTMLButtonElement>(null);
  const backRef = useRef<HTMLDivElement>(null);
  const titleId = useId();

  const ready = !needText || text === opts.requireText;

  async function finish(result: boolean) {
    if (!result) {
      req.resolve(false);
      onClose(req);
      return;
    }
    if (opts.run) {
      setBusy(true);
      setErr("");
      try {
        await opts.run();
      } catch (e: any) {
        setBusy(false);
        setErr(e?.message ?? "Something went wrong");
        return;
      }
    }
    req.resolve(true);
    onClose(req);
  }

  // Auto-focus on mount: the text input if requireText; otherwise Cancel for a
  // danger dialog (a reflexive Enter/Space must not stop or delete anything —
  // UI/UX audit 2026-09-23) and Confirm for a default one.
  useEffect(() => {
    const t = setTimeout(() => {
      if (needText) {
        inputRef.current?.focus();
      } else if (danger) {
        cancelRef.current?.focus();
      } else {
        confirmRef.current?.focus();
      }
    }, 30);
    return () => clearTimeout(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // Keyboard shortcuts: Escape = cancel, Enter = confirm (when ready).
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      // The top layer owns the key: Prompt.tsx mounts its own `.modal-back`
      // and its own window keydown listener, and — unlike window.prompt,
      // which blocked the JS thread — a Prompt can now be left open while
      // this Confirm renders on top of it (FileBrowser.del()'s "Measuring…"
      // gap, the per-file overwrite confirm in uploadFiles()). Without this
      // check, one keypress reached both listeners: Enter deleted AND
      // renamed, Escape cancelled both. See ModalShell.tsx's
      // isTopmostModal.
      if (!isTopmostModal(backRef.current)) return;
      if (e.key === "Escape" && !busy) {
        finish(false);
        return;
      }
      if (
        e.key === "Enter" &&
        // A danger dialog is confirmed only by activating its button: with
        // focus on the body (a click on the dialog text), the window shortcut
        // used to stop or delete on a reflexive Enter.
        !(danger && !needText) &&
        ready &&
        !busy &&
        // Ignore Enter while focus sits on EITHER dialog button, not just
        // Confirm — that button's own click already handles Enter via the
        // browser's native activation. Excluding only the confirm button
        // left a race: focus Cancel, press Enter, and this shortcut fires
        // finish(true) while the browser's own click on Cancel is about to
        // separately fire finish(false) — two conflicting resolutions for
        // one keypress. See Confirm.test.tsx "Enter on a focused Cancel
        // button".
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
    <ModalBack ref={backRef} labelledBy={titleId} onBackdropClick={() => !busy && finish(false)}>
      <h3
        id={titleId}
        className="card-h"
        style={{ color: danger ? "var(--bad)" : "var(--text)" }}
      >
        {opts.icon && (
          <span className={"ico-sq" + (danger ? " danger" : "")}>
            {opts.icon}
          </span>
        )}
        {opts.title}
      </h3>

      {opts.body && (
        <p className="mono fs-sm"
          style={{
            color: "var(--text-dim)",
            marginTop: 12,
            lineHeight: 1.6,
          }}>
          {opts.body}
        </p>
      )}

      {opts.consequences?.length ? (
        <ul className="consequences">
          {opts.consequences.map((c, i) => (
            <li key={i}>
              <span
                className="cbul"
                style={{ color: danger ? "var(--bad)" : "var(--grass)" }}
              >
                {danger ? <IconClose size={13} /> : <IconCheck size={13} />}
              </span>
              {c}
            </li>
          ))}
        </ul>
      ) : null}

      {opts.caveats?.length ? (
        <ul className="consequences caveats">
          {opts.caveats.map((c, i) => (
            <li key={i}>
              <span className="cbul" style={{ color: "var(--warn)" }}>
                <IconAlert size={13} />
              </span>
              {c}
            </li>
          ))}
        </ul>
      ) : null}

      {needText && (
        <FieldLabel>
          Type <b style={{ color: "var(--text)" }}>{opts.requireText}</b> to
          confirm
          {/*
           * Raw <input> here (not <Field>) so we can attach a ref for autofocus
           * without needing to add forwardRef to the Field component.
           * The same classes are applied manually.
           */}
          <input
            ref={inputRef}
            className="field field--block"
            value={text}
            disabled={busy}
            onChange={(e) => setText(e.target.value)}
            placeholder={opts.requireText}
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
          />
        </FieldLabel>
      )}

      {err && (
        <p
          role="alert" className="mono fs-xs"
          style={{ color: "var(--bad)", marginTop: 10 }}>
          {err}
        </p>
      )}

      <div
        className="modal-acts"
        style={{
          display: "flex",
          gap: 10,
          marginTop: 20,
          justifyContent: "flex-end",
        }}
      >
        <Button ref={cancelRef} onClick={() => finish(false)} disabled={busy}>
          {opts.cancelLabel ?? "Cancel"}
        </Button>
        <Button
          ref={confirmRef}
          variant={danger ? "danger" : "primary"}
          disabled={!ready || busy}
          busy={busy}
          busyLabel={opts.busyLabel ?? "Working…"}
          onClick={() => finish(true)}
        >
          {opts.confirmLabel ?? "Confirm"}
        </Button>
      </div>
    </ModalBack>
  );
}
