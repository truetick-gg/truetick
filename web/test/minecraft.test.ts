import { describe, expect, it, vi, beforeEach } from "vitest";
import fs from "fs";
import path from "path";

vi.mock("server-only", () => ({}));

beforeEach(() => {
  vi.resetModules();
  vi.unstubAllGlobals();
});

function stubFetch(payload: unknown) {
  const fn = vi.fn().mockResolvedValue({ ok: true, json: async () => payload, text: async () => "" });
  vi.stubGlobal("fetch", fn);
  return fn;
}

describe("versionOptions", () => {
  it("pins LATEST first and keeps the live list newest-first", async () => {
    const { versionOptions } = await import("@/lib/minecraft");
    expect(versionOptions(["1.21.4", "1.21.1", "1.0"])).toEqual(["LATEST", "1.21.4", "1.21.1", "1.0"]);
  });

  it("drops a stray LATEST in the source so it appears exactly once", async () => {
    const { versionOptions } = await import("@/lib/minecraft");
    expect(versionOptions(["LATEST", "1.21.4"])).toEqual(["LATEST", "1.21.4"]);
  });

  it("dedups repeated versions", async () => {
    const { versionOptions } = await import("@/lib/minecraft");
    expect(versionOptions(["1.21.4", "1.21.4", "1.21.1"])).toEqual(["LATEST", "1.21.4", "1.21.1"]);
  });

  it("falls back to FALLBACK_VERSIONS when the list is empty or absent", async () => {
    const { versionOptions, FALLBACK_VERSIONS } = await import("@/lib/minecraft");
    expect(versionOptions([])).toEqual(["LATEST", ...FALLBACK_VERSIONS]);
    expect(versionOptions(undefined)).toEqual(["LATEST", ...FALLBACK_VERSIONS]);
  });
});

describe("getMinecraftVersions", () => {
  it("returns the versions list and latest from the API", async () => {
    const fetchMock = stubFetch({ versions: ["1.21.4", "1.21.1"], latest: "1.21.4" });
    const { getMinecraftVersions } = await import("@/lib/api");
    const r = await getMinecraftVersions();
    expect(r).toEqual({ versions: ["1.21.4", "1.21.1"], latest: "1.21.4" });
    expect(String(fetchMock.mock.calls[0][0])).toContain("/v1/minecraft/versions");
  });

  it("coerces missing fields to safe empties", async () => {
    stubFetch({});
    const { getMinecraftVersions } = await import("@/lib/api");
    const r = await getMinecraftVersions();
    expect(r).toEqual({ versions: [], latest: "" });
  });
});

describe("tickCapableCore", () => {
  it("treats Paper-family and Forge-family cores as capable at any version", async () => {
    const { tickCapableCore } = await import("@/lib/minecraft");
    for (const t of ["PAPER", "PURPUR", "FORGE", "NEOFORGE"]) {
      expect(tickCapableCore(t, "1.16.5")).toBe(true);
    }
  });

  it("gates Vanilla and Fabric on the 1.20.3 `tick` command", async () => {
    const { tickCapableCore } = await import("@/lib/minecraft");
    expect(tickCapableCore("VANILLA", "1.21.1")).toBe(true);
    expect(tickCapableCore("FABRIC", "1.20.3")).toBe(true);
    expect(tickCapableCore("FABRIC", "1.20.1")).toBe(false);
    expect(tickCapableCore("VANILLA", "1.19.2")).toBe(false);
    expect(tickCapableCore("VANILLA", "1.20")).toBe(false);
  });

  it("does not claim incapability for a version it cannot read", async () => {
    // LATEST/SNAPSHOT/weekly builds are all >= 1.20.3 in practice, and an
    // unreadable string is not evidence that a command is missing.
    const { tickCapableCore } = await import("@/lib/minecraft");
    for (const v of ["LATEST", "SNAPSHOT", "23w31a", undefined, ""]) {
      expect(tickCapableCore("FABRIC", v)).toBe(true);
    }
  });
});

// The create form's plugins-mode hint claims the perf preset for "every core
// here" — JVM flags and two server.properties defaults (/guides/pre-tuned-
// server-configs). That claim holds only while every core the form offers is
// one provision.jvmCore stamps. PUMPKIN is a Rust core and VELOCITY is a proxy;
// both are deliberately absent from these lists, and adding either would turn
// published copy into a false claim without anyone editing the copy.
// lib/minecraft.ts asks for that in a comment — a comment is a request, this is
// the gate. VELOCITY reaches the form through the separate proxy card
// (isProxyType), which the hint does not cover.
//
// The core list is READ OUT OF THE GO SOURCE, not copied here. A copy would
// only catch a core being added to the form; a core LEAVING jvmCore (Go and its
// Go test edited together, which is the normal way a predicate changes) would
// leave this file green over a stale duplicate. Same technique as
// TestBackfillMigrationMatchesJVMCore, which reads the migration SQL rather
// than restating it.
// Anchoring the parse on `return true` is load-bearing: without it the parse
// takes whichever `case` comes first, so reordering the branches would have it
// report a `return false` list as the JVM set — no false green today, but a
// failure message pointing at the wrong list is its own trap.
// Parameterised over the predicate name because the page publishes TWO scopes
// and each has its own gate in this same Go file: jvmCore decides who gets the
// flags-and-props half, paperFamilyPlain — writePresetSeed's second gate — decides
// who gets the seeded files.
function coresFromGoPredicate(fn: string): string[] {
  const file = path.join(process.cwd(), "..", "internal", "provision", "preset.go");
  const src = fs.readFileSync(file, "utf8");
  const at = src.indexOf(`func ${fn}(`);
  expect(at, `func ${fn} is gone from ${file} — it was renamed or moved; re-aim this parse`).toBeGreaterThanOrEqual(0);
  const body = src.slice(at, src.indexOf("\n}", at));
  const trueCase = /\bcase\s+([^:\n]+):\s*\r?\n\s*return true\b/.exec(body);
  expect(
    trueCase,
    `${fn} no longer has a \`case …: return true\` branch — read it by hand and re-aim this parse`,
  ).not.toBeNull();
  return (trueCase![1].match(/"[^"]*"/g) ?? []).map((s) => s.slice(1, -1)).filter(Boolean);
}

function jvmCoresFromGo(): string[] {
  return coresFromGoPredicate("jvmCore");
}

const GUIDE = path.join(process.cwd(), "content", "guides", "pre-tuned-server-configs.md");

// The core list the GUIDE prints, read out of the published page. The subset
// check alone cannot see a core added to BOTH jvmCore and the form: the page
// would go on naming five cores under the promise "every new server that runs
// on a JVM", and no test would say so. Equality catches that direction.
function jvmCoresFromGuide(): string[] {
  const prose = fs.readFileSync(GUIDE, "utf8").replace(/\s+/g, " ");
  const listed = /starts with that tuning already in place — ([^.]+?), and the modpacks/.exec(prose);
  expect(listed, `the core enumeration in ${GUIDE} was reworded — re-aim this parse, then check the list still matches jvmCore`).not.toBeNull();
  return listed![1].split(",").map((s) => s.trim().toUpperCase()).filter(Boolean);
}

// The SECOND enumeration on the same page: steps[0] in the frontmatter. The
// body parse above cannot see it, and it is not decoration — lib/jsonld.ts's
// guideJsonLd turns every step into a HowTo/HowToStep, which app/(marketing)/
// guides/[slug]/page.tsx embeds as JSON-LD. That is the machine-readable copy
// search engines read, so a core missing there is a published false claim in
// exactly the surface nobody proof-reads. Proven by mutation, not assumed:
// deleting `Fabric` from the frontmatter alone left this file green.
// Separators are ", " and " or " — split on both, so a rewording into
// "…, NeoForge or Fabric or a modpack" still yields cores rather than one
// run-on string that silently matches nothing.
function jvmCoresFromGuideFrontmatter(): string[] {
  const src = fs.readFileSync(GUIDE, "utf8").replace(/\s+/g, " ");
  const listed = /Create a server on any JVM core — ([^"]+?),? or a modpack/.exec(src);
  expect(
    listed,
    `the core enumeration in the frontmatter (steps[0]) of ${GUIDE} was reworded — re-aim this parse, ` +
      "then check the list still matches jvmCore. It ships as HowToStep JSON-LD",
  ).not.toBeNull();
  return listed![1].split(/,| or /).map((s) => s.trim().toUpperCase()).filter(Boolean);
}

// The OTHER scope on the page: the seeded-files half, which is narrower than the
// preset. Two frontmatter fields state it — `description` ("plus seeded config
// files on Paper and Purpur") and steps[1] ("On Paper and Purpur, open the file
// manager…") — and both ride into the same JSON-LD as steps[0]: description
// becomes the HowTo's `description`, the step becomes a HowToStep (lib/jsonld.ts).
// Neither was tied to anything, so widening writePresetSeed's gate — or narrowing
// it — would leave the machine-readable copy stating the old scope. The gate is
// paperFamilyPlain, and PURPUR reaches these files by a second condition inside
// presetFiles (purpur.yml only), which this parse deliberately does not model:
// the claim under test is WHO gets seeded files at all.
// Separators: ", ", " and ", " or ". The anchors stop before the file list so
// "…and purpur.yml as well on Purpur" cannot be read as a core.
function paperCoresFrom(field: "description" | "step"): string[] {
  const src = fs.readFileSync(GUIDE, "utf8").replace(/\s+/g, " ");
  const re =
    field === "description"
      ? /plus seeded config files on ([^."]+?)\./
      : /- "On ([^,"]+?), open the file manager/;
  const listed = re.exec(src);
  expect(
    listed,
    `the seeded-files scope in the guide's frontmatter ${field} was reworded — re-aim this parse, ` +
      "then check it still matches provision.paperFamilyPlain. It ships as HowTo JSON-LD",
  ).not.toBeNull();
  return listed![1].split(/,| and | or /).map((s) => s.trim().toUpperCase()).filter(Boolean);
}

describe("the cores the create form offers are the cores the preset covers", () => {
  it("offers no core provision.jvmCore skips (PUMPKIN, VELOCITY)", async () => {
    const { PLUGIN_TYPES, LOADER_TYPES } = await import("@/lib/minecraft");
    const jvmCores = jvmCoresFromGo();
    // A silent empty parse would make every assertion below vacuous, so the
    // parse itself is asserted before it is trusted.
    expect(jvmCores.length, "parsed no cores out of preset.go — the parse broke, the list did not shrink").toBeGreaterThan(0);
    const offered = [...PLUGIN_TYPES, ...LOADER_TYPES].map(([value]) => value);
    expect(offered.length, "the create form offers no cores at all — that is a different bug").toBeGreaterThan(0);
    for (const value of offered) {
      expect(
        jvmCores,
        `${value} is offered in the create form, but provision.jvmCore does not cover it — ` +
          "the form's 'every core here' hint and /guides/pre-tuned-server-configs would both be false",
      ).toContain(value);
    }
  });

  it("the guide names exactly the cores jvmCore stamps", () => {
    const jvmCores = jvmCoresFromGo();
    const named = jvmCoresFromGuide();
    expect(named.length, "parsed no cores out of the guide — the parse broke, the page did not empty").toBeGreaterThan(0);
    expect(
      [...named].sort(),
      "the guide's list and provision.jvmCore disagree. The page promises the preset to " +
        "'every new server that runs on a JVM' and then names them, so a core in one list " +
        "and not the other is a published claim that is wrong in one direction or the other",
    ).toEqual([...jvmCores].sort());
  });

  it("the guide's frontmatter step names exactly the cores jvmCore stamps", () => {
    const jvmCores = jvmCoresFromGo();
    const named = jvmCoresFromGuideFrontmatter();
    expect(
      named.length,
      "parsed no cores out of the guide's frontmatter — the parse broke, the step did not empty",
    ).toBeGreaterThan(0);
    expect(
      [...named].sort(),
      "the guide's frontmatter step and provision.jvmCore disagree. steps[0] is published as " +
        "HowToStep JSON-LD (lib/jsonld.ts), so this list is a claim search engines read: a core " +
        "in one list and not the other is wrong in one direction or the other",
    ).toEqual([...jvmCores].sort());
  });

  // The narrower half, same reasoning one level down: the preset's FILE half goes
  // to paperFamilyPlain only, and the frontmatter states that scope twice.
  it("the guide's frontmatter scopes the seeded files to exactly the cores paperFamilyPlain covers", () => {
    const paperCores = coresFromGoPredicate("paperFamilyPlain");
    expect(
      paperCores.length,
      "parsed no cores out of paperFamilyPlain — the parse broke, the predicate did not empty",
    ).toBeGreaterThan(0);
    for (const field of ["description", "step"] as const) {
      const named = paperCoresFrom(field);
      expect(
        named.length,
        `parsed no cores out of the guide's frontmatter ${field} — the parse broke, the field did not empty`,
      ).toBeGreaterThan(0);
      expect(
        [...named].sort(),
        `the guide's frontmatter ${field} and provision.paperFamilyPlain disagree about who gets ` +
          "seeded config files. Both fields ship as HowTo JSON-LD, so this scope is a claim search " +
          "engines read: naming a core writePresetSeed skips promises files that never appear, and " +
          "omitting one hides files we do write",
      ).toEqual([...paperCores].sort());
    }
  });
});

describe("neverReportsP95Tail", () => {
  it("is permanently true for Forge/NeoForge/Pumpkin at any version", async () => {
    const { neverReportsP95Tail } = await import("@/lib/minecraft");
    for (const t of ["FORGE", "NEOFORGE", "PUMPKIN"]) {
      expect(neverReportsP95Tail(t, "1.21.1")).toBe(true);
      expect(neverReportsP95Tail(t, "1.16.5")).toBe(true);
    }
  });

  it("is true for Paper/Purpur below the 1.20.3 tick-query floor", async () => {
    const { neverReportsP95Tail } = await import("@/lib/minecraft");
    expect(neverReportsP95Tail("PAPER", "1.19.4")).toBe(true);
    expect(neverReportsP95Tail("PURPUR", "1.20.1")).toBe(true);
  });

  it("is false for Paper/Purpur at or above the floor — a transient gap, not a permanent one", async () => {
    const { neverReportsP95Tail } = await import("@/lib/minecraft");
    expect(neverReportsP95Tail("PAPER", "1.21.1")).toBe(false);
    expect(neverReportsP95Tail("PURPUR", "1.20.3")).toBe(false);
  });

  it("is false for Vanilla/Fabric even below the floor — there is no row to ask about, not a permanent tail-less row", async () => {
    const { neverReportsP95Tail } = await import("@/lib/minecraft");
    expect(neverReportsP95Tail("VANILLA", "1.19.2")).toBe(false);
    expect(neverReportsP95Tail("FABRIC", "1.20.1")).toBe(false);
  });

  it("is false for Vanilla/Fabric at or above the floor", async () => {
    const { neverReportsP95Tail } = await import("@/lib/minecraft");
    expect(neverReportsP95Tail("VANILLA", "1.21.1")).toBe(false);
  });
});

describe("contentCensusSupportedCore", () => {
  it("is true for Paper and Purpur, at any version — no floor, unlike tickCapableCore", async () => {
    const { contentCensusSupportedCore } = await import("@/lib/minecraft");
    expect(contentCensusSupportedCore("PAPER")).toBe(true);
    expect(contentCensusSupportedCore("PURPUR")).toBe(true);
  });

  it("is false for every other core, including Forge/NeoForge/Pumpkin which DO report a p95 tail question differently", async () => {
    const { contentCensusSupportedCore } = await import("@/lib/minecraft");
    for (const t of ["VANILLA", "FABRIC", "FORGE", "NEOFORGE", "PUMPKIN", "VELOCITY", ""]) {
      expect(contentCensusSupportedCore(t)).toBe(false);
    }
    expect(contentCensusSupportedCore(undefined)).toBe(false);
  });

  it("is case-insensitive, mirroring every other core predicate in this file", async () => {
    const { contentCensusSupportedCore } = await import("@/lib/minecraft");
    expect(contentCensusSupportedCore("paper")).toBe(true);
    expect(contentCensusSupportedCore("purpur")).toBe(true);
  });
});

// The bundled-spark claim is the one predicate in this file that fires when a
// version is AT-OR-ABOVE its floor, so an unreadable version must answer false
// (see sparkBundledInJar's comment) — otherwise "we couldn't read the version"
// silently becomes "your server bundles spark".
describe("sparkBundledInJar", () => {
  it("is true only for Paper/Purpur at or above the version we measured", async () => {
    const { sparkBundledInJar } = await import("@/lib/minecraft");
    expect(sparkBundledInJar("PAPER", "1.21.11")).toBe(true);
    expect(sparkBundledInJar("PURPUR", "1.21.11")).toBe(true);
    expect(sparkBundledInJar("PAPER", "1.22")).toBe(true);
  });

  it("is false below the measured version — the panel offers versions down to 1.16.5", async () => {
    const { sparkBundledInJar } = await import("@/lib/minecraft");
    expect(sparkBundledInJar("PAPER", "1.18.2")).toBe(false);
    expect(sparkBundledInJar("PAPER", "1.21.4")).toBe(false);
    expect(sparkBundledInJar("PURPUR", "1.16.5")).toBe(false);
  });

  it("is false for a version we cannot read — a sentinel is not evidence for the claim", async () => {
    const { sparkBundledInJar } = await import("@/lib/minecraft");
    expect(sparkBundledInJar("PAPER", "LATEST")).toBe(false);
    expect(sparkBundledInJar("PAPER", "SNAPSHOT")).toBe(false);
    expect(sparkBundledInJar("PAPER", "23w31a")).toBe(false);
    expect(sparkBundledInJar("PAPER", undefined)).toBe(false);
  });

  it("is false for every core that is not Paper/Purpur", async () => {
    const { sparkBundledInJar } = await import("@/lib/minecraft");
    for (const t of ["VANILLA", "FABRIC", "FORGE", "NEOFORGE", "VELOCITY", "PUMPKIN"]) {
      expect(sparkBundledInJar(t, "1.21.11")).toBe(false);
    }
  });
});
