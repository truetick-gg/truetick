import fs from "node:fs";
import path from "node:path";
import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { SectionCard } from "@/components/ui";

// SectionCard is the one wrapper every "bare" panel page (Members, API keys,
// CLI auth, the wallet's Promo/Ledger, six admin screens) gets instead of a
// hand-rolled `h2.mono uppercase` sitting straight on the body grid. The
// visual contract is the same .block surface Profile/Server already use.
describe("SectionCard", () => {
  it("renders a .block <section> with a mono heading, sub line and children", () => {
    const { container } = render(
      <SectionCard title="Members" sub="Who has access to this account">body</SectionCard>,
    );
    const el = container.firstChild as HTMLElement;
    expect(el.tagName).toBe("SECTION");
    expect(el.className).toContain("block");
    expect(el.className).toContain("section-card");
    expect(screen.getByRole("heading", { level: 2, name: "Members" })).toHaveClass("card-h");
    expect(screen.getByText("Who has access to this account")).toHaveClass("card-sub");
    expect(screen.getByText("body")).toBeTruthy();
  });

  it("renders no heading row at all when there is no title", () => {
    const { container } = render(<SectionCard>only body</SectionCard>);
    expect(container.querySelector("h2")).toBeNull();
    expect(container.querySelector(".section-card-head")).toBeNull();
    expect(screen.getByText("only body")).toBeTruthy();
  });

  it("puts actions on the heading row, after the title", () => {
    const { container } = render(
      <SectionCard title="Active keys" actions={<button type="button">New</button>}>x</SectionCard>,
    );
    const head = container.querySelector(".section-card-head") as HTMLElement;
    expect(head).not.toBeNull();
    expect(head.querySelector("h2")?.textContent).toBe("Active keys");
    expect(head.querySelector("button")?.textContent).toBe("New");
  });

  it("renders no heading for an empty-string title", () => {
    const { container } = render(<SectionCard title="">x</SectionCard>);
    expect(container.querySelector("h2")).toBeNull();
  });

  it("merges className, style and other attributes onto the section", () => {
    const { container } = render(
      <SectionCard title="T" className="extra" style={{ maxWidth: 480 }} aria-label="cli">x</SectionCard>,
    );
    const el = container.firstChild as HTMLElement;
    expect(el.className).toContain("extra");
    expect(el.className).toContain("block");
    expect(el.style.maxWidth).toBe("480px");
    expect(el.getAttribute("aria-label")).toBe("cli");
  });
});

// jsdom applies no stylesheets, so the CSS side is pinned by reading the file:
// the classes SectionCard emits must exist, and .divlabel must be styled
// globally — it used to live only under `.rail-pane`, which is why the wallet's
// Auto top-up / Monthly spend cap headings rendered in the body font while
// every other card heading on the page was mono.
describe("section card css", () => {
  const css = fs.readFileSync(path.join(process.cwd(), "app", "styles", "components.css"), "utf8");

  it("defines .section-card padding and .section-stack spacing", () => {
    expect(css).toMatch(/^\.section-card\s*\{[^}]*padding/m);
    expect(css).toMatch(/^\.section-stack\s*\{[^}]*gap/m);
  });

  it("zeroes a RunBanner's own bottom margin inside a .section-stack, so the stack gap is the only spacing", () => {
    expect(css).toMatch(/^\.section-stack\s*>\s*\.run-banner\s*\{[^}]*margin-bottom:\s*0/m);
  });

  it("styles .divlabel outside .rail-pane too", () => {
    expect(css).toMatch(/^\.divlabel\s*\{/m);
  });
});
