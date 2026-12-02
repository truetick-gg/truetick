// CPU color mirrors tpsColor's intent (green good → red bad): low usage is
// healthy headroom, high usage is near-saturation of the guaranteed quota.
export function cpuColor(pct: number): string {
  if (pct < 70) return "var(--grass)";
  if (pct < 90) return "var(--warn)";
  return "var(--bad)";
}

// "4.1" / "16" from megabytes. Up to one decimal; a whole-number GB value drops
// the trailing ".0" so a round figure (e.g. a 16 GB tier, a 3 GB heap cap)
// doesn't read as an oddly-precise "16.0" next to a genuinely fractional one.
// Exported so every GB figure in the panel — the RAM tile's used/limit pair AND
// the heap cap rendered right beside it — goes through one formatter instead of
// drifting into two conventions on the same line.
export function fmtGB(mb: number): string {
  const s = (mb / 1024).toFixed(1);
  return s.endsWith(".0") ? s.slice(0, -2) : s;
}

// No fmtRamGB any more: it returned "4.1 / 16 GB" as ONE string, and the metric
// strip renders that string at the tile's 24px display size, where a two-figure
// pair plus the unit is wider than a 177px cell and wrapped onto a second line
// (seen on prod v2026.08.28-2). Both RAM cells now compose the pair the way the
// Disk cell always did — value in .v, " / <limit> GB" in a 12px .u — so the
// unit no longer competes with the number for the same type size. fmtGB stays
// the single formatter for every GB figure.
