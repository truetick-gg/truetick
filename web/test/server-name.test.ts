import { describe, expect, it, beforeAll, afterAll } from "vitest";
import { formatDay, isValidServerName, nameSuffix } from "@/lib/serverName";

// Read once, before any block below changes it.
const TZ_AT_LOAD = process.env.TZ;

describe("server name helpers", () => {
  it("accepts exactly one lower-case DNS label (the API's ValidLabel)", () => {
    for (const ok of ["quince", "a", "smp-2", "x".repeat(63)]) expect(isValidServerName(ok)).toBe(true);
    for (const bad of ["", "Quince", "-smp", "smp-", "pan_cake", "a.b", "x".repeat(64)]) expect(isValidServerName(bad)).toBe(false);
  });
  it("takes the suffix from the server's own hostname, never a hard-coded domain", () => {
    expect(nameSuffix("quince.truetick.gg")).toBe(".truetick.gg");
    expect(nameSuffix("quince.dev.truetick.gg")).toBe(".dev.truetick.gg");
    expect(nameSuffix("quince")).toBe("");
  });
  it("formats an API date in UTC", () => {
    expect(formatDay("2026-10-21T08:00:00Z")).toBe("Oct 21, 2026");
    expect(formatDay("")).toBe("");
  });
});

// fix round 2, M11: no established process.env.TZ pattern exists elsewhere in
// this repo (checked test/*.ts, vitest.config.ts, vitest.setup.ts) — this is
// the first. Scoped to this describe block only (not vitest.config.ts' test.env,
// which would silently shift every OTHER date-sensitive test in the suite,
// including ones that assume the host's own TZ). Fix round 1's 00:30Z/23:30Z
// cases only worked because the CI machine happens to run in UTC already —
// they would pass even with `timeZone: "UTC"` removed from formatDay, on a
// UTC host. Forcing Pacific/Kiritimati (UTC+14, the earliest civil timezone
// on Earth) makes the two dates below read a full calendar day later under
// the LOCAL zone if formatDay's explicit UTC override is ever dropped, no
// matter what timezone actually runs the test.
describe("formatDay pinned against a forced non-UTC TZ", () => {
  const originalTZ = process.env.TZ;
  beforeAll(() => {
    process.env.TZ = "Pacific/Kiritimati";
  });
  afterAll(() => {
    // `process.env.TZ = undefined` would store the string "undefined".
    if (originalTZ === undefined) delete process.env.TZ;
    else process.env.TZ = originalTZ;
  });

  it("still reads the UTC calendar day, not the local one", () => {
    expect(formatDay("2026-01-05T00:30:00Z")).toBe("Jan 5, 2026");
    expect(formatDay("2026-01-05T23:30:00Z")).toBe("Jan 5, 2026");
    expect(formatDay("2026-10-21T08:00:00Z")).toBe("Oct 21, 2026");
  });
});

// Parked minor (Task 18-20 re-review 2): the block above must hand TZ back
// exactly as it found it. Assigning `undefined` to a process.env key stores
// the STRING "undefined" — an invalid zone every later date test in this
// worker would then run under.
describe("the forced TZ is undone", () => {
  it("leaves process.env.TZ as it was before the file ran", () => {
    if (TZ_AT_LOAD === undefined) {
      expect("TZ" in process.env).toBe(false);
    } else {
      expect(process.env.TZ).toBe(TZ_AT_LOAD);
    }
  });
});
