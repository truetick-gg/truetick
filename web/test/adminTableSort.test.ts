import { describe, it, expect } from "vitest";
import { compareNullsLast, sortRows } from "@/lib/adminTableSort";

describe("compareNullsLast", () => {
  it("orders numbers ascending and descending", () => {
    expect(compareNullsLast(1, 2, "asc")).toBeLessThan(0);
    expect(compareNullsLast(2, 1, "asc")).toBeGreaterThan(0);
    expect(compareNullsLast(1, 2, "desc")).toBeGreaterThan(0);
    expect(compareNullsLast(1, 1, "asc")).toBe(0);
  });

  it("orders strings alphabetically", () => {
    expect(compareNullsLast("a", "b", "asc")).toBeLessThan(0);
    expect(compareNullsLast("b", "a", "asc")).toBeGreaterThan(0);
    expect(compareNullsLast("a", "b", "desc")).toBeGreaterThan(0);
  });

  it("puts null/undefined last regardless of direction", () => {
    expect(compareNullsLast(null, 5, "asc")).toBe(1);
    expect(compareNullsLast(5, null, "asc")).toBe(-1);
    expect(compareNullsLast(null, 5, "desc")).toBe(1);
    expect(compareNullsLast(5, null, "desc")).toBe(-1);
    expect(compareNullsLast(undefined, undefined, "asc")).toBe(0);
    expect(compareNullsLast(null, undefined, "desc")).toBe(0);
  });
});

describe("sortRows", () => {
  it("sorts by accessor, keeping nulls at the end in both directions", () => {
    const rows = [{ v: 3 }, { v: null as number | null }, { v: 1 }, { v: 2 }];
    expect(sortRows(rows, (r) => r.v, "asc").map((r) => r.v)).toEqual([1, 2, 3, null]);
    expect(sortRows(rows, (r) => r.v, "desc").map((r) => r.v)).toEqual([3, 2, 1, null]);
  });

  it("does not mutate the input array", () => {
    const rows = [{ v: 2 }, { v: 1 }];
    const copy = [...rows];
    sortRows(rows, (r) => r.v, "asc");
    expect(rows).toEqual(copy);
  });
});
