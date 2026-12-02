import { describe, it, expect } from "vitest";
import { computeAttention } from "@/lib/adminHealth";

// tpsSource defaults to a real core reading whenever the fixture says `live`,
// unless the test explicitly overrides it — every test in this file predates
// tpsSource and was written back when `live` alone meant "the number is
// real". Tests exercising the actual "live but unmeasured" state (the bug
// this file's crit-mislabel fix addresses) pass tpsSource explicitly.
const srv = (o: any) => ({
  server: { id: o.id, hostname: o.id, state: o.state, ...o.s }, ownerEmail: "",
  tps: o.tps ?? 0, mspt: o.mspt ?? 0, players: 0, live: !!o.live,
  tpsSource: "tpsSource" in o ? o.tpsSource : (o.live ? "TPS_SOURCE_CORE" : undefined),
});
const NOW = Date.parse("2026-07-10T00:10:00Z");

describe("computeAttention", () => {
  it("returns [] when everything is healthy (All clear)", () => {
    const servers = [srv({ id: "ok", state: "running", live: true, tps: 20, mspt: 3 })];
    expect(computeAttention(servers, NOW)).toEqual([]);
  });

  it("flags a live low-TPS server as an offender", () => {
    const servers = [srv({ id: "slow", state: "running", live: true, tps: 12.4, mspt: 55 })];
    const items = computeAttention(servers, NOW);
    expect(items).toHaveLength(1);
    expect(items[0].kind).toBe("offender");
    // Primary link = the full owner view; forensics rides as the secondary link.
    expect(items[0].href).toBe("/dashboard/servers/slow");
    expect(items[0].forensicsHref).toBe("/dashboard/admin/servers/slow");
  });

  it("flags a running server with no live tick stats", () => {
    const servers = [srv({ id: "quiet", state: "running", live: false })];
    expect(computeAttention(servers, NOW)[0].kind).toBe("not-reporting");
  });

  it("flags a server stuck in starting past the threshold", () => {
    const servers = [srv({ id: "stuck", state: "starting", s: { updatedAt: "2026-07-10T00:00:00Z" } })];
    expect(computeAttention(servers, NOW)[0].kind).toBe("stuck"); // 10 min > 5
  });

  it("does NOT flag a server only briefly in starting", () => {
    const servers = [srv({ id: "young", state: "starting", s: { updatedAt: "2026-07-10T00:08:00Z" } })];
    expect(computeAttention(servers, NOW)).toEqual([]); // 2 min < 5
  });

  it("flags quota/install/start errors", () => {
    const servers = [srv({ id: "q", state: "hibernated", s: { quotaExceeded: true } })];
    expect(computeAttention(servers, NOW)[0].kind).toBe("quota");
  });

  it("flags an install error as crit", () => {
    const servers = [srv({ id: "ie", state: "install_failed", s: { installError: true } })];
    const items = computeAttention(servers, NOW);
    expect(items[0].kind).toBe("install-error");
    expect(items[0].severity).toBe("crit");
  });

  // An agent node's success-path clear is a one-shot report; if it is lost the
  // text lingers on a server that installed fine — that is not an alert.
  it("ignores a leftover install error once the server is out of install_failed", () => {
    const servers = [srv({ id: "ok", state: "hibernated", s: { installError: true } })];
    const items = computeAttention(servers, NOW);
    expect(items.find((i) => i.kind === "install-error")).toBeUndefined();
  });

  it("flags a start error as crit", () => {
    const servers = [srv({ id: "se", state: "hibernated", s: { startError: true } })];
    const items = computeAttention(servers, NOW);
    expect(items[0].kind).toBe("start-error");
    expect(items[0].severity).toBe("crit");
  });

  it("flags a very-low-TPS offender as crit (tps < 10)", () => {
    const servers = [srv({ id: "crashing", state: "running", live: true, tps: 8 })];
    const items = computeAttention(servers, NOW);
    expect(items[0].kind).toBe("offender");
    expect(items[0].severity).toBe("crit");
  });

  // The exact bug this fix closes: `live=true, tps=0` used to always clear
  // `tps < 10` and pin a perfectly healthy server to the top of the crit
  // list, forever, for any server with pause-when-empty-seconds (or simply
  // on its first poll after start/wake) — a state that is completely normal,
  // not a crash.
  it("does NOT flag a live server with no TPS reading yet as a crit offender", () => {
    const servers = [srv({ id: "justwoke", state: "running", live: true, tps: 0, mspt: 3, tpsSource: undefined })];
    expect(computeAttention(servers, NOW)).toEqual([]);
  });

  it("still flags a live server with no TPS reading yet as an offender when MSPT alone is bad", () => {
    const servers = [srv({ id: "slow-no-tps", state: "running", live: true, tps: 0, mspt: 60, tpsSource: undefined })];
    const items = computeAttention(servers, NOW);
    expect(items).toHaveLength(1);
    expect(items[0].kind).toBe("offender");
    expect(items[0].detail).toMatch(/not measured yet/i);
    expect(items[0].tps).toBeUndefined();
  });

  it("sorts crit before warn", () => {
    const servers = [
      srv({ id: "warn", state: "running", live: true, tps: 15, mspt: 20 }), // offender warn
      srv({ id: "crit", state: "hibernated", s: { quotaExceeded: true } }),  // quota crit
    ];
    const items = computeAttention(servers, NOW);
    expect(items[0].severity).toBe("crit");
  });

  it("sorts offenders worst-first within the same severity (higher mspt first)", () => {
    const servers = [
      srv({ id: "a", state: "running", live: true, tps: 15, mspt: 60 }), // offender warn
      srv({ id: "b", state: "running", live: true, tps: 15, mspt: 90 }), // offender warn, worse
    ];
    const items = computeAttention(servers, NOW);
    expect(items).toHaveLength(2);
    expect(items[0].label).toBe("b"); // mspt 90 comes before mspt 60
    expect(items[1].label).toBe("a");
  });

  it("keeps a total order when a not-reporting item sits between two same-severity offenders", () => {
    const servers = [
      srv({ id: "off60", state: "running", live: true, tps: 15, mspt: 60 }),  // offender warn
      srv({ id: "nr", state: "running", live: false }),                       // not-reporting warn
      srv({ id: "off90", state: "running", live: true, tps: 15, mspt: 90 }),  // offender warn, worse
    ];
    const items = computeAttention(servers, NOW);
    expect(items.map((i) => i.label)).toEqual(["off90", "off60", "nr"]);
  });

  // The tie-break's own fabricated zero. Both servers are flagged on MSPT
  // alone and sit at the SAME mspt, so the TPS component decides — and one of
  // them has no TPS reading at all (a pause-when-empty world, or a first poll
  // after a wake). `(a.tps ?? 0) - (b.tps ?? 0)` scored that absence as 0.0,
  // the worst possible rate, and put a healthy server at the top of the admin's
  // worst-first list, above one genuinely slower.
  //
  // Both fixtures are deliberately WARN, not crit: at tps 4 the measured server
  // is crit (`measured && tps < 10`) and severity decides the order before the
  // tie-break is ever consulted — a first version of this test passed with the
  // defect still in place for exactly that reason, and only a mutation showed
  // it. tps 15 and mspt 60 keep both in the same severity band with an equal
  // MSPT, which is the only arrangement in which this comparator branch runs.
  it("ranks an offender with no TPS reading below one with a real low TPS at equal MSPT", () => {
    const servers = [
      srv({ id: "unmeasured", state: "running", live: true, tps: 0, mspt: 60, tpsSource: "TPS_SOURCE_UNSPECIFIED" }),
      srv({ id: "slow", state: "running", live: true, tps: 15, mspt: 60 }),
    ];
    const items = computeAttention(servers, NOW);
    expect(items.map((i) => i.severity)).toEqual(["warn", "warn"]); // the tie-break really is what decides
    expect(items.map((i) => i.label)).toEqual(["slow", "unmeasured"]);
    // And the detail line must not print a TPS it never measured.
    expect(items[1].detail).toBe("MSPT 60ms (TPS not measured yet)");
  });

  // Same shape, opposite input order: with a total order the result cannot
  // depend on which one the fleet listing happened to return first.
  it("ranks that pair the same way whichever order the fleet listing returns", () => {
    const servers = [
      srv({ id: "slow", state: "running", live: true, tps: 15, mspt: 60 }),
      srv({ id: "unmeasured", state: "running", live: true, tps: 0, mspt: 60, tpsSource: "TPS_SOURCE_UNSPECIFIED" }),
    ];
    expect(computeAttention(servers, NOW).map((i) => i.label)).toEqual(["slow", "unmeasured"]);
  });
});
