import { render, screen, fireEvent, waitFor, act, within } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { DiagnosticsPanel, DIAG_REFRESH_MS } from "@/components/server/DiagnosticsPanel";
import { setAssistantAvailable } from "@/lib/assistant";
import type { Diagnostic } from "@/lib/api";

function measuredDiagnostic(over: Partial<Diagnostic> = {}): Diagnostic {
  return {
    id: "d1",
    createdAt: "2026-08-30T15:04:00Z",
    kind: "auto",
    depth: "counters",
    nodeId: "eu-3",
    coreType: "PAPER",
    mcVersion: "1.21.11",
    platformAbsent: "",
    throttledPct: 4.2,
    gcWallPct: 1.1,
    windowSeconds: 5,
    heapUsedBytes: 2_147_483_648,
    heapMaxBytes: 4_294_967_296,
    contentAbsent: "",
    tickingEntities: 481,
    // Categories, counts and caps are the live willowsmp capture (eu-3, Paper
    // 1.21.11) that internal/diagnose/content_test.go's rawMobCapsCapture and
    // rawEntityListCapture were taken from — not names composed to read well.
    //
    // The fixture this file shipped with used an INVENTED category, "animal".
    // Paper has no such category, and "animal" is the one word in the space
    // that happens to be grammatical in the singular — which is exactly what
    // hid a lever sentence reading "fewer creature to fight or farm" and
    // "fewer underground_water_creature to fight or farm" on every real
    // server. Ruling R20's rule (a fixture is a capture, never a composition)
    // applies to copy, not just to parsers.
    mobCaps: [
      { category: "monster", current: 218, cap: 160 },
      { category: "creature", current: 294, cap: 22 },
      { category: "ambient", current: 55, cap: 34 },
      { category: "axolotls", current: 0, cap: 11 },
      { category: "underground_water_creature", current: 17, cap: 11 },
      { category: "water_creature", current: 31, cap: 11 },
      { category: "water_ambient", current: 0, cap: 45 },
    ],
    topEntities: [
      { type: "minecraft:creeper", count: 75 },
      { type: "minecraft:zombie", count: 57 },
      { type: "minecraft:skeleton", count: 49 },
    ],
    ...over,
  };
}

function stubGet(items: Diagnostic[]) {
  const fn = vi.fn().mockResolvedValue({ ok: true, status: 200, json: async () => ({ diagnostics: items }) });
  vi.stubGlobal("fetch", fn);
  return fn;
}

// A fetch that never settles — same device TickHistoryPanel's own test file
// uses (e.g. "claims nothing about the window before the window has
// loaded"): these tests only care about what `initial` already renders, and
// a RESOLVING stub would still update state on a microtask AFTER the
// synchronous test body returns, outside any act() wrapper.
function neverResolves() {
  vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
}

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
  // Every test in this file uses serverId "s1"; reset the shared assistant-
  // availability store (web/lib/assistant.ts, review r1 finding 2) so the one
  // test below that flips it to true can't leak into any other test's render.
  setAssistantAvailable("s1", false);
});
afterEach(() => { vi.unstubAllGlobals(); });

// Свёрнутая карточка — дефолт (см. TickHistoryPanel.tsx:29's OPEN_KEY —
// тот же образец), поэтому каждый тест сначала раскрывает саму карточку...
function openCard() {
  fireEvent.click(screen.getByRole("button", { name: /lag diagnostics/i }));
}
// ...а затем — конкретный снапшот в списке, чтобы увидеть его разбор
// ("Клик раскрывает один разбор" — единственный открытый разбор за раз).
function openRow(id: string) {
  const row = screen.getByTestId("diagnostic-" + id);
  fireEvent.click(within(row).getByRole("button"));
}

describe("DiagnosticsPanel", () => {
  it("starts collapsed: no snapshot list, no fetch", () => {
    const fetchMock = stubGet([measuredDiagnostic()]);
    const { container } = render(<DiagnosticsPanel serverId="s1" initial={[measuredDiagnostic()]} />);
    expect(screen.getByRole("button", { name: /lag diagnostics/i }).getAttribute("aria-expanded")).toBe("false");
    expect(container.querySelector("#lag-diagnostics-body")).toBeNull();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  // The platform block renders FIRST. Not aesthetics: the owner's first
  // question is "is it you?", and answering it after three screens about
  // their mobs reads as changing the subject even when the numbers exonerate
  // us (spec §6).
  it("renders the platform block before the content block", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[measuredDiagnostic()]} />);
    openCard();
    openRow("d1");
    const body = screen.getByTestId("diagnostic-d1").textContent ?? "";
    expect(body.indexOf("Throttling")).toBeGreaterThan(-1);
    expect(body.indexOf("Ticking entities")).toBeGreaterThan(-1);
    expect(body.indexOf("Throttling")).toBeLessThan(body.indexOf("Ticking entities"));
  });

  // An unmeasured block says WHY in words. Neither a blank nor a zero: a
  // blank tells the owner nothing and a zero tells them something false.
  it("renders the absence reason instead of a zero", () => {
    neverResolves();
    const d = { ...measuredDiagnostic(), throttledPct: undefined, gcWallPct: undefined, heapUsedBytes: undefined, heapMaxBytes: undefined, platformAbsent: "node did not answer" };
    render(<DiagnosticsPanel serverId="s1" initial={[d]} />);
    openCard();
    openRow("d1");
    // All three platform rows (throttling, GC, heap) share the SAME reason —
    // it is one probe failure, not three different ones.
    expect(screen.getAllByText(/node did not answer/).length).toBeGreaterThan(0);
    expect(screen.queryByText("0%")).not.toBeInTheDocument();
  });

  // Every number carries its instrument and the time it was taken. A number
  // without a provenance is exactly what hard rule 5 forbids.
  it("shows the instrument and timestamp next to every number", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[measuredDiagnostic()]} />);
    openCard();
    openRow("d1");
    const row = screen.getByTestId("diagnostic-throttling").textContent ?? "";
    expect(row).toMatch(/over \d+s/);
    expect(row).toContain("2026-08-30");
  });

  // task-12b: the window shown next to throttling/GC must come from THIS
  // diagnosis' own measured windowSeconds, not a hardcoded frontend
  // constant. This test uses a window (11s) that never matches the old
  // PLATFORM_PROBE_WINDOW_S=5 constant — it would fail (still show "over
  // 5s") if that hardcode were ever reintroduced.
  it("shows the window from THIS diagnosis' own data, not a fixed constant", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[measuredDiagnostic({ windowSeconds: 11 })]} />);
    openCard();
    openRow("d1");
    const throttleRow = screen.getByTestId("diagnostic-throttling").textContent ?? "";
    const gcRow = screen.getByTestId("diagnostic-gc").textContent ?? "";
    expect(throttleRow).toMatch(/over 11s/);
    expect(throttleRow).not.toMatch(/over 5s/);
    expect(gcRow).toMatch(/over 11s/);
  });

  // A diagnosis with no measured window (windowSeconds undefined — the
  // platform block itself never ran) must not print a window clause at all:
  // the honest move is silence, not a fabricated or stale number. The rest
  // of the line — the instrument name and the timestamp — must still be
  // there.
  it("shows no window clause when windowSeconds is absent, but keeps the instrument and timestamp", () => {
    neverResolves();
    const d = measuredDiagnostic({ windowSeconds: undefined });
    render(<DiagnosticsPanel serverId="s1" initial={[d]} />);
    openCard();
    openRow("d1");
    const row = screen.getByTestId("diagnostic-throttling").textContent ?? "";
    expect(row).not.toMatch(/over \d+s/);
    expect(row).toContain("container cgroup stats");
    expect(row).toContain("2026-08-30");
  });

  // Review round 1, Important 1: mob caps used to show current/cap with no
  // instrument or timestamp at all. `paper mobcaps <world>` is its OWN RCON
  // call (internal/diagnose/content.go:170), a separate, unsigned
  // measurement from `paper entity list` above it — not a re-reference to
  // an already-signed number.
  it("carries an instrument and timestamp for mob caps too, not just throttling", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[measuredDiagnostic()]} />);
    openCard();
    openRow("d1");
    const row = screen.getByTestId("diagnostic-mobcaps").textContent ?? "";
    expect(row).toMatch(/mobcaps/i);
    expect(row).toContain("2026-08-30");
  });

  // Review round 1, Important 2: `topEntities` is sorted STRICTLY by count
  // (internal/diagnose/content.go:261) — nothing in the pipeline weighs by
  // compute cost, so a numerous-but-cheap type could easily outrank a
  // rare-but-expensive one. "heaviest"/"load" claim a computational fact we
  // never measured; the copy must describe only what the census actually
  // ordered by.
  it("describes the top entity type by count, never by computational weight", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[measuredDiagnostic()]} />);
    openCard();
    openRow("d1");
    const body = screen.getByTestId("diagnostic-d1").textContent ?? "";
    expect(body).not.toMatch(/heaviest/i);
    expect(body).not.toMatch(/\bload\b/i);
    expect(body).toMatch(/most numerous measured entity/i);
  });

  // Review round 1, Important 3: the note gated on the CURRENT serverType
  // prop (page.tsx's `s.type`), not the diagnostic's own d.coreType (the core
  // AS IT WAS at snapshot time). A server that was Paper when diagnosed and
  // is Vanilla now shows "This core has no content census" directly above
  // real, measured census data that contradicts it — a self-contradiction on
  // the one card built to prevent exactly that class of bug.
  //
  // The first fix moved the note from the row to the card header and this
  // test asserted on `getByTestId("diagnostic-d1").textContent` — the ROW's
  // subtree, which does not contain the header. It stayed green while the
  // contradiction was still on screen, two elements apart. That is ruling
  // R20's class one layer up: the region a test queries has to be at least as
  // wide as the claim it certifies. Scoped to the whole document now, which
  // is how the sibling tests below already query for this same string.
  it("does not contradict a real measured census with a stale current-core note", () => {
    neverResolves();
    // The diagnostic was taken on Paper (coreType) and carries real content
    // data; the CURRENT server (serverType, e.g. after a self-service core
    // switch) is Vanilla — the exact scenario review round 1 flagged.
    render(<DiagnosticsPanel serverId="s1" serverType="VANILLA" initial={[
      measuredDiagnostic({ coreType: "PAPER" }),
    ]} />);
    openCard();
    openRow("d1");
    expect(screen.queryByText(/no content census/i)).not.toBeInTheDocument();
    // ...and the real measured count is still shown.
    expect(screen.getByTestId("diagnostic-d1").textContent ?? "").toContain("481");
  });

  // The same contradiction with the row COLLAPSED. The note is a card-level
  // header, so it renders whether or not anything is expanded; a reader who
  // just opened the card sees "this core has no content census" sitting above
  // a list of censuses.
  it("does not claim a permanent census gap while snapshots are listed, even collapsed", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" serverType="VANILLA" initial={[
      measuredDiagnostic({ coreType: "PAPER" }),
    ]} />);
    openCard();
    expect(screen.queryByText(/no content census/i)).not.toBeInTheDocument();
  });

  // The constant's own doc comment says it states a permanent fact "before
  // any diagnosis has been run". An unknown core is not a known-absent one:
  // claiming "this core has no content census" about a core we cannot name
  // is a claim with no source behind it.
  it("makes no permanent-census claim about a core it does not know", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" serverType="" initial={[]} />);
    openCard();
    expect(screen.queryByText(/no content census/i)).not.toBeInTheDocument();
  });

  // Design doc §3: a snapshot carries core_type and mc_version AS THEY WERE
  // when it was taken, precisely because "a snapshot read after a core
  // upgrade describes a server that no longer exists". Both reached the TS
  // type and were then rendered nowhere, so the card could not tell the
  // reader which core its numbers describe.
  it("labels each snapshot with the core it was actually taken on", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" serverType="VANILLA" initial={[
      measuredDiagnostic({ coreType: "PAPER", mcVersion: "1.21.11", nodeId: "eu-3" }),
    ]} />);
    openCard();
    openRow("d1");
    const body = screen.getByTestId("diagnostic-d1").textContent ?? "";
    expect(body).toMatch(/PAPER/);
    expect(body).toMatch(/1\.21\.11/);
    // and it must be framed as the core AT THE TIME, not the current one —
    // the current core here is VANILLA.
    expect(body).toMatch(/at the time|when this|was taken/i);
  });

  // A snapshot that carries no core identity gets no label — not "unknown",
  // not a guess at the current serverType. Same rule as every other field on
  // this card: absent is absent.
  it("invents no core label when the snapshot carries none", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" serverType="PAPER" initial={[
      measuredDiagnostic({ coreType: "", mcVersion: "", nodeId: "" }),
    ]} />);
    openCard();
    openRow("d1");
    const body = screen.getByTestId("diagnostic-d1").textContent ?? "";
    expect(body).not.toMatch(/unknown/i);
    // The current core must not be borrowed to fill the gap.
    expect(body).not.toMatch(/PAPER/);
  });

  it("distinguishes auto and manual snapshots in the list", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[
      measuredDiagnostic({ id: "d1", kind: "auto" }),
      measuredDiagnostic({ id: "d2", kind: "manual", createdAt: "2026-08-30T15:10:00Z" }),
    ]} />);
    openCard();
    expect(within(screen.getByTestId("diagnostic-d1")).getByText(/auto/i)).toBeInTheDocument();
    expect(within(screen.getByTestId("diagnostic-d2")).getByText(/manual/i)).toBeInTheDocument();
  });

  it("says so honestly when there are no diagnostics yet", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[]} />);
    openCard();
    expect(screen.getByText(/no diagnostics yet/i)).toBeInTheDocument();
  });

  it("names the permanent content-census gap before any diagnostic has been run, for a non-Paper core", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" serverType="VANILLA" initial={[]} />);
    openCard();
    expect(screen.getByText(/no content census/i)).toBeInTheDocument();
  });

  it("does not claim a permanent content-census gap for Paper", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" serverType="PAPER" initial={[]} />);
    openCard();
    expect(screen.queryByText(/no content census/i)).not.toBeInTheDocument();
  });

  it("takes a manual diagnostic and shows it, marked manual, without a page reload", async () => {
    const fresh = measuredDiagnostic({ id: "d2", kind: "manual", createdAt: "2026-08-30T16:00:00Z" });
    const fetchMock = vi.fn((url: string, init?: RequestInit) => {
      if (init?.method === "POST") return Promise.resolve({ ok: true, status: 200, json: async () => fresh });
      return Promise.resolve({ ok: true, status: 200, json: async () => ({ diagnostics: [] }) });
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<DiagnosticsPanel serverId="s1" initial={[]} />);
    openCard();
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /diagnose now/i }));
    });
    await waitFor(() => expect(screen.getByTestId("diagnostic-d2")).toBeTruthy());
    expect(within(screen.getByTestId("diagnostic-d2")).getByText(/manual/i)).toBeInTheDocument();
  });

  // The control-plane's cooldown answers 429 with its OWN wording (grpc-gateway
  // JSON: {"code":8,"message":"..."}). The panel must surface that message
  // verbatim, not paraphrase it — the exact retry time is the whole point.
  it("shows the control-plane's own cooldown message on a 429, not a generic error", async () => {
    const fetchMock = vi.fn((url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        return Promise.resolve({
          ok: false, status: 429,
          text: async () => JSON.stringify({ code: 8, message: 'server "s1" was diagnosed too recently — try again at 2026-08-30T15:09:00Z' }),
        });
      }
      return Promise.resolve({ ok: true, status: 200, json: async () => ({ diagnostics: [] }) });
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<DiagnosticsPanel serverId="s1" initial={[]} />);
    openCard();
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /diagnose now/i }));
    });
    await waitFor(() => expect(screen.getByText(/try again at 2026-08-30T15:09:00Z/)).toBeInTheDocument());
  });

  it("polls the list only while open", async () => {
    vi.useFakeTimers();
    try {
      const fetchMock = stubGet([measuredDiagnostic()]);
      await act(async () => {
        render(<DiagnosticsPanel serverId="s1" initial={[measuredDiagnostic()]} />);
      });
      expect(fetchMock).not.toHaveBeenCalled();

      await act(async () => { openCard(); });
      const afterOpen = fetchMock.mock.calls.length;
      expect(afterOpen).toBeGreaterThan(0);

      await act(async () => { await vi.advanceTimersByTimeAsync(DIAG_REFRESH_MS); });
      expect(fetchMock.mock.calls.length).toBeGreaterThan(afterOpen);

      await act(async () => { openCard(); }); // collapse
      const afterCollapse = fetchMock.mock.calls.length;
      await act(async () => { await vi.advanceTimersByTimeAsync(DIAG_REFRESH_MS * 3); });
      expect(fetchMock.mock.calls.length).toBe(afterCollapse);
    } finally {
      vi.useRealTimers();
    }
  });

  it("lists the measured mob caps over their configured budget", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[measuredDiagnostic()]} />);
    openCard();
    openRow("d1");
    // 294/22 is real division of two measured numbers — not invented.
    expect(screen.getByText(/294\s*\/\s*22/)).toBeInTheDocument();
  });

  // The chart lives in a separate, independent card (TickHistoryPanel) with
  // no shared parent state — see TickChart.tsx's DIAGNOSTIC_SELECT_EVENT doc
  // comment. This proves the DiagnosticsPanel side of that wiring: it opens
  // itself and expands the named row when the event arrives, even though
  // nothing inside this panel dispatched it.
  it("opens and expands the right snapshot when a chart marker announces its id", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[
      measuredDiagnostic({ id: "d1" }),
      measuredDiagnostic({ id: "d2", kind: "manual", createdAt: "2026-08-30T15:10:00Z" }),
    ]} />);
    expect(screen.getByRole("button", { name: /lag diagnostics/i }).getAttribute("aria-expanded")).toBe("false");

    act(() => {
      window.dispatchEvent(new CustomEvent("tt:diagnostic-select", { detail: "d2" }));
    });

    expect(screen.getByRole("button", { name: /lag diagnostics/i }).getAttribute("aria-expanded")).toBe("true");
    expect(within(screen.getByTestId("diagnostic-d2")).getByText(/Throttling/)).toBeInTheDocument();
  });

  it("still toggles when localStorage is unavailable", () => {
    const boom = () => { throw new Error("SecurityError"); };
    const getItem = vi.spyOn(Storage.prototype, "getItem").mockImplementation(boom);
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(boom);
    try {
      neverResolves();
      const { container } = render(<DiagnosticsPanel serverId="s1" initial={[]} />);
      openCard();
      expect(container.querySelector("#lag-diagnostics-body")).toBeTruthy();
    } finally {
      getItem.mockRestore();
      setItem.mockRestore();
    }
  });

  // ── Copy (review round 2, Important 8) ────────────────────────────────────

  // PlatformRow wrapped every absence as "not measured (<reason>)", and the
  // narrow per-field reason was literally "not measured this round" — so the
  // GC row read "GC — not measured (not measured this round)". Besides the
  // stutter, "this round" promises a next round: for a container with no JVM
  // metrics endpoint attached, this absence is permanent, and telling the
  // owner to check back is telling them something we do not know.
  it("names an absent platform reading once, and promises no next round", () => {
    neverResolves();
    // The NARROW case: the platform block itself measured (throttling came
    // back), but GC and heap gates stayed closed. platformAbsent is empty.
    const d = measuredDiagnostic({
      platformAbsent: "", throttledPct: 4.2,
      gcWallPct: undefined, heapUsedBytes: undefined, heapMaxBytes: undefined,
    });
    render(<DiagnosticsPanel serverId="s1" initial={[d]} />);
    openCard();
    openRow("d1");

    const gc = screen.getByTestId("diagnostic-gc").textContent ?? "";
    const heap = screen.getByTestId("diagnostic-heap").textContent ?? "";
    for (const [name, row] of [["gc", gc], ["heap", heap]] as const) {
      expect(row, name).not.toMatch(/not measured\s*\(\s*not measured/i);
      expect(row, name).not.toMatch(/this round/i);
      // Exactly one "not measured" in the line, not two.
      expect((row.match(/not measured/gi) ?? []).length, name).toBe(1);
    }
    // The absent line still names the instrument that came up empty — the
    // same instrument the measured line names, so the two cannot drift.
    expect(gc).toMatch(/JVM GC exporter/);
    expect(heap).toMatch(/JVM heap gauge/);
    // Throttling DID measure here, so it must still show its number.
    expect(screen.getByTestId("diagnostic-throttling").textContent ?? "").toMatch(/4\.2%/);
  });

  // The whole-block reason is a real sentence from the probe and is shown
  // verbatim — it must not be reworded or double-wrapped either.
  it("shows the probe's own whole-block reason verbatim, without doubling it", () => {
    neverResolves();
    const d = measuredDiagnostic({
      platformAbsent: "could not read container stats: no such container",
      throttledPct: undefined, gcWallPct: undefined,
      heapUsedBytes: undefined, heapMaxBytes: undefined,
    });
    render(<DiagnosticsPanel serverId="s1" initial={[d]} />);
    openCard();
    openRow("d1");
    const row = screen.getByTestId("diagnostic-throttling").textContent ?? "";
    expect(row).toContain("could not read container stats: no such container");
    expect((row.match(/not measured/gi) ?? []).length).toBe(1);
  });

  // The flagship lever of the card, against the REAL category identifiers
  // Paper prints. "fewer {category} to fight or farm" is ungrammatical with
  // every one of them except the invented "animal" the old fixture used.
  it("writes the mob-cap lever so it reads correctly with real Paper category ids", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[measuredDiagnostic()]} />);
    openCard();
    openRow("d1");
    const body = screen.getByTestId("diagnostic-d1").textContent ?? "";

    // overCap (DiagnosticsPanel.tsx) sorts the capture by current/cap and
    // slices to the top 3, so only creature 294/22 (13.36x), water_creature
    // 31/11 (2.82x) and ambient 55/34 (1.62x) actually reach the lever list.
    // underground_water_creature (17/11, 1.55x) and monster (218/160, 1.36x)
    // rank 4th and 5th and are cut by the slice — asserting their absence
    // would hold no matter what the lever wording said, so this loop only
    // walks categories that are actually rendered.
    expect(body).toMatch(/creature/);
    for (const cat of ["creature", "water_creature", "ambient"]) {
      expect(body, cat).not.toContain(`fewer ${cat} to`);
      // Doubled backslash on purpose. Inside a TEMPLATE LITERAL, \\b is the
      // backspace escape, not a word boundary — the single-backslash version
      // compiled to /fewer creature(?!s)/, which cannot match the very
      // string it was written to forbid. A vacuous assertion sitting beside a
      // real one is the quietest way for a test to stop testing.
      expect(body, cat).not.toMatch(new RegExp(`fewer ${cat}\\b(?!s)`));
    }
    // The identifier is used as a NAMED CATEGORY, which reads correctly for
    // every id Paper prints, singular or plural.
    expect(body).toMatch(/creature category/);
  });

  // The same "this round" defect lived a second time in ContentBlock, two
  // functions from the platform one. The narrow content absence is not
  // transient either: execCensus refuses a response that reaches the
  // single-packet truncation margin (content.go's truncationRiskBytes), and a
  // world big enough to trip that trips it every round, forever.
  it("promises no next round for an absent census half either, and names the command", () => {
    neverResolves();
    // contentAbsent is EMPTY — the block ran; neither half came back.
    const d = measuredDiagnostic({
      contentAbsent: "", tickingEntities: undefined, topEntities: [], mobCaps: [],
    });
    render(<DiagnosticsPanel serverId="s1" initial={[d]} />);
    openCard();
    openRow("d1");

    const entities = screen.getByTestId("diagnostic-ticking-entities").textContent ?? "";
    const caps = screen.getByTestId("diagnostic-mobcaps").textContent ?? "";
    for (const [name, row] of [["entities", entities], ["mobcaps", caps]] as const) {
      expect(row, name).not.toMatch(/this round/i);
      expect((row.match(/not measured/gi) ?? []).length, name).toBe(1);
    }
    // Each half names the RCON command that came up empty — the same command
    // its measured line names.
    expect(entities).toMatch(/paper entity list/);
    expect(caps).toMatch(/paper mobcaps/);
  });

  // ── "Explain this" / assistant availability (review r1, Important 2) ──────
  //
  // AssistantPanel hides its own launch button when the thread isn't
  // available for this account (404 — not in the beta, not a member). Before
  // this fix "Explain this" rendered unconditionally, so a click could open a
  // drawer that would never actually appear. This card has no thread of its
  // own to ask, so it reads the shared store AssistantPanel writes instead.
  it("hides \"Explain this\" until the assistant is known available, then shows it", () => {
    neverResolves();
    render(<DiagnosticsPanel serverId="s1" initial={[]} />);
    openCard();
    expect(screen.queryByRole("button", { name: /explain this/i })).not.toBeInTheDocument();

    act(() => { setAssistantAvailable("s1", true); });
    expect(screen.getByRole("button", { name: /explain this/i })).toBeInTheDocument();
  });
});
