import { useState } from "react";
import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { FileList } from "@/components/files/FileList";
import type { FileEntry } from "@/lib/api";
import type { SortKey, SortDir } from "@/lib/files";
import { humanSize, formatMtime } from "@/lib/files";
import fs from "node:fs";
import path from "node:path";

const entries: FileEntry[] = [
  { name: "a.txt", isDir: false, size: 3, modTime: 0 },
  { name: "b.txt", isDir: false, size: 4, modTime: 1700000000 },
];

function baseProps() {
  return {
    loading: false,
    expanded: false,
    editorOpen: false,
    dragActive: false,
    onDragActive: vi.fn(),
    onDropFiles: vi.fn(),
    onOpenDir: vi.fn(),
    onOpenFile: vi.fn(),
    rowMenu: () => [],
    // Selection lives in FileBrowser; these tests don't exercise it, so an
    // empty Set and no-op callbacks are enough to satisfy the props contract.
    selected: new Set<string>(),
    onToggleSelect: vi.fn(),
    onSelectAllChange: vi.fn(),
  };
}

function renderList(overrides: Partial<React.ComponentProps<typeof FileList>> = {}) {
  return render(
    <FileList
      {...baseProps()}
      entries={entries}
      totalCount={entries.length}
      query=""
      onQueryChange={vi.fn()}
      sortKey="name"
      sortDir="asc"
      onSort={vi.fn()}
      {...overrides}
    />,
  );
}

// Whole-branch review, Important 1: the drop zone was an UNGATED fifth entry
// point into a mutation — onDrop called onDropFiles with no busy check at
// all, so a drag-and-drop during a folder delete's own "Measuring…" window
// (nothing else on screen disabled yet from FileList's point of view) could
// start an upload race on top of an in-flight delete. `busy` closes it the
// same way it already closes the row ⋯ menu — one prop, both doors (a
// whole-branch re-review collapsed what used to be two separately-passed
// props carrying the same value into this single one — see FileList's own
// comment on `busy`).
describe("FileList drop zone (busy gate)", () => {
  function makeDataTransfer(files: File[]) {
    return { files, items: [], types: ["Files"] };
  }

  it("drop is a no-op while busy — onDropFiles is never called", () => {
    const onDropFiles = vi.fn();
    renderList({ busy: true, onDropFiles });
    const dropZone = screen.getByText("a.txt").closest(".fm-list-wrap") as HTMLElement;
    fireEvent.drop(dropZone, { dataTransfer: makeDataTransfer([new File(["x"], "new.txt")]) });
    expect(onDropFiles).not.toHaveBeenCalled();
  });

  // Whole-branch re-review (cheap item): a blocked drop used to be silent —
  // the owner drags a file, nothing visibly happens, and nothing says why.
  // onBlockedDrop lets the caller (FileBrowser) report something, the same
  // way every other refused action in this file (a collision, a busy
  // control) says so rather than just doing nothing.
  it("drop while busy calls onBlockedDrop instead of onDropFiles", () => {
    const onDropFiles = vi.fn();
    const onBlockedDrop = vi.fn();
    renderList({ busy: true, onDropFiles, onBlockedDrop });
    const dropZone = screen.getByText("a.txt").closest(".fm-list-wrap") as HTMLElement;
    fireEvent.drop(dropZone, { dataTransfer: makeDataTransfer([new File(["x"], "new.txt")]) });
    expect(onBlockedDrop).toHaveBeenCalledTimes(1);
    expect(onDropFiles).not.toHaveBeenCalled();
  });

  it("drop while not busy does NOT call onBlockedDrop", () => {
    const onDropFiles = vi.fn();
    const onBlockedDrop = vi.fn();
    renderList({ busy: false, onDropFiles, onBlockedDrop });
    const dropZone = screen.getByText("a.txt").closest(".fm-list-wrap") as HTMLElement;
    fireEvent.drop(dropZone, { dataTransfer: makeDataTransfer([new File(["x"], "new.txt")]) });
    expect(onBlockedDrop).not.toHaveBeenCalled();
    expect(onDropFiles).toHaveBeenCalledTimes(1);
  });

  it("drop still works when not busy — onDropFiles is called with the dropped files", () => {
    const onDropFiles = vi.fn();
    renderList({ busy: false, onDropFiles });
    const dropZone = screen.getByText("a.txt").closest(".fm-list-wrap") as HTMLElement;
    const dt = makeDataTransfer([new File(["x"], "new.txt")]);
    fireEvent.drop(dropZone, { dataTransfer: dt });
    expect(onDropFiles).toHaveBeenCalledTimes(1);
  });

  it("dragOver/dragEnter do not show the drop-target affordance while busy", () => {
    const onDragActive = vi.fn();
    renderList({ busy: true, onDragActive });
    const dropZone = screen.getByText("a.txt").closest(".fm-list-wrap") as HTMLElement;
    fireEvent.dragEnter(dropZone);
    fireEvent.dragOver(dropZone);
    expect(onDragActive).not.toHaveBeenCalledWith(true);
  });

  it("dragOver/dragEnter show the drop-target affordance when not busy", () => {
    const onDragActive = vi.fn();
    renderList({ busy: false, onDragActive });
    const dropZone = screen.getByText("a.txt").closest(".fm-list-wrap") as HTMLElement;
    fireEvent.dragEnter(dropZone);
    expect(onDragActive).toHaveBeenCalledWith(true);
  });
});

describe("FileList mod time column", () => {
  it("shows a dash for an entry whose mod time is unknown", () => {
    renderList();
    const rowA = screen.getByText("a.txt").closest("li") as HTMLElement;
    const rowB = screen.getByText("b.txt").closest("li") as HTMLElement;
    expect(rowA.textContent).toContain("—");
    expect(rowB.textContent).not.toContain("—");
  });
});

describe("FileList mod time title", () => {
  it("carries the same instant in UTC, since the visible one is rendered in the viewer's own zone", () => {
    // formatMtime renders local time with nothing saying so, so a row can
    // disagree with the server log by hours and read as a different file
    // having been touched. The title answers that without spending a column
    // on it. Rows never render during SSR (FileBrowser fetches on mount), so
    // a client-only timezone here is not a hydration hazard.
    renderList();
    const rowB = screen.getByText("b.txt").closest("li") as HTMLElement;
    const titled = rowB.querySelector("[title]") as HTMLElement | null;
    expect(titled?.getAttribute("title")).toContain("2023-11-14T22:13:20Z");
  });

  it("puts no title on an unknown mod time, rather than inventing an instant for it", () => {
    renderList();
    const rowA = screen.getByText("a.txt").closest("li") as HTMLElement;
    expect(rowA.querySelector("[title]")).toBeNull();
  });
});

describe("FileList select-all label", () => {
  // Select-all is deliberately scoped to the rows the filter SHOWS (a
  // select-all that grabbed hidden rows would delete files the owner never
  // saw) — but it was labelled "Select all" unconditionally. With a filter
  // active and a hidden row selected, clicking the checked box deselects
  // everything visible and leaves the hidden one selected: the bar reads
  // "1 selected" with nothing checked on screen.
  it("says it is scoped to the shown rows while a filter is active", () => {
    renderList({ entries: [entries[0]], totalCount: 7, query: "a" });
    expect(screen.getByRole("checkbox", { name: "Select all shown" })).toBeTruthy();
    expect(screen.queryByRole("checkbox", { name: "Select all" })).toBeNull();
  });

  it("says plain 'Select all' when no filter is narrowing the list", () => {
    renderList({ query: "" });
    expect(screen.getByRole("checkbox", { name: "Select all" })).toBeTruthy();
  });
});

describe("FileList filter", () => {
  it("says how many entries the filter is hiding", () => {
    // A filtered list that stays silent about the hidden rows is
    // indistinguishable from a folder whose files went missing — this is a
    // panel where people come specifically to check whether their files are
    // still there.
    renderList({
      entries: [entries[0]],
      totalCount: 7,
      query: "a",
    });
    expect(screen.getByText(/1 of 7/)).toBeInTheDocument();
  });

  it("does not show a counter when the filter is empty", () => {
    renderList({ entries, totalCount: entries.length, query: "" });
    expect(screen.queryByText(/ of /)).not.toBeInTheDocument();
  });

  it("shows 'Empty folder' when the folder genuinely has nothing in it", () => {
    renderList({ entries: [], totalCount: 0, query: "" });
    expect(screen.getByText("Empty folder")).toBeInTheDocument();
    expect(screen.queryByText("No matches")).not.toBeInTheDocument();
  });

  it("shows 'No matches' — not 'Empty folder' — when a filter hides every row", () => {
    // Empty-because-empty and empty-because-filtered are different states: a
    // folder that looks empty because of a stray filter character is a small
    // lie with a large emotional range for someone checking their files
    // survived.
    renderList({ entries: [], totalCount: 7, query: "zzz-no-such-file" });
    expect(screen.getByText("No matches")).toBeInTheDocument();
    expect(screen.queryByText("Empty folder")).not.toBeInTheDocument();
  });
});

// Whole-branch review round 6 (H7, Important): a failed load (a server
// switch whose own reload errored, round 5's own fix — or any failed FIRST
// load, not switch-specific) left `entries`/`totalCount` both at zero with
// nothing distinguishing that from a folder that was genuinely read and
// found empty. FileTree.tsx already draws this exact line for its own nodes
// ("Could not read this folder" vs. "No subfolders") — this sibling list
// broke the same rule its own module comment states.
describe("FileList unread state", () => {
  it("says a folder could not be read, not that it is empty, when unread", () => {
    renderList({ entries: [], totalCount: 0, query: "", unread: true });
    expect(screen.getByText("Could not read this folder")).toBeInTheDocument();
    expect(screen.queryByText("Empty folder")).not.toBeInTheDocument();
  });

  it("still says 'Empty folder' for a genuinely empty, successfully-read folder", () => {
    renderList({ entries: [], totalCount: 0, query: "", unread: false });
    expect(screen.getByText("Empty folder")).toBeInTheDocument();
    expect(screen.queryByText("Could not read this folder")).not.toBeInTheDocument();
  });

  it("defaults to the ordinary 'Empty folder' reading when the caller omits `unread` entirely", () => {
    renderList({ entries: [], totalCount: 0, query: "" });
    expect(screen.getByText("Empty folder")).toBeInTheDocument();
  });

  it("unread has no effect once there are real entries to show", () => {
    renderList({ unread: true }); // default entries/totalCount from renderList are non-empty
    expect(screen.queryByText("Could not read this folder")).not.toBeInTheDocument();
    expect(screen.getByText("a.txt")).toBeInTheDocument();
  });
});

describe("FileList column headers", () => {
  // Headers are plain <button>s (no role="columnheader"/"row" — see the
  // comment on Th in FileList.tsx for why), so they're found the same way
  // any other button is: by accessible name. Anchored at the start so
  // "Name" can't accidentally match a file literally named "Name" in the
  // list (none of the fixtures are, but the anchor makes that not matter).
  const header = (label: string) => screen.getByRole("button", { name: new RegExp(`^${label}\\b`) });

  it("marks the active sort column with aria-sort, and clicking a header calls onSort", () => {
    const onSort = vi.fn();
    renderList({ sortKey: "name", sortDir: "asc", onSort });
    const nameHeader = header("Name");
    const sizeHeader = header("Size");
    expect(nameHeader).toHaveAttribute("aria-sort", "ascending");
    expect(sizeHeader).toHaveAttribute("aria-sort", "none");
    fireEvent.click(sizeHeader);
    expect(onSort).toHaveBeenCalledWith("size");
  });

  // The toggle DECISION belongs to FileBrowser (sort state lives there), but
  // FileList still has to forward header clicks in a way that toggling can
  // be built on top of. This wrapper plays FileBrowser's part — same rule a
  // real caller would use — so the header-click contract is exercised here,
  // in FileList's own test file, without duplicating FileBrowser's state.
  function Wrapper() {
    const [sortKey, setSortKey] = useState<SortKey>("name");
    const [sortDir, setSortDir] = useState<SortDir>("asc");
    return (
      <FileList
        {...baseProps()}
        entries={entries}
        totalCount={entries.length}
        query=""
        onQueryChange={vi.fn()}
        sortKey={sortKey}
        sortDir={sortDir}
        onSort={(key) => {
          if (key === sortKey) setSortDir(d => (d === "asc" ? "desc" : "asc"));
          else { setSortKey(key); setSortDir("asc"); }
        }}
      />
    );
  }

  it("clicking a column header toggles direction", () => {
    render(<Wrapper />);
    const nameHeader = header("Name");
    expect(nameHeader).toHaveAttribute("aria-sort", "ascending");
    fireEvent.click(nameHeader);
    expect(nameHeader).toHaveAttribute("aria-sort", "descending");
    fireEvent.click(nameHeader);
    expect(nameHeader).toHaveAttribute("aria-sort", "ascending");
  });

  it("clicking a different header starts it ascending, not wherever the old column left off", () => {
    render(<Wrapper />);
    const nameHeader = header("Name");
    const modifiedHeader = header("Modified");
    fireEvent.click(nameHeader); // name -> desc
    expect(nameHeader).toHaveAttribute("aria-sort", "descending");
    fireEvent.click(modifiedHeader); // switch column
    expect(modifiedHeader).toHaveAttribute("aria-sort", "ascending");
    expect(nameHeader).toHaveAttribute("aria-sort", "none");
  });
});

// ---------------------------------------------------------------------------
// Narrow viewports
// ---------------------------------------------------------------------------
//
// Reported from a phone (iOS, Discord's in-app browser): the Files tab showed
// a checkbox, a blank gap and a date — no filename at all. The geometry says
// why. Every cell in a row except the name is non-shrinkable: checkbox ~16px,
// size min-width 60, modified width 130, the ⋯ menu ~28, four 10px gaps and
// 20px of padding — ~294px spoken for before the name gets anything. The name
// is the only `flex:1, min-width:0` cell, so it absorbs the whole shortfall
// and ellipsises to nothing inside a ~330px pane.
//
// The fix is structural, not cosmetic: those widths were INLINE styles, and no
// media query can override an inline style. They move to classes so the
// stylesheet can drop the two fixed columns on a phone and show their values
// under the name instead.
//
// What these tests can and cannot prove: jsdom computes no layout and ignores
// @media (the same caveat components.css and file-browser-expand.test.tsx
// already carry), so NOTHING here shows the row actually fits 390px. They pin
// the wiring the fix needs — the values still exist in the DOM at narrow
// width, and the stylesheet keys on the same class names the component
// renders. A regression where someone renames a class on one side only is
// caught; a regression in the resolved widths is not. That check is a real
// browser at ~390px.
describe("FileList narrow-viewport row", () => {
  it("carries size and time in a per-row meta line, so hiding the columns loses nothing", () => {
    renderList();
    const meta = document.querySelectorAll(".fm-row-meta");
    expect(meta.length).toBe(entries.length);
    // b.txt: 4 bytes, mtime 1700000000 — same helpers the columns use, so the
    // meta line can't drift into a second, differently-formatted truth.
    expect(meta[1].textContent).toContain(humanSize(4));
    expect(meta[1].textContent).toContain(formatMtime(1700000000));
  });

  it("gives a folder a meta line with no orphaned separator", () => {
    renderList({
      entries: [{ name: "plugins", isDir: true, size: 0, modTime: 1700000000 }],
      totalCount: 1,
    });
    const meta = document.querySelector(".fm-row-meta")!;
    // The row on the reported screenshot was a folder: its size cell is empty
    // by design, so a naive `${size} · ${time}` would render a leading "·".
    expect(meta.textContent).toBe(formatMtime(1700000000));
  });

  it("puts the droppable columns behind the classes the stylesheet hides", () => {
    renderList();
    expect(document.querySelectorAll(".fm-col-size").length).toBeGreaterThan(0);
    expect(document.querySelectorAll(".fm-col-mtime").length).toBeGreaterThan(0);

    const css = fs.readFileSync(
      path.join(process.cwd(), "app", "styles", "components.css"), "utf8");
    // The phone breakpoint this file already uses everywhere else.
    const mobile = css.slice(css.indexOf("@media (max-width: 600px)"));
    expect(mobile).toMatch(/\.fm-col-size[^{]*\{[^}]*display:\s*none/);
    expect(mobile).toMatch(/\.fm-col-mtime[^{]*\{[^}]*display:\s*none/);
    expect(mobile).toMatch(/\.fm-row-meta[^{]*\{[^}]*display:\s*block/);
  });
});
