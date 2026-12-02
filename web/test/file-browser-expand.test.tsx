import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({ entries: [{ name: "server.properties", isDir: false, size: 7 }] })),
  readFileAction: vi.fn(async () => ({ content: "motd=hi" })),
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

beforeEach(() => vi.clearAllMocks());

// document.body.style.overflow is a GLOBAL side effect (the scroll lock).
// A leftover value from one test would silently change what the next test's
// "prior value" actually was, so every test that touches it restores "" —
// matching jsdom's own default — whether it passed or threw.
afterEach(() => { document.body.style.overflow = ""; });

describe("FileBrowser expand", () => {
  it("does not cap the list at the old 220px", async () => {
    const { container } = renderBrowser();
    await act(async () => {});
    const list = container.querySelector("ul");
    expect(list).toBeTruthy();
    expect((list as HTMLElement).style.maxHeight).not.toBe("220px");
  });

  it("toggles a full-window mode and leaves it on Escape", async () => {
    const { container } = renderBrowser();
    await act(async () => {});
    expect(container.querySelector(".fm-expanded")).toBeNull();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });
    expect(container.querySelector(".fm-expanded")).toBeTruthy();
    await act(async () => { fireEvent.keyDown(window, { key: "Escape" }); });
    expect(container.querySelector(".fm-expanded")).toBeNull();
  });

  it("keeps unsaved edits in the open file across the toggle", async () => {
    // The mode switch must not remount: unsaved edits and the open file
    // survive it, the same way ServerSections keeps panes mounted under
    // `hidden` rather than swapping them out. Asserting only that the
    // labelled textarea still EXISTS would also pass for a narrower bug —
    // something re-deriving `open` from `expanded` and quietly resetting its
    // CONTENT back to what was fetched while keeping the editor mounted — so
    // this asserts the edited value itself survives, not just the label.
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    const textarea = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    await act(async () => { fireEvent.change(textarea, { target: { value: "motd=edited" } }); });
    expect(textarea.value).toBe("motd=edited");
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });
    expect((screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement).value).toBe("motd=edited");
  });

  it("restores the body's prior scroll-lock value when Expand closes via Escape", async () => {
    // A non-empty, non-"hidden" prior value so a hardcoded restore-to-""
    // would be caught, not just a missing restore.
    document.body.style.overflow = "scroll";
    renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });
    expect(document.body.style.overflow).toBe("hidden");
    await act(async () => { fireEvent.keyDown(window, { key: "Escape" }); });
    expect(document.body.style.overflow).toBe("scroll");
  });

  it("restores the body's prior scroll-lock value when unmounted mid-expand", async () => {
    document.body.style.overflow = "scroll";
    const { unmount } = renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });
    expect(document.body.style.overflow).toBe("hidden");
    unmount();
    expect(document.body.style.overflow).toBe("scroll");
  });

  it("ignores Escape meant for a confirm dialog, so cancelling it does not also exit Expand", async () => {
    // Confirm.tsx's own dialog listens for Escape on window too (to cancel
    // itself) and renders `.modal-back`. Without a check for that, Escape
    // while a dialog sits on top of Expand would close BOTH — surprising,
    // even though nothing is lost.
    const { container } = renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });
    expect(container.querySelector(".fm-expanded")).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /actions for server\.properties/i })); });
    await act(async () => { fireEvent.click(screen.getByText("Delete")); });
    expect(screen.getByText(/Delete server\.properties\?/i)).toBeTruthy();
    await act(async () => { fireEvent.keyDown(window, { key: "Escape" }); });
    expect(container.querySelector(".fm-expanded")).toBeTruthy();
    // …and the Escape actually reached the dialog. Asserting only that
    // .fm-expanded survived would pass just as well if BOTH handlers no-oped,
    // which is the deference bug with the deference removed.
    expect(screen.queryByText(/Delete server\.properties\?/i)).toBeNull();
  });

  it("ignores Escape meant for the row menu, so closing it does not also exit Expand", async () => {
    // Same principle as the confirm-dialog case above, but for the row's ⋯
    // menu (FileRowMenu, role="menu"): it has its own window Escape listener
    // that closes ONLY itself. Found by hand on DEV — with the row menu open
    // inside Expand, one Escape closed the menu AND left Expand, because
    // FileBrowser's own Escape handler only deferred to `.modal-back`.
    const { container } = renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });
    expect(container.querySelector(".fm-expanded")).toBeTruthy();
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /actions for server\.properties/i })); });
    expect(screen.getByRole("menu")).toBeTruthy();
    await act(async () => { fireEvent.keyDown(window, { key: "Escape" }); });
    // The menu actually closed (Escape reached it) — this test isn't passing
    // because BOTH handlers happened to no-op.
    expect(screen.queryByRole("menu")).toBeNull();
    expect(container.querySelector(".fm-expanded")).toBeTruthy();
  });

  // ServerSections keeps every pane MOUNTED and toggles `hidden` (deliberately:
  // unsaved edits survive a section switch). So switching sections while
  // expanded never unmounts FileBrowser — document.body.style.overflow stayed
  // "hidden" while .fm-expanded stopped painting, and the page became
  // unscrollable with nothing on screen explaining it and no visible control to
  // undo it.
  it("leaves the full-window mode when its section pane is hidden", async () => {
    document.body.style.overflow = "scroll";
    const { container } = render(
      <div role="tabpanel">
        <ConfirmProvider><FileBrowser id="srv1" /></ConfirmProvider>
      </div>,
    );
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });
    expect(container.querySelector(".fm-expanded")).toBeTruthy();
    expect(document.body.style.overflow).toBe("hidden");

    const pane = container.querySelector('[role="tabpanel"]') as HTMLElement;
    await act(async () => { pane.hidden = true; });
    expect(document.body.style.overflow).toBe("scroll");
    expect(container.querySelector(".fm-expanded")).toBeNull();
  });

  // The expanded overlay is 100vh. The list asked for calc(100vh - 190px) and
  // the editor for calc(100vh - 260px) — 200vh - 450px of content inside it, so
  // on a 900px viewport the editor started ~450px BELOW the fold and the two
  // could never be seen together, in the mode built to make editing bigger.
  // jsdom has no layout engine, so this asserts the mechanism instead: expanded
  // mode hands its height to a flex column (the .fm-* classes the stylesheet
  // targets) rather than pinning each pane to its own slice of the viewport.
  it("does not stack two viewport-height panes inside a one-viewport overlay", async () => {
    const { container } = renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });

    const list = container.querySelector("ul") as HTMLElement;
    const editor = screen.getByLabelText(/Edit server\.properties/i) as HTMLTextAreaElement;
    // No inline calc() to fight the flex column with: inline styles beat the
    // stylesheet, so a leftover height here would reinstate the bug exactly.
    expect(list.style.height).toBe("");
    expect(editor.style.height).toBe("");
    expect(container.querySelector(".fm-list-wrap")).toBeTruthy();
    expect(container.querySelector(".fm-editor")).toBeTruthy();
  });

  // components.css: `.fm-expanded .fm-list-wrap { flex: 1 1 0; … }`. That
  // rule only does anything when .fm-list-wrap's DIRECT PARENT is the
  // .fm-expanded flex column — jsdom computes no layout, so it can't check
  // that the list actually stretches, but it CAN check the structural
  // contract the CSS rests on. An in-between wrapper div here (e.g. one
  // added to hold the filter box) would make the rule silently do nothing,
  // and nothing else in the suite would notice: the "does not stack two
  // viewport-height panes" test above only checks for the presence of
  // .fm-list-wrap/.fm-editor and an absent inline height, both of which
  // stay true even with a dead flex chain.
  it("keeps .fm-list-wrap a DIRECT child of .fm-expanded, so the flex-chain CSS actually applies", async () => {
    const { container } = renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });
    const expandedEl = container.querySelector(".fm-expanded");
    const listWrap = container.querySelector(".fm-list-wrap");
    expect(expandedEl).toBeTruthy();
    expect(listWrap).toBeTruthy();
    expect((listWrap as HTMLElement).parentElement).toBe(expandedEl);
  });

  // Whole-branch review (Important, I3): FileEditor returns null while no
  // file is open, but components.css's `.fm-expanded` grid gives the editor
  // column a `1fr` TRACK, not a track sized from content — an empty grid
  // area still claims its full share. At 1440px that is 562px of blank space
  // (whole-branch review round 3, Minor 8: the container's own 20px/24px
  // padding under box-sizing: border-box takes the content box to 1392px
  // first — (1392 − 240 − 2×14 gap) / 2 = 562, not 586)
  // next to the list, in the mode built to make editing BIGGER. jsdom does
  // no layout, so this can't measure pixels — but it can pin the mechanism
  // the CSS fix keys off: FileBrowser knows whether a file is open
  // (`openName`) and must expose that as a class, so components.css can drop
  // the editor's grid TRACK (not just leave its area empty) when there is
  // nothing in it.
  it("marks the root with whether a file is open, so components.css can drop the empty editor's grid track", async () => {
    const { container } = renderBrowser();
    await act(async () => {});
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: /expand/i })); });

    const root = container.querySelector(".fm-expanded") as HTMLElement;
    expect(root).toBeTruthy();
    // No file open yet — the class that widens list/tree to fill the
    // editor's share must be present.
    expect(root.className).toMatch(/\bfm-no-editor\b/);

    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    // A file is open now — the editor's track is back, so the marker class
    // must be gone (a stuck class here would keep stealing the editor's
    // width even once there is content to show in it).
    expect(root.className).not.toMatch(/\bfm-no-editor\b/);
  });

  it("shrinks the inline list when a file is open, instead of keeping its full-window height", async () => {
    // Same shape outside Expand: list calc(100vh - 420px) + editor 320px
    // pushed the editor below the fold as soon as a file was opened.
    const { container } = renderBrowser();
    await act(async () => {});
    const list = () => container.querySelector("ul") as HTMLElement;
    const closedHeight = list().style.height;
    expect(closedHeight).toBe("calc(100vh - 420px)");
    await act(async () => { fireEvent.click(screen.getByText("server.properties")); });
    expect(list().style.height).not.toBe(closedHeight);
    expect(list().style.height).toBe("40vh");
  });
});
