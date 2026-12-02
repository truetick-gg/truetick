import type { CSSProperties } from "react";

// Decorative twinkling cells for the body pixel grid (spec
// docs/superpowers/specs/2026-07-10-grid-twinkle-background-design.md).
// Server component: static spans only, zero client JS.
//
// Grid anchor math (must match base.css body background): 28px tiles,
// `background-position: center top` → vertical grid lines at
// 50% - 14px + n*28px, horizontal lines at m*28px from the document top.
//
// Vertical positions are in vh, NOT % of page height: per-screen density is
// then constant regardless of page length. The layer covers the first BANDS
// viewport-heights; shorter pages clip the tail via the layer's
// overflow:hidden, and the far tail of very long pages has no twinkles
// (acceptable for docs/blog articles).

type Cell = {
  gx: number; // cell column offset from viewport center (negative = left)
  ty: number; // vertical position, vh from document top (CSS snaps to 28px rows)
  dur: number; // twinkle cycle, seconds — drawn from a pairwise-coprime set
  delay: number; // phase shift, seconds (negative = start mid-cycle)
};

// Pairwise-coprime durations (all prime): the combined pattern repeats only
// at the set's LCM (~86 days), so the constellation never reads as a loop.
const DURATIONS = [7, 11, 13, 17, 19, 23];
const BANDS = 8; // viewport-heights covered from the top of the page
const PER_BAND = 32; // cells per viewport-height (~13 visible at once, ~9 at full peak)

// Deterministic LCG (Numerical Recipes constants): the constellation must be
// identical on every render — no Math.random in a server component.
function lcg(seed: number): () => number {
  let s = seed >>> 0;
  return () => ((s = (s * 1664525 + 1013904223) >>> 0) / 2 ** 32);
}

// Exported for tests: they assert the invariants the stylesheet relies on
// (duration set, negative delays, side balance, mobile-visible share).
export const CELLS: Cell[] = (() => {
  const rnd = lcg(0x74727565); // "true"
  const cells: Cell[] = [];
  for (let i = 0; i < BANDS * PER_BAND; i++) {
    // Pair-wise side flip (--, ++, --, …) keeps BOTH the full set and the
    // quiet (i % 3 !== 2) subset balanced across viewport sides.
    const side = i % 4 < 2 ? -1 : 1;
    const gx = side * (1 + Math.floor(rnd() * 26));
    const band = Math.floor(i / PER_BAND);
    const slot = i % PER_BAND;
    const ty = Math.round((band + (slot + rnd()) / PER_BAND) * 100);
    const dur = DURATIONS[Math.floor(rnd() * DURATIONS.length)];
    // Clamp away from zero so every cell starts mid-cycle (delay < 0).
    const delay = -Math.round((0.5 + rnd() * (dur - 1)) * 10) / 10;
    cells.push({ gx, ty, dur, delay });
  }
  return cells;
})();

// Panel variant: drop every third cell; .twinkle-quiet also halves the peak.
const quietKeep = (_: Cell, i: number) => i % 3 !== 2;

// bands: how many viewport-heights from the top carry cells (default: all
// BANDS). The marketing home passes 1 — its first screen only.
export function GridTwinkle({ quiet = false, bands = BANDS }: { quiet?: boolean; bands?: number }) {
  const base = quiet ? CELLS.filter(quietKeep) : CELLS;
  const cells = bands >= BANDS ? base : base.filter((c) => c.ty < bands * 100);
  return (
    <div className={quiet ? "twinkle twinkle-quiet" : "twinkle"} aria-hidden="true">
      {cells.map((c, i) => (
        <i
          key={i}
          style={
            {
              "--gx": c.gx,
              "--ty": `${c.ty}vh`,
              "--dur": `${c.dur}s`,
              "--delay": `${c.delay}s`,
            } as CSSProperties
          }
        />
      ))}
    </div>
  );
}
