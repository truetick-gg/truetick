import { describe, it, expect, vi, afterEach } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { FileRowMenu, menuTop } from "@/components/files/FileRowMenu";

// The popover is `position: fixed` and measured from the trigger, so its
// placement depends on two numbers jsdom reports as 0: the trigger's rect and
// the popover's own height. Tests that care about placement supply both.
const POP_H = 130; // ~ four 32px items + borders
// jsdom defines offsetHeight ON HTMLElement.prototype, so the override has to
// be put back with defineProperty afterwards — `delete` would remove jsdom's
// own getter for the rest of the file and every later read would be undefined.
const realOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight")!;
const realInnerHeight = Object.getOwnPropertyDescriptor(window, "innerHeight")!;
const realInnerWidth = Object.getOwnPropertyDescriptor(window, "innerWidth")!;

function fakeGeometry({ triggerTop, viewportH }: { triggerTop: number; viewportH: number }) {
  Object.defineProperty(window, "innerHeight", { value: viewportH, configurable: true });
  Object.defineProperty(window, "innerWidth", { value: 1200, configurable: true });
  vi.spyOn(HTMLButtonElement.prototype, "getBoundingClientRect").mockReturnValue({
    top: triggerTop, bottom: triggerTop + 20, left: 1100, right: 1140, width: 40, height: 20, x: 1100, y: triggerTop,
    toJSON: () => ({}),
  } as DOMRect);
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get(this: HTMLElement) { return this.classList.contains("fm-menu-pop") ? POP_H : 0; },
  });
}
afterEach(() => {
  vi.restoreAllMocks();
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", realOffsetHeight);
  Object.defineProperty(window, "innerHeight", realInnerHeight);
  Object.defineProperty(window, "innerWidth", realInnerWidth);
});

describe("FileRowMenu", () => {
  it("keeps actions hidden until opened", () => {
    render(<FileRowMenu label="server.properties" items={[{ label: "Rename", onSelect: vi.fn() }]} />);
    expect(screen.queryByText("Rename")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /actions for server\.properties/i }));
    expect(screen.getByText("Rename")).toBeTruthy();
  });

  it("runs the chosen action and closes", () => {
    const onSelect = vi.fn();
    render(<FileRowMenu label="world" items={[{ label: "Delete", onSelect, danger: true }]} />);
    fireEvent.click(screen.getByRole("button", { name: /actions for world/i }));
    fireEvent.click(screen.getByText("Delete"));
    expect(onSelect).toHaveBeenCalledTimes(1);
    expect(screen.queryByText("Delete")).toBeNull();
  });

  it("closes on Escape without running anything", () => {
    const onSelect = vi.fn();
    render(<FileRowMenu label="world" items={[{ label: "Delete", onSelect }]} />);
    fireEvent.click(screen.getByRole("button", { name: /actions for world/i }));
    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.queryByText("Delete")).toBeNull();
    expect(onSelect).not.toHaveBeenCalled();
  });

  it("renders an href item as a link so the browser can save it", () => {
    render(<FileRowMenu label="latest.log" items={[{ label: "Download", onSelect: vi.fn(), href: "/dl?path=latest.log" }]} />);
    fireEvent.click(screen.getByRole("button", { name: /actions for latest\.log/i }));
    expect(screen.getByText("Download").closest("a")?.getAttribute("href")).toBe("/dl?path=latest.log");
  });

  it("closes on an outside click without running anything", () => {
    const onSelect = vi.fn();
    render(<FileRowMenu label="world" items={[{ label: "Delete", onSelect }]} />);
    fireEvent.click(screen.getByRole("button", { name: /actions for world/i }));
    expect(screen.getByText("Delete")).toBeTruthy();
    fireEvent.mouseDown(document.body);
    expect(screen.queryByText("Delete")).toBeNull();
    expect(onSelect).not.toHaveBeenCalled();
  });

  // The row this menu lives in sits inside <ul style={{ overflow: "auto" }}>
  // (web/components/FileBrowser.tsx). An overflow:auto ancestor clips an
  // absolutely-positioned popover nested inside it — z-index cannot undo
  // that clip — so for any row at or below the fold the menu opened
  // partially or fully invisible. The fix portals the popover to
  // document.body; this is the assertion that would fail if a later
  // "simplification" dropped the portal and put the popover back inline.
  it("portals the popover out of the scrolling list container", () => {
    render(
      <ul data-testid="scroll-list" style={{ overflow: "auto" }}>
        <li><FileRowMenu label="world" items={[{ label: "Delete", onSelect: vi.fn() }]} /></li>
      </ul>,
    );
    fireEvent.click(screen.getByRole("button", { name: /actions for world/i }));
    const list = screen.getByTestId("scroll-list");
    const popover = screen.getByRole("menu");
    expect(list.contains(popover)).toBe(false);
    expect(document.body.contains(popover)).toBe(true);
  });

  // Task 3 made the list window-height, so the LAST rows now sit at the
  // viewport bottom by construction. A fixed-position popover anchored at the
  // trigger's bottom edge runs off the screen there, and because it is fixed
  // it cannot be scrolled into view — scrolling closes it. Delete is the last
  // item, so it is the one that disappears. Same clipping class the portal
  // already fixed once, with the viewport as the clipping ancestor.
  it("keeps the popover inside the viewport for a row at the bottom of the window", () => {
    fakeGeometry({ triggerTop: 760, viewportH: 800 }); // trigger bottom = 780
    render(<FileRowMenu label="world" items={[{ label: "Delete", onSelect: vi.fn() }]} />);
    fireEvent.click(screen.getByRole("button", { name: /actions for world/i }));
    const pop = screen.getByRole("menu") as HTMLElement;
    const top = parseFloat(pop.style.top);
    expect(top + POP_H).toBeLessThanOrEqual(800);
    expect(top).toBeGreaterThanOrEqual(0);
  });

  it("still hangs below the trigger when there is room", () => {
    fakeGeometry({ triggerTop: 100, viewportH: 800 });
    render(<FileRowMenu label="world" items={[{ label: "Delete", onSelect: vi.fn() }]} />);
    fireEvent.click(screen.getByRole("button", { name: /actions for world/i }));
    expect((screen.getByRole("menu") as HTMLElement).style.top).toBe("120px");
  });

  describe("menuTop", () => {
    it("hangs below the trigger when the popover fits there", () => {
      expect(menuTop({ top: 100, bottom: 120 }, 130, 800)).toBe(120);
    });
    it("flips above the trigger when it would overflow the bottom edge", () => {
      expect(menuTop({ top: 760, bottom: 780 }, 130, 800)).toBe(630);
    });
    it("clamps to the viewport when it fits on neither side", () => {
      expect(menuTop({ top: 60, bottom: 80 }, 500, 400)).toBe(8);
    });
    it("keeps the anchor when the height is not measured yet", () => {
      // First layout pass: the popover has not mounted, so its height is 0.
      // Guessing a height there would move the menu for every row.
      expect(menuTop({ top: 760, bottom: 780 }, 0, 800)).toBe(780);
    });
  });

  // role="menu"/role="menuitem" ASSERT keyboard navigability. Before this
  // branch the four actions were inline <button>/<a> in tab order; collapsing
  // them into a portalled popover with no focus management made them
  // unreachable by keyboard — Tab from the trigger goes to the NEXT row's
  // trigger, because the popover is at the end of document.body.
  describe("keyboard", () => {
    const items = [
      { label: "Rename", onSelect: vi.fn() },
      { label: "Copy", onSelect: vi.fn() },
      { label: "Delete", onSelect: vi.fn(), danger: true },
    ];

    it("focuses the first item on open", () => {
      render(<FileRowMenu label="world" items={items} />);
      fireEvent.click(screen.getByRole("button", { name: /actions for world/i }));
      expect(document.activeElement?.textContent).toBe("Rename");
    });

    it("walks the items with ArrowDown/ArrowUp/Home/End", () => {
      render(<FileRowMenu label="world" items={items} />);
      fireEvent.click(screen.getByRole("button", { name: /actions for world/i }));
      const pop = screen.getByRole("menu");
      fireEvent.keyDown(pop, { key: "ArrowDown" });
      expect(document.activeElement?.textContent).toBe("Copy");
      fireEvent.keyDown(pop, { key: "End" });
      expect(document.activeElement?.textContent).toBe("Delete");
      fireEvent.keyDown(pop, { key: "ArrowUp" });
      expect(document.activeElement?.textContent).toBe("Copy");
      fireEvent.keyDown(pop, { key: "Home" });
      expect(document.activeElement?.textContent).toBe("Rename");
    });

    it("returns focus to the trigger on Escape", () => {
      render(<FileRowMenu label="world" items={items} />);
      const trigger = screen.getByRole("button", { name: /actions for world/i });
      fireEvent.click(trigger);
      fireEvent.keyDown(window, { key: "Escape" });
      expect(screen.queryByRole("menu")).toBeNull();
      expect(document.activeElement).toBe(trigger);
    });

    it("returns focus to the trigger after choosing an item", () => {
      const onSelect = vi.fn();
      render(<FileRowMenu label="world" items={[{ label: "Rename", onSelect }]} />);
      const trigger = screen.getByRole("button", { name: /actions for world/i });
      fireEvent.click(trigger);
      fireEvent.click(screen.getByText("Rename"));
      expect(onSelect).toHaveBeenCalledTimes(1);
      expect(document.activeElement).toBe(trigger);
    });
  });
});
