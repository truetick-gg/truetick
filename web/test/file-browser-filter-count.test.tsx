import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({
    entries: [
      { name: "plugins", isDir: true, size: 0, modTime: 0 },
      { name: "world", isDir: true, size: 0, modTime: 0 },
      { name: "readme.txt", isDir: false, size: 120, modTime: 0 },
      { name: "todo.txt", isDir: false, size: 30, modTime: 0 },
      { name: "changelog.txt", isDir: false, size: 15, modTime: 0 },
    ],
  })),
  readFileAction: vi.fn(async () => ({ content: "" })),
  writeFileAction: vi.fn(async () => ({ ok: true })),
  deleteFileAction: vi.fn(async () => ({ ok: true })),
  renameFileAction: vi.fn(async () => ({ ok: true })),
  mkdirAction: vi.fn(async () => ({ ok: true })),
  copyFileAction: vi.fn(async () => ({ ok: true })),
  statPathAction: vi.fn(async () => ({ stat: { files: 0, dirs: 0, bytes: 0, truncated: false } })),
}));

import { FileBrowser } from "@/components/FileBrowser";
import { ConfirmProvider } from "@/components/ui";

function renderBrowser() {
  return render(<ConfirmProvider><FileBrowser id="srv1" /></ConfirmProvider>);
}

const typeFilter = (v: string) =>
  fireEvent.change(screen.getByPlaceholderText(/filter this folder/i), { target: { value: v } });

beforeEach(() => vi.clearAllMocks());

// FileList's "N of M" disclosure is the only thing standing between a filtered
// list and "my files are gone" — and its honesty is ONE expression in
// FileBrowser: `totalCount={entries.length}`. Every other assertion on the
// counter lives in file-list.test.tsx, where totalCount is hand-passed as a
// prop, so swapping that expression for `visibleEntries.length` makes the
// counter read "N of N" forever — disclosing nothing — with the whole suite
// green. That is the same wiring defect this branch already shipped once
// (`entries` vs `visibleEntries` in the bulk-delete resolution), left uncovered
// on the sibling line.
describe("FileBrowser filter counter", () => {
  it("counts the shown rows against the WHOLE folder, not against themselves", async () => {
    renderBrowser();
    await act(async () => {});
    typeFilter("txt");

    // Three .txt rows out of five entries in the folder.
    expect(screen.getAllByRole("listitem").length).toBe(3);
    expect(screen.getByText("3 of 5")).toBeTruthy();
    // The tautology a `visibleEntries.length` total would print instead.
    expect(screen.queryByText("3 of 3")).toBeNull();
  });

  it("keeps the total at the folder's size as the filter narrows further", async () => {
    // A single measurement could be satisfied by a constant. Narrowing changes
    // the left number only — the right one is a property of the folder.
    renderBrowser();
    await act(async () => {});
    typeFilter("txt");
    expect(screen.getByText("3 of 5")).toBeTruthy();
    typeFilter("readme");
    expect(screen.getByText("1 of 5")).toBeTruthy();
    typeFilter("zzz-no-such-file");
    expect(screen.getByText("0 of 5")).toBeTruthy();
    // …and an emptied list still says WHY it is empty.
    expect(screen.getByText("No matches")).toBeTruthy();
  });
});
