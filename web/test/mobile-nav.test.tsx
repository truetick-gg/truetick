import { describe, it, expect } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { MobileNav } from "@/components/landing/MobileNav";

describe("MobileNav", () => {
  it("opens a menu with section anchors and auth links", () => {
    const { container } = render(<MobileNav />);
    const toggle = screen.getByRole("button", { name: /menu/i });
    expect(container.querySelector("svg")).not.toBeNull();
    expect(toggle.textContent ?? "").not.toMatch(/[☰✕]/);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("link", { name: /pricing/i })).toHaveAttribute("href", "/pricing");
    expect(screen.getByRole("link", { name: /^free$/i })).toHaveAttribute("href", "/free");
    expect(screen.getByRole("link", { name: /log in/i })).toHaveAttribute("href", "/login");
  });

  it("closes after a link click", () => {
    render(<MobileNav />);
    fireEvent.click(screen.getByRole("button", { name: /menu/i }));
    fireEvent.click(screen.getByRole("link", { name: /faq/i }));
    expect(screen.getByRole("button", { name: /menu/i })).toHaveAttribute("aria-expanded", "false");
  });
});

// UI/UX audit 2026-09-23 (wave 3): at ≤600px "Log in" lives only in this menu,
// and the 14-link panel ran past a 667px-tall screen with no scroll — the
// returning user couldn't reach it. Log in comes first, Help is in the menu,
// and the panel scrolls within the viewport.
describe("MobileNav — reachability", () => {
  it("puts Log in first and includes Help", () => {
    render(<MobileNav />);
    fireEvent.click(screen.getByRole("button", { name: /menu/i }));
    const links = screen.getAllByRole("link");
    expect(links[0]).toHaveTextContent(/^log in$/i);
    expect(screen.getByRole("link", { name: /^help$/i })).toHaveAttribute("href", "/help");
  });
});

import { readFileSync } from "fs";
import { join } from "path";
import { vi } from "vitest";

// The free plan ended on 2026-11-05 (lib/pricing FREE_PLAN_ENDED); this test
// covers the menu with it on. The ended menu is in test/free-plan-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), FREE_PLAN_ENDED: false }));
describe("marketing nav CSS", () => {
  const css = readFileSync(join(__dirname, "..", "app/styles/components.css"), "utf8");
  it("the burger menu never runs past the viewport", () => {
    expect(css).toMatch(/\.nav-burger-menu\s*\{[^}]*max-height:\s*calc\(100svh[^}]*overflow-y:\s*auto/);
  });
  it("the top links hand over to the burger at 1200px, before they stop fitting", () => {
    const from = css.indexOf("@media (max-width: 1200px)");
    expect(from).toBeGreaterThan(-1);
    const block = css.slice(from, css.indexOf("\n}", from));
    expect(block).toMatch(/\.nav-links\s*\{\s*display:\s*none/);
    expect(block).toMatch(/\.nav-burger-wrap\s*\{\s*display:\s*block/);
  });
});
