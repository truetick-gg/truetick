export type SortDir = "asc" | "desc";

// Plain `<`/`>` can't compare a `string | number` union in TypeScript (operator
// requires both sides to be the same variant) — branch on typeof instead of
// widening/casting.
function rawCompare(a: number | string, b: number | string): number {
  if (typeof a === "number" && typeof b === "number") return a - b;
  return String(a).localeCompare(String(b));
}

export function compareNullsLast(
  a: number | string | null | undefined,
  b: number | string | null | undefined,
  dir: SortDir,
): number {
  const aNull = a === null || a === undefined;
  const bNull = b === null || b === undefined;
  if (aNull && bNull) return 0;
  if (aNull) return 1;
  if (bNull) return -1;
  const cmp = rawCompare(a, b);
  return dir === "asc" ? cmp : -cmp;
}

export function sortRows<T>(
  rows: T[],
  key: (row: T) => number | string | null | undefined,
  dir: SortDir,
): T[] {
  return [...rows].sort((x, y) => compareNullsLast(key(x), key(y), dir));
}
