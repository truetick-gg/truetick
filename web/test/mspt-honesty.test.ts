import { describe, it, expect } from "vitest";
import fs from "fs";
import path from "path";

const read = (p: string) => fs.readFileSync(path.join(process.cwd(), p), "utf8");
const CORES = ["Paper", "Purpur", "Forge", "NeoForge"];

// What this guard enforces changed with honest-tick-metrics (ADR-0060) and the
// change is the point: it used to require the landing copy to say the tick rate
// was DERIVED from tick time, because that is what the platform did (ADR-0057
// §1). It now requires the copy to say the rate is MEASURED off the world's own
// tick counter, and forbids the derivation wording anywhere in marketing copy.
//
// The guard was rewritten rather than deleted deliberately. A guard retired
// alongside the behaviour it described stops protecting anything: the next
// person to touch this copy would be free to re-introduce "derived from the
// measured tick time" — a sentence that would be false about us — with nothing
// failing. The class this repo keeps hitting is "old test enforces the bug";
// the cure is to re-aim the test, not to remove it.
describe("MSPT/TPS claims name where tick metrics are (and aren't) available", () => {
  // Task 7 (landing redesign) retired the #showcase section in page.tsx and
  // moved this claim into PanelTour's tick row — the guard is re-aimed at its
  // new home, not deleted (see the comment above): the assertions are
  // unchanged, only the source file and the slice markers.
  it("the panel-tour tick row names all four tick-capable cores, the 1.20.3 floor and the MEASURED rate", () => {
    const src = read("components/landing/PanelTour.tsx");
    // Guard the TICK ROW specifically: the full four-core statement + the
    // Vanilla/Fabric caveat must live in that row's copy, not merely
    // somewhere in the file.
    const start = src.indexOf('img: "/landing/tour-tick.png"');
    expect(start).toBeGreaterThan(-1);
    // The row after the tick row: the console row until the landing
    // compression (2026-11-09) removed it, the plugins row since.
    const end = src.indexOf('img: "/landing/tour-plugins.png"', start);
    expect(end).toBeGreaterThan(start);
    const tickRow = src.slice(start, end);
    // Word boundaries so dropping standalone "Forge" can't pass on "NeoForge"
    // containing it as a substring — the test guards each core name individually.
    for (const c of CORES) expect(tickRow).toMatch(new RegExp(`\\b${c}\\b`));
    // Vanilla and Fabric report tick performance from the release where Mojang
    // added the `tick` command, so the floor is still owed to the reader.
    expect(tickRow).toMatch(/1\.20\.3/);
    // And the rate itself is now counted off the world's own tick counter, not
    // inferred from tick time. Half the claim missing is a claim we can't back:
    // "we measure it" without naming the counter is the vaguer version of the
    // sentence that was wrong before.
    expect(tickRow).toMatch(/tick counter/i);
    // C1 (final whole-branch review): the "no tick command below 1.20.3"
    // clause must name Vanilla/Fabric as its subject. It is true only for
    // those two cores (lib/minecraft.ts's tickCapableCore: PAPER/PURPUR
    // always answer a tick command; DEFAULT_FAQ in lib/faq-data.ts says Paper
    // and Purpur report their own rate below the floor instead of having none
    // at all). A prior rewrite dropped the subject, making the sentence false
    // for Paper/Purpur too — and the three presence-of-token checks above
    // (core names, 1.20.3, tick counter) all still passed after that rewrite,
    // which is why they didn't catch it. This assertion pins the subject on
    // that specific clause.
    expect(tickRow).toMatch(/Below 1\.20\.3,?\s+Vanilla and Fabric have no tick command at all/i);
  });

  it("the modpack copy states the Fabric version floor for tick metrics", () => {
    const src = read("app/(marketing)/modpacks/[slug]/page.tsx");
    expect(src).toMatch(/Fabric packs from Minecraft 1\.20\.3/i);
  });

  it("the cost-page FAQ states the Fabric version floor for tick metrics", () => {
    const src = read("lib/faq-data.ts");
    expect(src).toMatch(/Fabric packs from Minecraft 1\.20\.3/i);
  });

  // The panel's own tile is the surface a paying customer actually reads, and
  // it makes the strongest version of the claim ("17.6 of 20 TPS measured").
  // Dashboard.tsx must keep attributing the number to whoever produced it: our
  // counter reading is "measured", a core's own figure is "reported". Collapsing
  // the two into one word would put the core's number under our signature.
  it("the TPS tile still distinguishes a measured rate from a core-reported one", () => {
    const src = read("components/Dashboard.tsx");
    expect(src).toMatch(/TPS_SOURCE_CORE/);
    expect(src).toMatch(/"reported"/);
    expect(src).toMatch(/"measured"/);
  });
});
