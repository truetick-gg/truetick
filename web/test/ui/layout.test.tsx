import fs from "node:fs";
import path from "node:path";
import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { Toggle } from "@/components/ui/Toggle";
import { SaveBar } from "@/components/ui/SaveBar";
import { RailItem } from "@/components/ui/Rail";
import { ScrollArea } from "@/components/ui";
describe("layout primitives", () => {
  it("Toggle reflects on and fires onChange", () => {
    const onChange = vi.fn();
    const { container, rerender } = render(<Toggle on={false} onChange={onChange} label="x" />);
    expect(container.querySelector(".tgl")).not.toHaveClass("on");
    fireEvent.click(container.querySelector(".tgl")!);
    expect(onChange).toHaveBeenCalledWith(true);
    rerender(<Toggle on onChange={onChange} label="x" />);
    expect(container.querySelector(".tgl")).toHaveClass("on");
  });
  it("SaveBar shows dirty count and clean state", () => {
    const { rerender } = render(<SaveBar dirtyCount={3} onSave={() => {}} onDiscard={() => {}} />);
    expect(screen.getByText(/3/)).toBeTruthy();
    rerender(<SaveBar dirtyCount={0} onSave={() => {}} onDiscard={() => {}} />);
    expect(screen.getByText(/All changes saved/i)).toBeTruthy();
  });
  it("RailItem.on marks active", () => {
    const { container } = render(<RailItem active onClick={() => {}}>Account</RailItem>);
    expect(container.querySelector("button")).toHaveClass("on");
  });
  it("ScrollArea renders children, classes, capped max-height", () => {
    const { container, getByText } = render(<ScrollArea maxHeight={360}>hi</ScrollArea>);
    getByText("hi");
    const el = container.firstChild as HTMLElement;
    expect(el.className).toContain("scroll-area");
    expect(el.className).toContain("styled-scroll");
    expect(el.style.maxHeight).toBe("min(360px, 60vh)");
    // keyboard-only users must be able to focus + arrow-scroll text regions
    expect(el.tabIndex).toBe(0);
  });
  it("ScrollArea merges className and style", () => {
    const { container } = render(
      <ScrollArea maxHeight={200} className="extra" style={{ marginTop: 4 }}>x</ScrollArea>
    );
    const el = container.firstChild as HTMLElement;
    expect(el.className).toContain("extra");
    expect(el.className).toContain("scroll-area");
    expect(el.style.marginTop).toBe("4px");
    expect(el.style.maxHeight).toBe("min(200px, 60vh)");
  });
  it("ScrollArea lets callers override tabIndex", () => {
    const { container } = render(
      <ScrollArea maxHeight={200} tabIndex={-1}>x</ScrollArea>
    );
    const el = container.firstChild as HTMLElement;
    expect(el.tabIndex).toBe(-1);
  });
});

describe("landing layout foundation", () => {
  const css = (f: string) =>
    fs.readFileSync(path.join(process.cwd(), "app", "styles", f), "utf8");

  // I2 (final whole-branch review): --maxw has exactly one consumer, .wrap,
  // and .wrap is shared by 14 dashboard pages as well as the marketing ones
  // — the redesign spec put the panel out of scope, so a sitewide 1440px
  // token would have silently re-widened it too. This guard replaces the old
  // "widens the container to 1440px" assertion, which enforced exactly that
  // regression (the token WAS global before this fix).
  it("keeps the base --maxw at 1200px so dashboard pages are unaffected", () => {
    expect(css("tokens.css")).toMatch(/--maxw:\s*1200px/);
    expect(css("tokens.css")).not.toMatch(/--maxw:\s*1440px/);
  });

  it("scopes the wider 1440px grid to a marketing-only class", () => {
    const landing = css("landing.css");
    expect(landing).toMatch(/\.marketing-shell\s*\{[^}]*--maxw:\s*1440px/);
  });

  it("the marketing layout applies the marketing-shell scoping class", () => {
    const layout = fs.readFileSync(
      path.join(process.cwd(), "app", "(marketing)", "layout.tsx"),
      "utf8",
    );
    expect(layout).toMatch(/marketing-shell/);
  });


  it("offers a small-heading class so VT323 is never used under 28px", () => {
    expect(css("base.css")).toMatch(/\.h-card\s*\{[^}]*--f-mono/);
  });
});
