import { describe, it, expect } from "vitest";
import { render, screen, fireEvent, act, waitFor } from "@testing-library/react";
import { ConfirmProvider, useConfirm, PromptProvider, usePrompt } from "@/components/ui";

// Prompt.tsx and Confirm.tsx each register their own unconditional window
// keydown listener while mounted, from two separate providers. This mirrors
// production nesting exactly — web/app/dashboard/layout.tsx:
//   <ConfirmRoot><PromptRoot>{children}</PromptRoot></ConfirmRoot>
// ConfirmProvider is the OUTER provider, so its dialog is appended to the DOM
// AFTER PromptProvider's whole subtree (including the prompt's own dialog),
// and both share the same z-index (components.css: `.modal-back { z-index:
// 200 }`) — with no tiering between instances, the later one in DOM order is
// the one actually painted on top, regardless of which opened first.
//
// Before this branch, window.prompt() blocked the JS thread, so a pending
// confirm() could never render while a name prompt was open — the two
// dialogs were never reachable at once. FileBrowser's del()/bulkDelete()
// (the "Measuring…" gap before statPathAction resolves) and uploadFiles()
// (the per-file "Overwrite X?" confirm inside the upload loop) now await
// real async gaps, so a Confirm can open while a Prompt from an unrelated
// action (e.g. a row's Rename) is still on screen. Without a "who is
// topmost" check, one keypress reached both listeners at once: Enter could
// both confirm the delete AND resolve the still-open rename prompt with
// whatever text happened to be in its field; Escape cancelled both.
function Harness({
  onPromptResult,
  onConfirmResult,
}: {
  onPromptResult: (v: string | null) => void;
  onConfirmResult: (v: boolean) => void;
}) {
  const prompt = usePrompt();
  const confirm = useConfirm();
  return (
    <>
      <button
        onClick={async () =>
          onPromptResult(await prompt({ title: "Rename item", validate: () => null }))
        }
      >
        open prompt
      </button>
      <button
        onClick={async () =>
          onConfirmResult(await confirm({ title: "Delete item?", confirmLabel: "Delete" }))
        }
      >
        open confirm
      </button>
    </>
  );
}

function setup() {
  const promptResults: (string | null)[] = [];
  const confirmResults: boolean[] = [];
  render(
    <ConfirmProvider>
      <PromptProvider>
        <Harness
          onPromptResult={(v) => promptResults.push(v)}
          onConfirmResult={(v) => confirmResults.push(v)}
        />
      </PromptProvider>
    </ConfirmProvider>,
  );
  return { promptResults, confirmResults };
}

async function openBoth() {
  const { promptResults, confirmResults } = setup();
  fireEvent.click(screen.getByText("open prompt"));
  // Prompt's dialog shows the title twice (h3 heading, and again as the
  // field's label, since no separate `label` was passed) — query by heading
  // role to avoid an ambiguous match.
  await screen.findByRole("heading", { name: "Rename item" });
  fireEvent.click(screen.getByText("open confirm"));
  await screen.findByRole("heading", { name: "Delete item?" });
  return { promptResults, confirmResults };
}

describe("modal stacking — which dialog owns a keypress when both are mounted", () => {
  it("Enter resolves only the topmost dialog (Confirm, opened on top of an open Prompt)", async () => {
    const { promptResults, confirmResults } = await openBoth();

    act(() => {
      fireEvent.keyDown(window, { key: "Enter" });
    });

    await waitFor(() => expect(confirmResults).toEqual([true]));
    // The Prompt's promise never resolved — the same keypress must not have
    // also confirmed it with whatever text sat in its field.
    expect(promptResults).toEqual([]);
  });

  it("Escape cancels only the topmost dialog (Confirm), leaving the Prompt open", async () => {
    const { promptResults, confirmResults } = await openBoth();

    act(() => {
      fireEvent.keyDown(window, { key: "Escape" });
    });

    await waitFor(() => expect(confirmResults).toEqual([false]));
    expect(promptResults).toEqual([]);
    // The Prompt dialog is still on screen — Escape must not have also
    // dismissed it as a side effect of cancelling the Confirm on top.
    expect(screen.getByRole("heading", { name: "Rename item" })).toBeTruthy();
  });
});
