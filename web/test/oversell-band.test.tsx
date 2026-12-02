import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import fs from "node:fs";
import path from "node:path";
import { OversellBand } from "@/components/landing/OversellBand";
import { arm, oversellRatio, benchRun } from "@/lib/bench";

describe("OversellBand", () => {
  it("prints the measured TPS of both arms", () => {
    render(<OversellBand />);
    expect(screen.getByText(String(arm("dedicated").stats.tpsAvg))).toBeInTheDocument();
    expect(screen.getByText(String(arm("oversubscribed").stats.tpsAvg))).toBeInTheDocument();
  });

  it("prints the ratio computed from the data", () => {
    render(<OversellBand />);
    expect(screen.getByText(new RegExp(oversellRatio().toFixed(2)))).toBeInTheDocument();
  });

  it("carries the provenance a citation needs", () => {
    const { container } = render(<OversellBand />);
    expect(container.textContent).toContain(benchRun.manifest.mcVersion);
    expect(container.textContent).toContain(benchRun.manifest.capturedAt.slice(0, 10));
  });

  it("links to the raw json and to the runs that were thrown out", () => {
    render(<OversellBand />);
    const hrefs = screen.getAllByRole("link").map(a => a.getAttribute("href"));
    expect(hrefs).toContain("/benchmarks/cpu-oversell/data.json");
    expect(hrefs.some(h => h?.includes("#rejected"))).toBe(true);
  });

  it("derives every figure from lib/bench rather than restating one", () => {
    const src = fs.readFileSync(
      path.join(process.cwd(), "components", "landing", "OversellBand.tsx"), "utf8");
    // Structural, not a snapshot of today's values: a denylist of the current
    // numbers goes inert the moment the harness is re-run, which is exactly
    // when a retyped figure would become a lie.
    for (const helper of ["arm(", "oversellRatio(", "benchRun.manifest"]) {
      expect(src, `component must read ${helper} from lib/bench`).toContain(helper);
    }
  });

  it("carries no decimal literal in its source at all", () => {
    const src = fs.readFileSync(
      path.join(process.cwd(), "components", "landing", "OversellBand.tsx"), "utf8");
    // Every measured figure this section shows is a decimal. None may be typed:
    // the only decimals on screen must arrive from lib/bench at render time.
    // Integer arguments (toFixed(2), slice(0, 10)) are unaffected by this rule.
    const decimals = src.match(/\d+\.\d+/g) ?? [];
    expect(decimals, `bare decimal literals in source: ${decimals.join(", ")}`).toEqual([]);
  });

  it("does not repeat the ~100-servers-per-core industry figure, which this run did not measure", () => {
    const { container } = render(<OversellBand />);
    expect(container.textContent).not.toMatch(/100 servers/i);
  });
});
