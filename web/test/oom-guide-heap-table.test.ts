import { describe, it, expect } from "vitest";
import fs from "fs";
import path from "path";

// The OOM guide prints a heap-headroom table. Those numbers are not illustrative
// — they are what internal/provision/heap.go actually starts servers with
// (ADR-0040). Markdown can't call Go, so this test mirrors the formula and
// asserts the published table still matches it. If the divisor, floor or rounding
// in heap.go changes, this fails and the guide gets corrected instead of quietly
// becoming a false claim about our own behaviour.
//
// Mirrored from internal/provision/heap.go — keep in sync deliberately:
const HEAP_HEADROOM_DIVISOR = 5;
const HEAP_HEADROOM_FLOOR_MB = 1024;
const HEAP_ROUND_MB = 512;
const HEAP_MIN_MB = 512;

function heapMB(ramMB: number): number {
  let headroom = Math.floor(ramMB / HEAP_HEADROOM_DIVISOR);
  if (headroom < HEAP_HEADROOM_FLOOR_MB) headroom = HEAP_HEADROOM_FLOOR_MB;
  let heap = ramMB - headroom;
  heap -= heap % HEAP_ROUND_MB;
  if (heap < HEAP_MIN_MB) heap = HEAP_MIN_MB;
  return heap;
}

const GUIDE = path.join(process.cwd(), "content", "guides", "minecraft-server-out-of-memory.md");

describe("OOM guide heap table matches the sizing rule we actually ship", () => {
  const src = fs.readFileSync(GUIDE, "utf8");

  it("parses a table of tier / heap / reserved rows", () => {
    const rows = [...src.matchAll(/^\| (\d+) GB \| (\d+) MB \| (\d+) MB \|$/gm)];
    expect(rows.length, "the heap table was reworded — re-aim this parse, then re-check heap.go").toBeGreaterThanOrEqual(4);
  });

  it("every published row equals HeapMB() for that tier", () => {
    const rows = [...src.matchAll(/^\| (\d+) GB \| (\d+) MB \| (\d+) MB \|$/gm)];
    for (const [, gb, heap, reserved] of rows) {
      const ramMB = Number(gb) * 1024;
      expect(Number(heap), `heap for ${gb} GB`).toBe(heapMB(ramMB));
      expect(Number(reserved), `reserved for ${gb} GB`).toBe(ramMB - heapMB(ramMB));
    }
  });

  it("the heap is always strictly below the tier", () => {
    // The whole point of ADR-0040: heap == container limit is what caused the
    // kernel OOM-kill the guide describes.
    for (const mb of [2048, 4096, 8192, 16384, 24576, 32768]) {
      expect(heapMB(mb)).toBeLessThan(mb);
    }
  });
});
