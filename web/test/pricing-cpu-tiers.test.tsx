import fs from "node:fs";
import path from "node:path";
import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";

vi.mock("@/components/landing/FreeRegions", () => ({ FreeRegions: () => null }));

import Pricing from "@/app/(marketing)/pricing/page";
import { CPU_TIERS } from "@/lib/pricing";

// /pricing publishes CPU per tier (honesty invariant: every number traces to
// config). The prod example configs are the in-repo copy of the boxes'
// cpuTiers; this pins the published table to BOTH of them, resolving burst the
// way lifecycle.BurstForRAM does: the explicit burst column when a row has
// one, else cpus × burstFactor.
type Row = { ramMb: number; baseline: number; burst: number };

function tiersFrom(file: string): Row[] {
  const src = fs.readFileSync(path.join(process.cwd(), "..", file), "utf8");
  const factor = Number(src.match(/^\s*burstFactor:\s*([\d.]+)/m)?.[1] ?? NaN);
  // Only the cpuTiers block: its list rows and comments, up to the next key
  // (diskTiers has `{ ramMb, … }` rows too).
  const after = src.slice(src.search(/^\s*cpuTiers:/m)).split("\n").slice(1);
  const end = after.findIndex((l) => !/^\s*(#|-\s*\{|$)/.test(l));
  const block = after.slice(0, end).join("\n");
  const rows: Row[] = [];
  for (const m of block.matchAll(/^\s*-\s*\{([^}]*ramMb:[^}]*)\}/gm)) {
    const kv = Object.fromEntries(
      m[1].split(",").map((p) => p.split(":").map((s) => s.trim())).filter((p) => p.length === 2),
    ) as Record<string, string>;
    const baseline = Number(kv.baseline ?? kv.cpus);
    rows.push({ ramMb: Number(kv.ramMb), baseline, burst: kv.burst ? Number(kv.burst) : baseline * factor });
  }
  return rows;
}

describe("CPU_TIERS mirrors the prod cpuTiers", () => {
  for (const file of ["config.prod.example.yaml", "config.agent.prod.example.yaml"]) {
    it(file, () => {
      const rows = tiersFrom(file);
      expect(rows.length).toBeGreaterThan(0);
      expect(rows.map((r) => r.ramMb / 1024)).toEqual(CPU_TIERS.map((t) => t.ramGb));
      for (const t of CPU_TIERS) {
        const r = rows.find((x) => x.ramMb === t.ramGb * 1024)!;
        expect({ gb: t.ramGb, baseline: r.baseline, burst: r.burst }).toEqual({ gb: t.ramGb, baseline: t.guaranteed, burst: t.burst });
      }
    });
  }
});

describe("/pricing tier table", () => {
  it("shows guaranteed and burst CPU on every row, never a placeholder", () => {
    render(<Pricing />);
    const row = screen.getByText("4 GB").closest("tr")!;
    expect(row.textContent).toContain("0.5 CPU");
    expect(row.textContent).toContain("2 CPU");
    const table = row.closest("table")!;
    const cells = [...table.querySelectorAll("tbody td")].map((td) => td.textContent);
    expect(cells).not.toContain("—");
    expect(table.querySelectorAll("tbody tr")).toHaveLength(CPU_TIERS.length);
  });
});
