import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({ entries: [{ name: "hazelffa.sk", isDir: false, size: 12 }] })),
  readFileAction: vi.fn(async () => ({ content: "" })),
  // writeFileAction is Save's own call (FileEditor.tsx) — kept mocked here
  // only because the module still needs the export; "New File" below no
  // longer calls it (S2b-2c Task 3: it calls createFileAction, CreateFile's
  // exclusive-create wrapper, instead).
  writeFileAction: vi.fn(async () => ({ ok: true })),
  createFileAction: vi.fn(async () => ({ ok: true })),
  deleteFileAction: vi.fn(async () => ({ ok: true })),
  renameFileAction: vi.fn(async () => ({ ok: true })),
  mkdirAction: vi.fn(async () => ({ ok: true })),
  copyFileAction: vi.fn(async () => ({ ok: true })),
}));

import { FileBrowser } from "@/components/FileBrowser";
import { ConfirmProvider, PromptProvider } from "@/components/ui";
import * as actions from "@/app/actions";

// Prod incident (firsmp, 2026-07-27): the file browser offered no way to
// CREATE a file, so the owner pasted a Skript body into the "New folder"
// prompt. The name went through as a PATH and mkdir built
// scripts/hazelffa.sk/<script text as a folder name> — the script they thought
// they had written did not exist. Two things are asserted here: a path-shaped
// or multi-line name never reaches the server action, and creating a file is
// possible at all.
//
// Task 2 (this file) moves the four name inputs — New File, New Folder,
// Rename, Copy — off window.prompt and onto usePrompt (Task 1,
// components/ui/Prompt.tsx): a real modal whose `validate` gates the confirm
// button and shows the reason under the field WHILE it is open. This is a
// rewrite against that new implementation, asserting the SAME property the
// old suite did — a path-shaped or multi-line name never reaches the server
// action — through the modal instead of a mocked window.prompt.
function renderBrowser() {
  return render(
    <ConfirmProvider>
      <PromptProvider>
        <FileBrowser id="srv1" />
      </PromptProvider>
    </ConfirmProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
});

// The modal's field is a real single-line <input>. Like any such input (this
// one included — HTML's value-sanitization algorithm, which jsdom
// implements), it cannot hold an embedded "\n" at all: assign one
// programmatically and it is stripped before any onChange ever sees it —
// verified directly against this project's jsdom (25.x): `el.value =
// "a\nb"` yields "ab". That is a strict improvement over window.prompt
// (whose test-only stub could hand back a raw multi-line string that never
// touches a real widget) but it means "\n" specifically can no longer be
// used to exercise the guard THROUGH the modal — the widget forecloses it
// before entryNameError ever runs.
//
// A tab survives that same sanitization ("\t" is not part of the
// carriage-return/line-feed set it strips — verified the same way), and a
// pasted, tab-indented script body is exactly as realistic an incident
// shape as a newline-indented one. entryNameError treats "\r\n\t" as one
// guard with one message ("line breaks or tabs"), so a tab-indented paste
// exercises the identical code path and copy a stray newline would have.
const scriptBodyPaste = "hazelffa.sk\tevery 15 seconds:\tloop blocks between a and b:";

function promptField(label: string) {
  return screen.getByLabelText(label) as HTMLInputElement;
}

// Rename/Copy live behind the row's "⋯" menu (FileRowMenu), not a toolbar
// button — open it and pick the item before the usePrompt modal appears.
async function openRowMenu(itemLabel: string, fileLabel = "hazelffa.sk") {
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: `Actions for ${fileLabel}` }));
  });
  await act(async () => {
    fireEvent.click(screen.getByRole("menuitem", { name: itemLabel }));
  });
}

describe("FileBrowser name guard", () => {
  it("refuses a folder name containing a separator", async () => {
    renderBrowser();
    await act(async () => { fireEvent.click(screen.getByText("New Folder")); });
    await act(async () => {
      fireEvent.change(promptField("Folder name"), { target: { value: "scripts/hazelffa.sk" } });
    });
    const createBtn = screen.getByRole("button", { name: "Create" });
    expect(createBtn).toBeDisabled();
    // A disabled button dispatches no click handler call in the DOM at all —
    // unlike window.prompt, which would already have handed the bad string
    // back to the caller by this point (usePrompt's own contract test,
    // test/prompt.test.tsx, covers this the same way).
    fireEvent.click(createBtn);
    expect(actions.mkdirAction).not.toHaveBeenCalled();
  });

  // The case window.prompt could never express: the reason is on screen, and
  // the confirm button is disabled, WHILE the dialog is still open — not
  // after it has already closed and handed back a raw string into a status
  // line the owner has stopped looking at.
  //
  // This is the TAB branch of entryNameError's guard, not the newline one —
  // a single-line <input> cannot receive a literal "\n" at all (see the
  // scriptBodyPaste comment above), so this is the closest a real paste into
  // the modal can get to the incident's shape, not a reproduction of the
  // incident's own multi-line-becomes-a-directory-tree mechanism. The
  // separator test above carries that mechanism; this one carries the
  // "live, while still open" property instead.
  it("disables the confirm button and shows the reason live for a tab-indented paste — the closest a single-line field can get to the incident's multi-line paste", async () => {
    renderBrowser();
    await act(async () => { fireEvent.click(screen.getByText("New Folder")); });
    await act(async () => {
      fireEvent.change(promptField("Folder name"), { target: { value: scriptBodyPaste } });
    });
    expect(screen.getByRole("button", { name: "Create" })).toBeDisabled();
    expect(screen.getByText(/line breaks or tabs/i)).toBeTruthy();
    expect(actions.mkdirAction).not.toHaveBeenCalled();
  });

  it("creates a folder with an ordinary name", async () => {
    renderBrowser();
    await act(async () => { fireEvent.click(screen.getByText("New Folder")); });
    await act(async () => {
      fireEvent.change(promptField("Folder name"), { target: { value: "scripts" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });
    expect(actions.mkdirAction).toHaveBeenCalledWith("srv1", "scripts");
  });

  it("cancelling New Folder leaves the panel exactly as it was", async () => {
    renderBrowser();
    await act(async () => { fireEvent.click(screen.getByText("New Folder")); });
    await act(async () => {
      fireEvent.change(promptField("Folder name"), { target: { value: "scripts" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });
    expect(actions.mkdirAction).not.toHaveBeenCalled();
    expect(screen.queryByText(/Created/)).toBeNull();
  });

  it("creates an empty file and opens it in the editor", async () => {
    renderBrowser();
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "hazelffa2.sk" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });
    expect(actions.createFileAction).toHaveBeenCalledWith("srv1", "hazelffa2.sk", "");
    // The editor opens on the new file so the owner can type the script — the
    // flow the "New folder" paste was reaching for.
    expect(screen.getByLabelText("Edit hazelffa2.sk")).toBeTruthy();
  });

  it("refuses a tab-indented new-file name too", async () => {
    renderBrowser();
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "a.sk\tline two" } });
    });
    expect(screen.getByRole("button", { name: "Create" })).toBeDisabled();
    expect(actions.createFileAction).not.toHaveBeenCalled();
  });

  // Rename and Copy went through the exact same window.prompt -> post-hoc
  // entryNameError shape as New File/New Folder before this task, and now go
  // through the exact same usePrompt -> validate: entryNameError shape — but
  // nothing above actually drives them. Without a test here, a validator
  // typo'd or dropped from `rename`/`copy` specifically would ship green:
  // TypeScript catches a MISSING `validate` (it's required on PromptOpts),
  // not a WRONG one.
  it("refuses a path-shaped rename, live, before it can ever reach renameFileAction", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Rename");
    await act(async () => {
      fireEvent.change(promptField("Rename to"), { target: { value: "scripts/evil.sk" } });
    });
    const renameBtn = screen.getByRole("button", { name: "Rename" });
    expect(renameBtn).toBeDisabled();
    expect(screen.getByText(/can't contain \/ or \\/)).toBeTruthy();
    fireEvent.click(renameBtn);
    expect(actions.renameFileAction).not.toHaveBeenCalled();
  });

  it("refuses a path-shaped copy destination, live, before it can ever reach copyFileAction", async () => {
    renderBrowser();
    await act(async () => {});
    await openRowMenu("Copy");
    await act(async () => {
      fireEvent.change(promptField("Copy to"), { target: { value: "scripts/evil.sk" } });
    });
    const copyBtn = screen.getByRole("button", { name: "Copy" });
    expect(copyBtn).toBeDisabled();
    expect(screen.getByText(/can't contain \/ or \\/)).toBeTruthy();
    fireEvent.click(copyBtn);
    expect(actions.copyFileAction).not.toHaveBeenCalled();
  });
});

// New File refreshes the listing before opening its editor, and that refresh
// runs load(), which asks "Discard unsaved changes?" when another file is open
// and dirty. Clicking Cancel there MEANS "keep my edits" — and newFile went on
// to setOpen() the new file anyway, discarding them with the very action the
// owner took to protect them. A dialog making a promise and the code breaking
// it in the same breath.
//
// Two DIFFERENT dialogs are in play here now: usePrompt's ("New file", asking
// for the name) opens first and closes on Create; ConfirmProvider's ("Discard
// unsaved changes?") opens only afterward, from inside load(). Both happen to
// use the labels "Cancel"/"Create" resp. "Cancel", but never simultaneously —
// the prompt has already resolved and unmounted by the time the discard
// confirm can appear.
describe("FileBrowser New File with unsaved edits", () => {
  it("keeps the open file and its edits when the owner declines the discard prompt", async () => {
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("hazelffa.sk")); });
    const textarea = screen.getByLabelText("Edit hazelffa.sk") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "every 15 seconds:" } }); });

    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "fresh.sk" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });
    // createFileAction has already run; load()'s own discard-confirm is now
    // the dialog on screen.
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    // The edits are still there, in the file they were typed into.
    expect((screen.getByLabelText("Edit hazelffa.sk") as HTMLTextAreaElement).value).toBe("every 15 seconds:");
    // …and the new file did NOT take the editor over.
    expect(screen.queryByLabelText("Edit fresh.sk")).toBeNull();
    // The file itself was still created on the server, so that is reported
    // rather than swallowed — with the fact that the list below is stale.
    expect(actions.createFileAction).toHaveBeenCalledWith("srv1", "fresh.sk", "");
    expect(screen.getByText(/Created fresh\.sk/)).toBeTruthy();
  });

  it("still opens the new file when there is nothing to discard", async () => {
    // The mirror: the guard must be about the DECLINED prompt, not about
    // having an editor open at all — "creates an empty file and opens it in
    // the editor" above is the whole point of the button.
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("hazelffa.sk")); });
    // Opened but never edited -> not dirty -> no discard prompt at all.
    await act(async () => { fireEvent.click(screen.getByText("New File")); });
    await act(async () => {
      fireEvent.change(promptField("File name"), { target: { value: "fresh.sk" } });
    });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create" })); });

    expect(screen.getByLabelText("Edit fresh.sk")).toBeTruthy();
  });
});

// rename() (web/lib/useFileMutations.ts:100-108) has its own discard guard,
// separate from load()'s blanket one: if the file about to be renamed IS the
// open, dirty file, it asks "Discard unsaved changes?" BEFORE it ever opens
// the "Rename to" prompt. Before this test, grepping the whole of web/ for
// the guard's own text ("Renaming this file will lose them") returned
// exactly one hit — the string literal in useFileMutations.ts itself. The
// `onOpenChange` spy in file-editor.test.tsx never asserts on it, so the
// openName mirror that runs FileEditor -> FileBrowser -> useFileMutations
// was asserted nowhere, in either direction, until now.
describe("FileBrowser Rename with unsaved edits", () => {
  it("asks to discard unsaved edits before renaming the open file, and Cancel keeps them", async () => {
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("hazelffa.sk")); });
    const textarea = screen.getByLabelText("Edit hazelffa.sk") as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "every 15 seconds:" } }); });

    await openRowMenu("Rename");

    // The discard-confirm must appear FIRST — before the rename prompt ever
    // asks for a new name.
    expect(screen.getByText(/Renaming this file will lose them/)).toBeTruthy();
    expect(screen.queryByLabelText("Rename to")).toBeNull();

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    expect(actions.renameFileAction).not.toHaveBeenCalled();
    // The edits are still there, in the file they were typed into — Cancel
    // means "keep my edits", same contract as load()'s discard-confirm above.
    expect((screen.getByLabelText("Edit hazelffa.sk") as HTMLTextAreaElement).value).toBe("every 15 seconds:");
    // The rename prompt itself never appeared.
    expect(screen.queryByLabelText("Rename to")).toBeNull();
  });
});
