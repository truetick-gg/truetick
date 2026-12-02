import { render, screen, fireEvent, waitFor, act } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { TickHistoryPanel, REFRESH_MS } from "@/components/server/TickHistoryPanel";
import { chartHeight } from "@/components/server/TickChart";
import { bucketize, summarizeWindow, hhmm, THIN_SAMPLES_FLOOR, type TickHistoryPayload } from "@/lib/tick-buckets";
import type { TickMinute } from "@/lib/api";

const T0 = Date.parse("2026-08-01T00:00:00Z");
const MIN = 60_000;
function minute(over: Partial<TickMinute> & { minute: string }): TickMinute {
  return { tps: 20, msptMean: 10, msptP95: 12, players: 2, lagging: false, samples: 12, ...over };
}
function payloadOf(minutes: TickMinute[], hours = 24): TickHistoryPayload {
  const domainEndMs = T0 + hours * 3_600_000;
  const { buckets, bucketMinutes } = bucketize(minutes, { domainStartMs: T0, domainEndMs });
  return {
    hours, asOfMs: domainEndMs, domainStartMs: T0, domainEndMs, bucketMinutes, buckets,
    summary: summarizeWindow(minutes, { domainStartMs: T0, domainEndMs }),
    // Derived from the BUCKETS, matching the route handler's own contract
    // (B2 fix): a minute that doesn't survive into a bucket must not be able
    // to turn the p95 axis on in a fixture any more than it can in prod.
    hasP95: buckets.some((b) => (b.p95Max ?? 0) > 0),
  };
}
function stubFetch(payload: TickHistoryPayload | { fail: true }) {
  const fn = vi.fn().mockResolvedValue(
    "fail" in payload
      ? { ok: false, status: 500, json: async () => ({}) }
      : { ok: true, status: 200, json: async () => payload },
  );
  vi.stubGlobal("fetch", fn);
  return fn;
}

beforeEach(() => { vi.clearAllMocks(); localStorage.clear(); });
afterEach(() => { vi.unstubAllGlobals(); });

// Свёрнутая карточка — дефолт, поэтому почти каждому тесту в этом файле
// сначала нужно её раскрыть. Имя кнопки в свёрнутом виде включает чипы-сводку
// ("Tick health lagging 1 min"), поэтому матч по подстроке, а не по равенству.
function expand() {
  fireEvent.click(screen.getByRole("button", { name: /tick health/i }));
}

describe("TickHistoryPanel", () => {
  it("asks for 24h by default and names the server in the URL", async () => {
    const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
    render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(String(fetchMock.mock.calls[0][0])).toBe("/dashboard/servers/s1/tick-history?hours=24");
  });

  it("starts collapsed: no chart, no window switcher, aria says so", async () => {
    stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    await waitFor(() => expect(container.querySelector(".mcard")).toBeTruthy());

    const toggle = screen.getByRole("button", { name: /tick health/i });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(container.querySelector("svg")).toBeNull();
    expect(container.querySelector(".mchart-skeleton")).toBeNull();
    expect(screen.queryByRole("button", { name: "24h" })).toBeNull();
    expect(container.querySelector("#tick-health-body")).toBeNull();
  });

  // Review round 2, Important: the caret used to be the LAST child of a
  // `flex: 1` button, so it landed at the card's right edge and pushed the "?"
  // (a sibling of the button, since nested <button> is invalid HTML) past it —
  // which the design spec's own mockups said would sit right after the title.
  // The caret cannot leave the button (it has to be clickable), so the caret
  // moves left instead. This is a DOM-order fact, invisible to every other
  // assertion in this file.
  // Заголовок обязан нести чипы: без них каретка — единственный элемент
  // кнопки и «первый ребёнок» верен в любой реализации.
  it("puts the caret first inside the toggle, so the '?' stays next to the title", async () => {
    const minutes = [
      minute({ minute: new Date(T0).toISOString(), tps: 12.4, players: 14, samples: 3, lagging: true }),
      ...Array.from({ length: 59 }, (_, i) => minute({ minute: new Date(T0 + (i + 1) * MIN).toISOString() })),
    ];
    stubFetch(payloadOf(minutes, 1));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    await waitFor(() => expect(container.querySelectorAll(".mch-toggle .mchip").length).toBe(2));

    const kids = [...container.querySelector(".mch-toggle")!.children].map((e) => e.className);
    expect(kids[0]).toContain("mch-caret");
    expect(kids.filter((c) => c.includes("mch-caret")).length).toBe(1); // не осталась и в хвосте
  });

  it("opens the body, the switcher and the chart on a click, and closes them again", async () => {
    stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    await waitFor(() => expect(container.querySelector(".mcard")).toBeTruthy());

    expand();
    const toggle = screen.getByRole("button", { name: /tick health/i });
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(toggle.getAttribute("aria-controls")).toBe("tick-health-body");
    expect(container.querySelector("#tick-health-body")).toBeTruthy();
    expect(screen.getByRole("button", { name: "24h" })).toBeTruthy();
    await waitFor(() => expect(container.querySelector("svg")).toBeTruthy());

    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(container.querySelector("svg")).toBeNull();
  });

  it("refetches with the chosen window", async () => {
    const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
    render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));
    expand();
    fireEvent.click(screen.getByRole("button", { name: "7d" }));
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
    expect(String(fetchMock.mock.calls[1][0])).toContain("hours=168");
  });

  it("shows no chips and no prose for a clean window", async () => {
    // A full, contiguous hour of healthy minutes — not just 3 — or the
    // declared 1h domain outruns the data and manufactures a trailing gap
    // of its own (payloadOf anchors domainEndMs on `hours` from T0, so 3
    // minutes inside a 60-minute domain is not actually a clean window;
    // this fixture must fill the whole hour to genuinely have no gap).
    const minutes = Array.from({ length: 60 }, (_, i) => minute({ minute: new Date(T0 + i * MIN).toISOString() }));
    stubFetch(payloadOf(minutes, 1));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    await waitFor(() => expect(container.querySelector("svg")).toBeTruthy());
    expect(container.querySelectorAll(".mchip").length).toBe(0);
    expect(container.textContent).not.toContain("Worst stretch");
  });

  it("names only the states that occurred, and the worst stretch", async () => {
    // Same reason as the clean-window fixture above: fill the declared 1h
    // domain fully (one lagging/thin minute, 59 healthy ones) so the ONLY
    // states present are the two under test — not an accidental trailing
    // gap chip from a domain wider than the supplied minutes.
    const minutes = [
      minute({ minute: new Date(T0).toISOString(), tps: 12.4, players: 14, samples: 3, lagging: true }),
      ...Array.from({ length: 59 }, (_, i) => minute({ minute: new Date(T0 + (i + 1) * MIN).toISOString() })),
    ];
    stubFetch(payloadOf(minutes, 1));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    await waitFor(() => expect(container.querySelectorAll(".mchip").length).toBeGreaterThan(0));
    const labels = [...container.querySelectorAll(".mchip")].map((c) => c.textContent);
    // Exact set, not just containment: this test's own premise is "ONLY the
    // states that occurred" — a stray extra chip (e.g. an invented gap, or a
    // forbidden "healthy" verdict chip) must fail this test, not slide past
    // a permissive toContain.
    expect(labels).toEqual(["lagging 1 min", "1 thin minute"]);
    expect(container.textContent).toContain("Worst stretch");
    expect(container.textContent).toContain("14 players online");
  });

  it("carries the window's chips in the collapsed header", async () => {
    const minutes = [
      minute({ minute: new Date(T0).toISOString(), tps: 12.4, players: 14, samples: 3, lagging: true }),
      ...Array.from({ length: 59 }, (_, i) => minute({ minute: new Date(T0 + (i + 1) * MIN).toISOString() })),
    ];
    stubFetch(payloadOf(minutes, 1));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    await waitFor(() => expect(container.querySelectorAll(".mch-toggle .mchip").length).toBeGreaterThan(0));

    // Свёрнуто — значит тела нет, а чипы всё равно на экране: иначе лагающий
    // сервер не видно, не раскрыв блок.
    expect(container.querySelector("#tick-health-body")).toBeNull();
    expect([...container.querySelectorAll(".mch-toggle .mchip")].map((c) => c.textContent))
      .toEqual(["lagging 1 min", "1 thin minute"]);
  });

  // Review round 2, Critical: the header used to print a `no lagging minutes`
  // chip whenever a payload existed and windowChips came back empty. That is a
  // VERDICT, and tick-buckets.ts:285 states the rule it broke ("there is
  // deliberately no 'healthy' chip"). Worse, laggingMinutes counts only minutes
  // the CORE called lagging — Forge, NeoForge, Pumpkin and pre-1.20.3 Paper
  // never print that word, so their headers would have carried the chip at any
  // TPS, forever. Silence is the honest state.
  //
  // Раскрываем и ждём график: он — доказательство, что окно РЕАЛЬНО приехало.
  // Без этого «чипа нет» верно тривиально — до загрузки шапка пуста в любой
  // реализации, и тест был бы зелен против той самой, что мы чиним.
  it("shows no chip at all in the collapsed header for a clean window", async () => {
    const minutes = Array.from({ length: 60 }, (_, i) => minute({ minute: new Date(T0 + i * MIN).toISOString() }));
    stubFetch(payloadOf(minutes, 1));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    await waitFor(() => expect(container.querySelector("svg")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: /tick health/i })); // collapse again
    expect(container.querySelector("#tick-health-body")).toBeNull();
    expect(container.querySelectorAll(".mch-toggle .mchip").length).toBe(0);
    expect(container.textContent).not.toContain("no lagging");
  });

  // The case that made the old chip a lie rather than merely a verdict: a
  // server that is installing, started a minute ago, or woke from
  // scale-to-zero after sleeping longer than the window has ZERO minute rows.
  // summarizeWindow then returns all zeros, windowChips returns [], and the
  // header used to announce "no lagging minutes" about a window in which we
  // measured nothing at all — while the same card, expanded, correctly said
  // "No tick history in this window yet." Collapsing must not ADD a claim that
  // expanding removes.
  it("claims nothing in the collapsed header for a window with no measured minutes", async () => {
    stubFetch(payloadOf([]));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    await waitFor(() => expect(screen.getByText("No tick history in this window yet.")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: /tick health/i })); // collapse again
    expect(container.querySelectorAll(".mch-toggle .mchip").length).toBe(0);
    expect(container.textContent).not.toContain("no lagging");
  });

  // The one thing the positive branch is allowed to say, because it is a
  // MEASUREMENT: the window dipped BELOW the TPS warn floor — strictly `<`,
  // see tick-buckets.ts:210, so exactly 19.0 yields no chip at all
  // (lib/tps.ts, TPS_WARN_FLOOR = 19) — without the core ever calling itself
  // lagging — so windowChips is empty and yet the window is not clean. The
  // number is summary.worst.tpsMin, the same one the expanded body already
  // prints in its worst-stretch line; nothing new is invented here.
  it("names the window's low point in the collapsed header when the core never said 'lagging'", async () => {
    const minutes = Array.from({ length: 60 }, (_, i) =>
      minute({ minute: new Date(T0 + i * MIN).toISOString(), ...(i >= 10 && i <= 12 ? { tps: 18.2 } : {}) }));
    stubFetch(payloadOf(minutes, 1));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    await waitFor(() => expect(container.querySelectorAll(".mch-toggle .mchip").length).toBe(1));

    const chip = container.querySelector(".mch-toggle .mchip")!;
    // "low", not "min": `min 18.2 TPS` sits next to `lagging 1 min` in the
    // same row and the two leading words collide visually.
    expect(chip.textContent).toBe("low 18.2 TPS");
    expect(chip.getAttribute("data-tone")).toBe("warn");
  });

  it("claims nothing about the window before the window has loaded", () => {
    // Запрос, который никогда не завершается: «ещё не знаем» — это не
    // «всё хорошо». Пустая шапка честна, чип про отсутствие лага — нет.
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expect(container.querySelectorAll(".mchip").length).toBe(0);
    expect(container.textContent).not.toContain("no lagging minutes");
    expect(container.textContent).not.toContain("couldn't load");
  });

  it("says so in the collapsed header when the window couldn't be loaded", async () => {
    stubFetch({ fail: true });
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    await waitFor(() => expect(container.textContent).toContain("couldn't load"));
    expect(container.querySelectorAll(".mchip").length).toBe(0);
  });

  // Review round 1, Important finding: the branch order in CollapsedSummary
  // (payload checked BEFORE failed) has no test that reaches
  // payload !== null && failed === true while collapsed — the state a torn-off
  // background poll over an already-loaded window produces. Reachable in the
  // app: expand -> background poll fails while open -> user collapses again.
  // Test 4 above only ever has payload === null, so it cannot tell this order
  // from a swapped one. This test constructs that state directly: a good
  // mount load, then a failing poll while open, then collapse — and asserts
  // the chips survive instead of being replaced by "couldn't load".
  //
  // Review round 2, Important (second half): keeping them SILENTLY is its own
  // dishonesty. Collapsed cards deliberately do not poll, so after this exact
  // sequence the header can assert an hour-old window indefinitely with
  // nothing left running to correct it. The expanded body already says
  // "Couldn't refresh — showing the window fetched at HH:MM UTC."; the header
  // owes the same admission in its own register.
  it("keeps the window's chips after a failed background refresh, and marks them as not refreshed", async () => {
    vi.useFakeTimers();
    try {
      const minutes = [
        minute({ minute: new Date(T0).toISOString(), tps: 12.4, players: 14, samples: 3, lagging: true }),
        ...Array.from({ length: 59 }, (_, i) => minute({ minute: new Date(T0 + (i + 1) * MIN).toISOString() })),
      ];
      const good = payloadOf(minutes, 1);
      const fetchMock = vi.fn()
        .mockResolvedValueOnce({ ok: true, status: 200, json: async () => good })
        .mockResolvedValue({ ok: false, status: 500, json: async () => ({}) });
      vi.stubGlobal("fetch", fetchMock);

      let container!: HTMLElement;
      await act(async () => {
        ({ container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />));
      });
      await act(async () => { expand(); }); // opens; mount load already landed fresh, no 2nd fetch here

      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS); // the open-card poll fires and fails
      });

      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: /tick health/i })); // collapse again
      });

      expect([...container.querySelectorAll(".mch-toggle .mchip")].map((c) => c.textContent))
        .toEqual(["lagging 1 min", "1 thin minute"]);
      expect(container.textContent).not.toContain("couldn't load");
      // ...and they are not passed off as current.
      expect([...container.querySelectorAll(".mch-toggle .mch-note")].map((c) => c.textContent))
        .toEqual(["couldn't refresh"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("names WHY there is no p95 panel instead of leaving a silent hole", async () => {
    // Forge never prints a percentile tail at any version — an absence with a
    // permanent, core-specific reason, which must be on screen and must not
    // be the "not yet" wording that implies waiting would help.
    stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString(), msptP95: undefined })], 1));
    const { container } = render(
      <TickHistoryPanel serverId="s1" targetTps={20} serverType="FORGE" serverVersion="1.21.1" />,
    );
    expand();
    await waitFor(() => expect(container.querySelector("svg")).toBeTruthy());
    expect(container.textContent).toContain("This core doesn't report a p95 tail.");
  });

  it("says the tail is merely missing in THIS window on a core that could report one", async () => {
    stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString(), msptP95: undefined })], 1));
    const { container } = render(
      <TickHistoryPanel serverId="s1" targetTps={20} serverType="PAPER" serverVersion="1.21.1" />,
    );
    expand();
    await waitFor(() => expect(container.querySelector("svg")).toBeTruthy());
    expect(container.textContent).toContain("No p95 tail reported in this window yet.");
  });

  it("says it couldn't load rather than drawing anything when the fetch fails", async () => {
    stubFetch({ fail: true });
    render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    await waitFor(() => expect(screen.getByText("Couldn't load tick history.")).toBeTruthy());
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  });

  // B3 (final review): `failed` was never cleared on a window change, so a
  // user whose background refresh had just missed and who then switched
  // windows was told "Couldn't load tick history." about a request that had
  // not even been made yet for the new window.
  it("shows the loading state, not a stale error, after switching windows following a failed refresh", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce({ ok: false, status: 500, json: async () => ({}) })
      .mockReturnValueOnce(new Promise(() => {})); // the new window's own load, left pending on purpose
    vi.stubGlobal("fetch", fetchMock);
    render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    await waitFor(() => expect(screen.getByText("Couldn't load tick history.")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "7d" }));

    await waitFor(() => expect(screen.getByText("Loading tick history…")).toBeTruthy());
    expect(screen.queryByText("Couldn't load tick history.")).toBeNull();
  });

  it("reserves the chart's ACTUAL height while loading, not a guessed constant (N6)", () => {
    // A fetch that never settles, not stubFetch(payloadOf([])) — a resolved
    // stub still resolves on a later microtask tick that outlives this
    // synchronous test body, updating state outside any act() and printing a
    // spurious "not wrapped in act" warning for a test that isn't asserting
    // anything about the resolved state anyway. "While loading" means the
    // request is still pending; a promise that never settles says exactly
    // that and leaves nothing dangling for a later tick to trip over.
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    const skel = container.querySelector(".mchart-skeleton") as HTMLElement;
    expect(skel).toBeTruthy();
    // Before we've ever seen a payload we don't know if this server's core
    // reports a p95 tail — the panel assumes the taller (with-p95) shape,
    // the common case, rather than the old 220 constant that matched NEITHER
    // real height (266 with p95, 178 without).
    expect(skel.style.minHeight).toBe(`${chartHeight(true)}px`);
  });

  it("reserves the exact empty-window height, using the payload's own hasP95 (N6)", async () => {
    stubFetch(payloadOf([]));
    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    await waitFor(() => expect(screen.getByText("No tick history in this window yet.")).toBeTruthy());
    const skel = container.querySelector(".mchart-skeleton") as HTMLElement;
    // An empty window's payload still carries a real hasP95 (false here,
    // since bucketize([]) makes no buckets at all) — the skeleton can use
    // the exact value instead of a default guess.
    expect(skel.style.minHeight).toBe(`${chartHeight(false)}px`);
  });

  it("keeps a drawn chart when a background refresh fails, and dates it as stale", async () => {
    // Review finding: the render ternary used to test `failed` before
    // `!payload`, so a single missed 60s poll replaced a working chart with
    // the no-data error placeholder. The placeholder must appear ONLY when
    // there is nothing to show — a failed refresh over an already-drawn
    // window keeps the chart and says the data is stale instead.
    vi.useFakeTimers();
    try {
      const good = payloadOf([minute({ minute: new Date(T0).toISOString() })]);
      const fetchMock = vi.fn()
        .mockResolvedValueOnce({ ok: true, status: 200, json: async () => good })
        .mockResolvedValue({ ok: false, status: 500, json: async () => ({}) });
      vi.stubGlobal("fetch", fetchMock);

      let container!: HTMLElement;
      await act(async () => {
        ({ container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />));
      });
      await act(async () => { expand(); });
      expect(container.querySelector("svg")).toBeTruthy();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS);
      });

      // The chart survives — not replaced by the no-data placeholder.
      expect(container.querySelector("svg")).toBeTruthy();
      expect(screen.queryByText("Couldn't load tick history.")).toBeNull();
      // ...and the window it's showing is dated, since it's no longer fresh.
      expect(container.textContent).toContain(
        `Couldn't refresh. Showing the window fetched at ${hhmm(good.asOfMs)} UTC.`,
      );
    } finally {
      vi.useRealTimers();
    }
  });

  it("reveals the legend text behind the '?', unrewritten", () => {
    // Review finding: nothing asserted on LEGEND's actual content, so a
    // silent future rewrite of the popover text (beyond the one departure
    // from "verbatim" the plan now names and this string already reflects —
    // the gap sentence explains what a gap MEANS, since the count moved to
    // its own chip) would pass every other test in this file unnoticed.
    // A fetch that never settles: the "?" renders unconditionally regardless
    // of load state, so nothing here needs the fetch to resolve.
    //
    // N5 (final review): the dot text now says WHEN it applies — TickChart
    // only draws it at bucketMinutes === 1 (the 1h/6h windows), and the
    // legend used to describe it unconditionally, explaining a marker the
    // chart never shows on 24h/7d.
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    fireEvent.click(screen.getByRole("button", { name: "How to read this chart" }));
    expect(screen.getByText(
      "A gap means there is no tick rate for that stretch: the server didn't exist yet or was " +
      "asleep, or a rate couldn't be measured (common right after a start or wake, or at either edge " +
      "of the window). It isn't a failure. Red band = the core reported it wasn't keeping up. " +
      `On the 1h and 6h windows, where each bucket is a single minute, a faint dashed dot marks one ` +
      `built from fewer than ${THIN_SAMPLES_FLOOR} polls, a weaker reading than the rest of the line.`,
    )).toBeTruthy();
  });

  it("polls again after 60s", async () => {
    vi.useFakeTimers();
    try {
      const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
      await act(async () => {
        render(<TickHistoryPanel serverId="s1" targetTps={20} />);
      });
      await act(async () => { expand(); });
      expect(fetchMock).toHaveBeenCalledTimes(1);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS);
      });
      expect(fetchMock).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not poll while the tab is hidden", async () => {
    vi.useFakeTimers();
    // document.hidden is a getter inherited from the prototype in jsdom;
    // shadowing it with an own property is the standard way to flip it for a
    // test. Restored in the finally block so it doesn't leak into the next
    // test in this file (jsdom's document is shared across a whole file).
    Object.defineProperty(document, "hidden", { value: true, configurable: true });
    try {
      const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
      await act(async () => {
        render(<TickHistoryPanel serverId="s1" targetTps={20} />);
      });
      await act(async () => { expand(); });
      expect(fetchMock).toHaveBeenCalledTimes(1); // the initial load is unconditional

      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS);
      });
      expect(fetchMock).toHaveBeenCalledTimes(1); // the poll tick itself is skipped while hidden
    } finally {
      vi.useRealTimers();
      Object.defineProperty(document, "hidden", { value: false, configurable: true });
    }
  });

  it("stops polling after unmount (no fetch on a dead component)", async () => {
    vi.useFakeTimers();
    try {
      const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
      let unmount!: () => void;
      await act(async () => {
        ({ unmount } = render(<TickHistoryPanel serverId="s1" targetTps={20} />));
      });
      await act(async () => { expand(); });
      expect(fetchMock).toHaveBeenCalledTimes(1);

      unmount();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS * 3);
      });
      expect(fetchMock).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not poll while collapsed", async () => {
    vi.useFakeTimers();
    try {
      const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
      await act(async () => {
        render(<TickHistoryPanel serverId="s1" targetTps={20} />);
      });
      // Начальный запрос безусловен: свёрнутой шапке нечем быть честной без него.
      expect(fetchMock).toHaveBeenCalledTimes(1);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS * 3);
      });
      expect(fetchMock).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  // Review round 2, Minor: "does not poll while collapsed" only covers a card
  // that was NEVER opened — the interval is never created there, so it proves
  // nothing about tearing one down. The branch's headline efficiency claim is
  // about the expand -> collapse path, and that rested entirely on an
  // unasserted `clearInterval` in the poll effect's cleanup. Drop that cleanup
  // and every other test in this file still passes; this one sees 5 calls.
  it("stops polling once the card is collapsed again", async () => {
    vi.useFakeTimers();
    try {
      const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
      await act(async () => {
        render(<TickHistoryPanel serverId="s1" targetTps={20} />);
      });
      await act(async () => { expand(); });
      expect(fetchMock).toHaveBeenCalledTimes(1);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS); // open: the interval fires
      });
      expect(fetchMock).toHaveBeenCalledTimes(2);

      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: /tick health/i })); // collapse
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS * 3);
      });
      expect(fetchMock).toHaveBeenCalledTimes(2); // frozen: no interval left running
    } finally {
      vi.useRealTimers();
    }
  });

  it("refreshes on expand when the collapsed window has gone stale", async () => {
    vi.useFakeTimers();
    try {
      const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
      await act(async () => {
        render(<TickHistoryPanel serverId="s1" targetTps={20} />);
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS * 3);
      });
      expect(fetchMock).toHaveBeenCalledTimes(1);

      await act(async () => { expand(); });
      expect(fetchMock).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not refetch on expand when the data was just fetched", async () => {
    vi.useFakeTimers();
    try {
      const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
      await act(async () => {
        render(<TickHistoryPanel serverId="s1" targetTps={20} />);
      });
      await act(async () => { expand(); });
      // Свежесть меряется по клиентским часам последнего запроса, а не по
      // payload.asOfMs: asOfMs — конец окна на стороне сервера, и в фикстуре
      // он старше «сейчас» на пять суток. Сравнение с ним дало бы лишний запрос.
      expect(fetchMock).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  // Review round 1, Finding 1: no test ever left a load() in flight across an
  // expand/collapse transition, so the START-of-load stamp (as opposed to
  // on-success) had no regression coverage. A fetch that never resolves keeps
  // the initial load in flight through the whole test — if the stamp moved to
  // after setPayload, lastLoadAtRef would still read null at expand time, the
  // `since == null` branch would fire, and this would see 2 calls instead of 1.
  it("stamps lastLoadAtRef at the start of load, not on success", async () => {
    vi.useFakeTimers();
    try {
      const fetchMock = vi.fn(() => new Promise(() => {}));
      vi.stubGlobal("fetch", fetchMock);
      await act(async () => {
        render(<TickHistoryPanel serverId="s1" targetTps={20} />);
      });
      await act(async () => { expand(); });
      expect(fetchMock).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  // Review round 1, Finding 1 (second half): collapsing must NOT abort an
  // in-flight request — its result is still wanted by the (now hidden) card.
  // The fetch is resolved manually, and only AFTER a collapse, so a wrongful
  // abort on collapse would leave `ac.signal.aborted` true when the response
  // arrives, short-circuiting before setPayload — payload would stay null and
  // the later re-expand would show the loading skeleton instead of a chart.
  it("does not abort an in-flight request on collapse — its result still lands", async () => {
    let resolveFetch!: (v: { ok: boolean; status: number; json: () => Promise<TickHistoryPayload> }) => void;
    const fetchMock = vi.fn(() => new Promise((resolve) => { resolveFetch = resolve; }));
    vi.stubGlobal("fetch", fetchMock);
    const good = payloadOf([minute({ minute: new Date(T0).toISOString() })]);

    let container!: HTMLElement;
    await act(async () => {
      ({ container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />));
    });
    await act(async () => { expand(); }); // still the same in-flight request: fresh ref, no 2nd fetch
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /tick health/i })); // collapse, mid-flight
    });

    await act(async () => {
      resolveFetch({ ok: true, status: 200, json: async () => good });
      // Flush the fetch -> r.json() -> setPayload microtask chain by hand:
      // the card is collapsed right now, so nothing renders for a `waitFor`
      // to key off while that chain settles.
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /tick health/i })); // expand again
    });
    expect(container.querySelector("svg")).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  // Review round 1, Finding 2: every existing test that combines an `hours`
  // change with open === true has near-zero elapsed time since the last load,
  // so the staleness check in the polling effect is trivially fresh and the
  // declaration order of the two effects (load effect first, so it re-stamps
  // the ref before the polling effect reads it) was never actually exercised.
  // This test uses the hidden-tab path to go stale WHILE open (the interval
  // fires but skips its load), then changes the window. If the two effects
  // were swapped, the polling effect's setup would run first, see the stale
  // ref, and fire its own load on top of the load effect's — 3 calls instead
  // of 2.
  it("loads before polling on a window change, even once the open ref has gone stale", async () => {
    vi.useFakeTimers();
    // Same shadowing pattern as "does not poll while the tab is hidden".
    Object.defineProperty(document, "hidden", { value: true, configurable: true });
    try {
      const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
      await act(async () => {
        render(<TickHistoryPanel serverId="s1" targetTps={20} />);
      });
      await act(async () => { expand(); });
      expect(fetchMock).toHaveBeenCalledTimes(1);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(REFRESH_MS * 3);
      });
      // The interval ticked 3 times but skipped every load — hidden tab —
      // so lastLoadAtRef is now REFRESH_MS * 3 stale, call count unchanged.
      expect(fetchMock).toHaveBeenCalledTimes(1);

      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: "7d" }));
      });
      expect(fetchMock).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
      Object.defineProperty(document, "hidden", { value: false, configurable: true });
    }
  });

  it("reopens on the next mount once the user has opened it", async () => {
    const fetchMock = stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
    const first = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    expect(screen.getByRole("button", { name: /tick health/i }).getAttribute("aria-expanded")).toBe("true");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    first.unmount();
    // Считаем запросы ВТОРОГО монтирования отдельно: счётчик общий на оба.
    fetchMock.mockClear();

    const { container } = render(<TickHistoryPanel serverId="s2" targetTps={20} />);
    // Ключ глобальный, не на сервер: раскрыл однажды — раскрыто и на других.
    await waitFor(() => expect(container.querySelector("#tick-health-body")).toBeTruthy());
    expect(screen.getByRole("button", { name: /tick health/i }).getAttribute("aria-expanded")).toBe("true");
    // Review round 2, Minor: this is the ONLY mount where all three effects
    // interleave in one commit — the persistence effect sets open=true, the
    // load effect fires its request and stamps lastLoadAtRef, and the poll
    // effect sees open=false in that first commit and bails. React then
    // processes setOpen, re-runs the poll effect alone, and it must find the
    // ref FRESH and stay quiet. Exactly one request, therefore. If the stamp
    // ever moved from the start of load() to its success path, the re-run
    // would take the `since == null` branch and this would be 2.
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("stays collapsed on the next mount once the user has closed it again", async () => {
    stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
    const first = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    expand();
    expand();
    first.unmount();

    const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
    await waitFor(() => expect(container.querySelector(".mcard")).toBeTruthy());
    expect(container.querySelector("#tick-health-body")).toBeNull();
  });

  // Task 12: the panel does not fetch or own the diagnostics list itself —
  // it is a pure pass-through to TickChart, which is where the actual
  // domain-filtering and rendering happens (tick-chart.test.tsx covers
  // that). This only proves the prop actually reaches the chart.
  it("passes diagnostic markers straight through to the chart", async () => {
    stubFetch(payloadOf([minute({ minute: new Date(T0).toISOString() })]));
    const { container } = render(
      <TickHistoryPanel serverId="s1" targetTps={20} diagnostics={[{ id: "d1", createdAtMs: T0 + 10_000 }]} />,
    );
    expand();
    await waitFor(() => expect(container.querySelector("svg")).toBeTruthy());
    expect(container.querySelector("[data-testid='tc-diag-marker']")).toBeTruthy();
  });

  it("still toggles when localStorage is unavailable", () => {
    // Приватный режим и заблокированные хранилища бросают на любом обращении.
    // Панель от этого падать не должна — она просто перестаёт помнить.
    const boom = () => { throw new Error("SecurityError"); };
    const getItem = vi.spyOn(Storage.prototype, "getItem").mockImplementation(boom);
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(boom);
    try {
      // Запрос, который никогда не завершается — тот же приём, что и в
      // остальных синхронных тестах файла. Резолвящаяся заглушка садилась бы
      // на микротаск ПОСЛЕ тела теста и печатала act(...)-варнинг о состоянии,
      // про которое этот тест вообще ничего не утверждает.
      vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
      const { container } = render(<TickHistoryPanel serverId="s1" targetTps={20} />);
      expand();
      expect(container.querySelector("#tick-health-body")).toBeTruthy();
    } finally {
      getItem.mockRestore();
      setItem.mockRestore();
    }
  });
});
