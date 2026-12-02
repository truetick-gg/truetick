import { describe, it, expect } from "vitest";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The panel offers the version picker when AddServerMod's refusal carries this
// phrase. Each side's own tests use its own constant, so wording drift on one
// side would leave both suites green (branch review M7): this reads both
// literals from source and compares them. (Source, not an import: ModsManager
// pulls server actions, which refuse to load outside a server component.)
describe("pre-release refusal marker", () => {
  it("is the same string in internal/api and the panel", () => {
    const go = readFileSync(join(__dirname, "..", "..", "internal", "api", "modversions.go"), "utf8");
    const ts = readFileSync(join(__dirname, "..", "components", "ModsManager.tsx"), "utf8");
    const goMarker = go.match(/const prereleaseOnlyMarker = "([^"]+)"/)?.[1];
    const tsMarker = ts.match(/export const PRERELEASE_ONLY_MARKER = "([^"]+)"/)?.[1];
    expect(goMarker).toBeTruthy();
    expect(tsMarker).toBe(goMarker);
  });
});
