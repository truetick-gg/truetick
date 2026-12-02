import { describe, it, expect, vi } from "vitest";
import { render } from "@testing-library/react";
import fs from "node:fs";
import path from "node:path";

vi.mock("@/components/landing/HeroLive", () => ({ HeroLive: () => <div /> }));
vi.mock("@/components/landing/FreeRegions", () => ({ FreeRegions: () => <span /> }));

import Home from "@/app/(marketing)/page";
import { arm, oversellRatio } from "@/lib/bench";

// UI/UX audit 2026-09-23, landing: "Why others lag" and the measured band were
// two adjacent sections repeating one ratio; merged 2026-09-26 (founder's ok).
describe("home page — Why others lag is one section", () => {
  // The ✗/✓ comparison cards were cut in the landing compression (2026-11-09);
  // the section is the reason and the measurement.
  it("carries the reason and the measurement in #honesty", () => {
    const { container } = render(<Home />);
    const sec = container.querySelector("section#honesty")!;
    expect(sec).toBeTruthy();
    expect(sec.textContent).toContain("Why others lag");
    expect(sec.textContent).toContain(oversellRatio().toFixed(2));
    expect(sec.textContent).toContain(String(arm("oversubscribed").stats.tpsAvg));
    expect(sec.textContent).toMatch(/one thread/);
    expect(sec.querySelector("#oversell")).toBeTruthy(); // deep links to the band still land
  });

  it("has no second oversell section and says the ratio once", () => {
    const { container } = render(<Home />);
    expect(container.querySelectorAll("section#oversell")).toHaveLength(0);
    expect(container.textContent).not.toContain("We put three servers on one thread");
    const ratio = oversellRatio().toFixed(2);
    expect(container.textContent!.split(ratio).length - 1).toBe(1);
  });

  it("puts the plans first inside the home flow on phones only", () => {
    const { container } = render(<Home />);
    const flow = container.querySelector(".home-flow")!;
    expect(flow.querySelector(":scope > section#pricing")).toBeTruthy();
    const css = fs.readFileSync(path.join(__dirname, "..", "app/styles/landing.css"), "utf8");
    expect(css).toMatch(/\.home-flow \{ display: contents; \}/);
    expect(css).toMatch(/@media \(max-width: 600px\) \{\s*\.home-flow \{ display: flex; flex-direction: column; \}\s*\.home-flow > #pricing \{ order: -1; \}/);
  });
});
