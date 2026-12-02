import { render, fireEvent, act } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import { TickChart } from "@/components/server/TickChart";
import { GAP_READOUT, THIN_SAMPLES_FLOOR, bucketize, summarizeWindow, type TickHistoryPayload } from "@/lib/tick-buckets";
import type { TickMinute } from "@/lib/api";

const T0 = Date.parse("2026-08-01T00:00:00Z");
const MIN = 60_000;
function minute(over: Partial<TickMinute> & { minute: string }): TickMinute {
  return { tps: 20, msptMean: 10, msptP95: 12, players: 2, lagging: false, samples: 12, ...over };
}
function at(i: number): string { return new Date(T0 + i * MIN).toISOString(); }

// jsdom 25 ships no PointerEvent constructor, so fireEvent.pointerMove()
// degrades to a bare Event and silently drops clientX — the one coordinate the
// crosshair test is about. Dispatch the event ourselves with the coordinate
// attached; React reads it off the native event. Local to this file on
// purpose: a polyfill in vitest.setup.ts would change the environment for
// every other test in the suite to serve one.
function pointerMoveAt(el: Element, clientX: number) {
  const ev = new Event("pointermove", { bubbles: true });
  Object.assign(ev, { clientX, clientY: 0 });
  fireEvent(el, ev);
}

function payloadOf(minutes: TickMinute[], hours = 1): TickHistoryPayload {
  const domainEndMs = T0 + hours * 3_600_000;
  const domainStartMs = T0;
  const { buckets, bucketMinutes } = bucketize(minutes, { domainStartMs, domainEndMs });
  return {
    hours, asOfMs: domainEndMs, domainStartMs, domainEndMs, bucketMinutes, buckets,
    summary: summarizeWindow(minutes, { domainStartMs, domainEndMs }),
    // Derived from the BUCKETS, matching the route handler's own contract
    // (B2 fix) — a minute that never survives into a bucket must not be able
    // to turn the p95 panel on in a fixture any more than it can in prod.
    hasP95: buckets.some((b) => (b.p95Max ?? 0) > 0),
  };
}

describe("TickChart", () => {
  it("draws the axis label fully inside the viewBox (regression: it was clipped)", () => {
    const { container } = render(<TickChart payload={payloadOf([minute({ minute: at(0) }), minute({ minute: at(1) })])} targetTps={20} />);
    const label = container.querySelector("[data-testid='tc-axis-label']") as SVGTextElement;
    const y = Number(label.getAttribute("y"));
    const size = Number(label.getAttribute("font-size"));
    // The old chart put the baseline at y=2 with a 10px font — the ascender
    // rendered above the viewBox and the label was cut in half on prod.
    expect(y).toBeGreaterThanOrEqual(size);
  });

  it("breaks the line where minutes are missing instead of drawing through", () => {
    const minutes = [minute({ minute: at(0) }), minute({ minute: at(1) }), minute({ minute: at(30) })];
    const { container } = render(<TickChart payload={payloadOf(minutes)} targetTps={20} />);
    expect(container.querySelectorAll("path[data-series='tps']").length).toBe(2);
    expect(container.querySelectorAll("[data-gap='true']").length).toBeGreaterThan(0);
  });

  it("marks the minutes the core called lagging, the band anchored at the bucket's own start (N2)", () => {
    const minutes = [minute({ minute: at(0), tps: 12, lagging: true }), minute({ minute: at(1) })];
    const { container } = render(<TickChart payload={payloadOf(minutes)} targetTps={20} />);
    const rects = container.querySelectorAll("[data-lagging='true']");
    expect(rects.length).toBe(1);
    // bucketMinutes is 1 here (60 minutes in a 1h window / 720 target), so
    // bucket 0's startMs is minute 0 itself, which maps to the plot's left
    // inset (PAD_X = 6). The old anchor (mid(b) - 2) put this about a third
    // of a bucket to the right of the minute it was marking on a 1h window.
    expect(Number(rects[0].getAttribute("x"))).toBeCloseTo(6, 1);
  });

  it("plots players as its own panel", () => {
    const minutes = [minute({ minute: at(0), players: 0 }), minute({ minute: at(1), players: 14 })];
    const { container } = render(<TickChart payload={payloadOf(minutes)} targetTps={20} />);
    expect(container.querySelectorAll("path[data-series='players']").length).toBe(1);
  });

  it("drops the p95 panel entirely when nothing in the window reported a tail", () => {
    const minutes = [minute({ minute: at(0), msptP95: undefined }), minute({ minute: at(1), msptP95: undefined })];
    const { container } = render(<TickChart payload={payloadOf(minutes)} targetTps={20} />);
    expect(container.querySelectorAll("path[data-series='mspt-p95']").length).toBe(0);
    expect(container.querySelector("svg")!.getAttribute("aria-label")).not.toContain("p95");
  });

  it("draws a min–max band only when a bucket covers more than one minute", () => {
    const oneMinute = payloadOf([minute({ minute: at(0) }), minute({ minute: at(1) })]);
    const { container: a } = render(<TickChart payload={oneMinute} targetTps={20} />);
    expect(a.querySelectorAll("[data-testid='tc-band']").length).toBe(0);

    const wide = payloadOf([minute({ minute: at(0), tps: 20 }), minute({ minute: at(1), tps: 12 })], 168);
    const { container: b } = render(<TickChart payload={wide} targetTps={20} />);
    expect(b.querySelectorAll("[data-testid='tc-band']").length).toBe(1);
  });

  // jsdom reports a zero-size box for every element, so the component's
  // pointer maths would divide by a zero width and resolve every hover to the
  // same bucket. Give the overlay a real width and use a fixture with buckets
  // far apart in time, so a pointer on the left and a pointer on the right must
  // read out DIFFERENT minutes — otherwise this test passes against any
  // implementation that always picks the first bucket.
  it("maps the pointer position to the bucket under it and reads it out as DOM text", () => {
    const minutes = [
      minute({ minute: at(0), tps: 12.4, msptP95: 41, players: 14, samples: 11, lagging: true }),
      minute({ minute: at(50), tps: 19.8, msptP95: 8, players: 2, samples: 12 }),
    ];
    const { container } = render(<TickChart payload={payloadOf(minutes)} targetTps={20} />);
    const overlay = container.querySelector("[data-testid='tc-overlay']") as SVGRectElement;
    overlay.getBoundingClientRect = () => ({ left: 0, top: 0, width: 720, height: 200, right: 720, bottom: 200, x: 0, y: 0, toJSON: () => ({}) });
    const readout = container.querySelector("[data-testid='tc-readout']")!;

    pointerMoveAt(overlay, 8);
    expect(readout.textContent).toContain("TPS 12.4 of 20");
    expect(readout.textContent).toContain("14 players");

    // 50 minutes into a 60-minute window — a different bucket, and the readout
    // must follow the pointer there.
    pointerMoveAt(overlay, 600);
    expect(readout.textContent).toContain("TPS 19.8 of 20");
    expect(readout.textContent).not.toContain("14 players");
  });

  // --- Final whole-branch review fixes ---

  it("draws a visible mark for a run of exactly one bucket, on every series (B1)", () => {
    // Common in this product, not an edge case: wake-on-join + idle-sleep
    // produces short awake stretches, and a server awake for one or two
    // minutes yields exactly one bucket. pathOf emits "M x,y" with no "L" for
    // a length-1 run, which SVG renders as nothing — the customer would see
    // an empty chart over data we hold.
    const payload = payloadOf([minute({ minute: at(0), players: 5, msptP95: 12 })]);
    expect(payload.buckets.length).toBe(1);
    const { container } = render(<TickChart payload={payload} targetTps={20} />);
    expect(container.querySelectorAll("[data-point='tps']").length).toBe(1);
    expect(container.querySelectorAll("[data-point='mspt-p95']").length).toBe(1);
    expect(container.querySelectorAll("[data-point='players']").length).toBe(1);
  });

  it("lets vertical scroll pass through the chart on touch instead of trapping it (N1)", () => {
    // touchAction: "none" meant a swipe starting on the (full-width, on
    // phone) chart did not scroll the page at all. "pan-y" keeps vertical
    // scroll working while still letting a horizontal drag reach the
    // crosshair.
    const { container } = render(
      <TickChart payload={payloadOf([minute({ minute: at(0) }), minute({ minute: at(1) })])} targetTps={20} />,
    );
    const svg = container.querySelector("svg") as unknown as HTMLElement;
    expect(svg.style.touchAction).toBe("pan-y");
  });

  it("draws gap markers on the p95 panel too, for a bucket that has TPS but lost its own tail (N3)", () => {
    const minutes = [
      minute({ minute: at(0), msptP95: 12 }),
      minute({ minute: at(1), msptP95: undefined }),
      minute({ minute: at(2), msptP95: 13 }),
    ];
    const { container } = render(<TickChart payload={payloadOf(minutes)} targetTps={20} />);
    // TPS has a reading for all three minutes — no TPS gap here.
    expect(container.querySelectorAll("path[data-series='tps']").length).toBe(1);
    // p95 breaks around the missing tail...
    expect(container.querySelectorAll("path[data-series='mspt-p95']").length).toBe(2);
    // ...and now actually draws a marker for that break, scoped to the p95
    // panel's own <g> so this can't pass by picking up the TPS panel's gaps.
    const p95Panel = container.querySelector("[data-testid='tc-p95-panel']")!;
    expect(p95Panel.querySelectorAll("[data-gap='true']").length).toBeGreaterThan(0);
  });

  it("marks a bucket built from too few samples as thin, and a full one not (B4: restored coverage)", () => {
    const thinPayload = payloadOf([minute({ minute: at(0), samples: THIN_SAMPLES_FLOOR - 1 })]);
    const { container: thin } = render(<TickChart payload={thinPayload} targetTps={20} />);
    expect(thin.querySelectorAll("[data-thin='true']").length).toBe(1);

    const fullPayload = payloadOf([minute({ minute: at(0), samples: 12 })]);
    const { container: full } = render(<TickChart payload={fullPayload} targetTps={20} />);
    expect(full.querySelectorAll("[data-thin='true']").length).toBe(0);
  });

  it("reads out GAP_READOUT, not an implied 0 TPS, when the crosshair sits over an empty stretch (B4: restored coverage)", () => {
    const minutes = [minute({ minute: at(0) }), minute({ minute: at(50) })];
    const { container } = render(<TickChart payload={payloadOf(minutes)} targetTps={20} />);
    const overlay = container.querySelector("[data-testid='tc-overlay']") as SVGRectElement;
    overlay.getBoundingClientRect = () => ({ left: 0, top: 0, width: 720, height: 200, right: 720, bottom: 200, x: 0, y: 0, toJSON: () => ({}) });
    const readout = container.querySelector("[data-testid='tc-readout']")!;
    // 300px into a 720-wide, 6px-padded plot on a 60-minute window lands
    // inside the gap between minute 0 and minute 50.
    pointerMoveAt(overlay, 300);
    expect(readout.textContent).toBe(GAP_READOUT);
  });

  // --- Responsive width (the chart used to render at a hardcoded 720px
  // regardless of its parent's actual width, leaving dead space on the
  // right on any wider container) ---

  it("does not pin the svg to a fixed pixel width — CSS decides the rendered size", () => {
    const { container } = render(<TickChart payload={payloadOf([minute({ minute: at(0) }), minute({ minute: at(1) })])} targetTps={20} />);
    const svg = container.querySelector("svg")!;
    // The direct inverse of the defect: a `width="720"` (or any other bare
    // number) attribute pins the rendered CSS width regardless of the
    // parent's actual size. Asserting "no such attribute" rather than "the
    // attribute equals some computed value" keeps this a rule, not a
    // snapshot of today's fallback constant.
    const widthAttr = svg.getAttribute("width");
    expect(widthAttr === null || !/^\d+(\.\d+)?(px)?$/.test(widthAttr)).toBe(true);
  });

  it("widens the viewBox to match a resized container and leaves the height alone", () => {
    // jsdom has no ResizeObserver at all (see the guard this drives in the
    // component) — stand one up ourselves so the test can fire an
    // observation by hand instead of relying on real layout, which jsdom
    // never performs either.
    const observers: ResizeObserverCallback[] = [];
    class StubResizeObserver {
      constructor(cb: ResizeObserverCallback) { observers.push(cb); }
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal("ResizeObserver", StubResizeObserver);
    try {
      const { container } = render(
        <TickChart payload={payloadOf([minute({ minute: at(0) }), minute({ minute: at(1) })])} targetTps={20} />,
      );
      const svg = container.querySelector("svg")!;
      const before = svg.getAttribute("viewBox")!.split(" ").map(Number);
      const [, , widthBefore, heightBefore] = before;

      act(() => {
        observers.forEach((cb) => cb(
          [{ contentRect: { width: 1112 } } as ResizeObserverEntry],
          {} as ResizeObserver,
        ));
      });

      const after = svg.getAttribute("viewBox")!.split(" ").map(Number);
      const [, , widthAfter, heightAfter] = after;

      // Both halves of the requirement, in one test: a chart that merely
      // scaled proportionally with its container would also change width —
      // only an UNCHANGED height alongside the widened viewBox proves the
      // fix is shaped as "wider timeline, same height" and not "bigger
      // chart".
      expect(widthAfter).toBe(1112);
      expect(widthAfter).not.toBe(widthBefore);
      expect(heightAfter).toBe(heightBefore);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("keeps interior geometry in sync with the measured width, not stuck on the old constant", () => {
    // Neither test above would catch a missed substitution in a CHILD
    // element: test 1 only looks at the <svg>'s own `width` attribute, test
    // 2 only at its `viewBox`. A panel rule's x2, the right-edge label's x,
    // or the overlay rect's width left on a literal 720 would relocate the
    // original bug into a single drawn primitive while both of those pass.
    const observers: ResizeObserverCallback[] = [];
    class StubResizeObserver {
      constructor(cb: ResizeObserverCallback) { observers.push(cb); }
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal("ResizeObserver", StubResizeObserver);
    try {
      const { container } = render(
        <TickChart payload={payloadOf([minute({ minute: at(0) }), minute({ minute: at(1) })])} targetTps={20} />,
      );
      act(() => {
        observers.forEach((cb) => cb(
          [{ contentRect: { width: 1112 } } as ResizeObserverEntry],
          {} as ResizeObserver,
        ));
      });

      const svg = container.querySelector("svg")!;
      // Compared against the viewBox's OWN (measured) width, not a second
      // literal 1112 — the rule under test is "interior geometry tracks the
      // outer coordinate space", not "everything happens to equal 1112
      // today".
      const viewBoxWidth = Number(svg.getAttribute("viewBox")!.split(" ")[2]);

      // The right-edge axis label — the only text with textAnchor="end" —
      // is drawn at x={width}.
      const edgeLabel = svg.querySelector('text[text-anchor="end"]')!;
      expect(Number(edgeLabel.getAttribute("x"))).toBe(viewBoxWidth);

      // The crosshair overlay rect spans the full plot width.
      const overlay = container.querySelector('[data-testid="tc-overlay"]')!;
      expect(Number(overlay.getAttribute("width"))).toBe(viewBoxWidth);

      // The TPS panel's own bottom rule (the first <line> in document
      // order — drawn before any gap marker or crosshair line) spans x1=0
      // to x2=width.
      const panelRule = svg.querySelector("line")!;
      expect(Number(panelRule.getAttribute("x2"))).toBe(viewBoxWidth);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  // Task 12: markers for lag-diagnostics auto-snapshots. Same principle as
  // hasP95 in tick-history/route.ts — "derived from the buckets the chart
  // actually draws, not from raw rows" — so a snapshot outside the domain,
  // or landing in a stretch the chart has no bucket for at all (no tick
  // data there, e.g. the server was asleep), must not get a marker.
  describe("diagnostic markers", () => {
    it("draws a marker only for a snapshot whose time falls inside a bucket the chart actually drew", () => {
      // Two 1-minute buckets exist: minute 0 and minute 1. Minute 20 has no
      // data at all, so there is no bucket there even though it sits inside
      // the 1h domain.
      const minutes = [minute({ minute: at(0) }), minute({ minute: at(1) })];
      const payload = payloadOf(minutes);
      const { container } = render(
        <TickChart payload={payload} targetTps={20} diagnostics={[
          { id: "in-bucket", createdAtMs: T0 + 30_000 },
          { id: "before-domain", createdAtMs: T0 - 10 * MIN },
          { id: "in-a-data-gap", createdAtMs: T0 + 20 * MIN },
        ]} />,
      );
      const markers = container.querySelectorAll("[data-testid='tc-diag-marker']");
      expect(markers.length).toBe(1);
      expect(markers[0].getAttribute("data-diagnostic-id")).toBe("in-bucket");
    });

    it("draws nothing when no diagnostics prop is passed at all", () => {
      const { container } = render(<TickChart payload={payloadOf([minute({ minute: at(0) })])} targetTps={20} />);
      expect(container.querySelectorAll("[data-testid='tc-diag-marker']").length).toBe(0);
    });

    it("is clickable and announces the diagnostic id, for the panel that owns the detail view to react to", () => {
      const payload = payloadOf([minute({ minute: at(0) })]);
      const { container } = render(
        <TickChart payload={payload} targetTps={20} diagnostics={[{ id: "d7", createdAtMs: T0 + 10_000 }]} />,
      );
      const handler = vi.fn();
      window.addEventListener("tt:diagnostic-select", handler as EventListener);
      try {
        const marker = container.querySelector("[data-testid='tc-diag-marker']")!;
        fireEvent.click(marker);
        expect(handler).toHaveBeenCalledTimes(1);
        expect((handler.mock.calls[0][0] as CustomEvent).detail).toBe("d7");
      } finally {
        window.removeEventListener("tt:diagnostic-select", handler as EventListener);
      }
    });

    // Markers render AFTER the hover overlay in document order, so they sit
    // on top of it and actually receive the click — otherwise the
    // full-chart transparent overlay (tc-overlay, used for the crosshair)
    // would swallow every pointer event before a marker underneath it ever
    // saw one.
    it("paints markers after the hover overlay so they are not swallowed by it", () => {
      const payload = payloadOf([minute({ minute: at(0) })]);
      const { container } = render(
        <TickChart payload={payload} targetTps={20} diagnostics={[{ id: "d7", createdAtMs: T0 + 10_000 }]} />,
      );
      const svg = container.querySelector("svg")!;
      const overlay = container.querySelector("[data-testid='tc-overlay']")!;
      const marker = container.querySelector("[data-testid='tc-diag-marker']")!;
      const kids = [...svg.querySelectorAll("*")];
      expect(kids.indexOf(marker)).toBeGreaterThan(kids.indexOf(overlay));
    });
  });
});
