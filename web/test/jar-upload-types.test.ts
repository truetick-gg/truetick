import { describe, it, expect } from "vitest";
import { readFileSync } from "fs";
import { join } from "path";

// Honesty sweep 2026-10-08: the panel offered "Upload .jar" on Pumpkin, where
// the control plane refuses every upload with a 400. The panel's list must be
// exactly provision.ModUploadDir's — read both sources so they can't drift.
const page = readFileSync(join(__dirname, "../app/dashboard/servers/[id]/page.tsx"), "utf8");
const goSrc = readFileSync(join(__dirname, "../../internal/provision/modupload.go"), "utf8");

function panelTypes(): string[] {
  const m = page.match(/const JAR_UPLOAD_TYPES = new Set\(\[([^\]]*)\]\)/);
  expect(m, "JAR_UPLOAD_TYPES not found in page.tsx").toBeTruthy();
  return [...m![1].matchAll(/"([A-Z]+)"/g)].map((x) => x[1]).sort();
}

function goTypes(): string[] {
  const fn = goSrc.slice(goSrc.indexOf("func ModUploadDir"));
  const body = fn.slice(0, fn.indexOf("\n}\n"));
  const out: string[] = [];
  for (const c of body.matchAll(/case ([^:]+):\s*\n\s*return "[a-z]+", true/g)) {
    out.push(...[...c[1].matchAll(/"([A-Z]+)"/g)].map((x) => x[1]));
  }
  return out.sort();
}

describe("Upload .jar offered only where the control plane accepts it", () => {
  it("matches provision.ModUploadDir's accepted types", () => {
    const go = goTypes();
    expect(go.length).toBeGreaterThan(0);
    expect(panelTypes()).toEqual(go);
  });
  it("gates the Plugins upload on that list", () => {
    expect(page).toContain("canUpload={JAR_UPLOAD_TYPES.has(");
  });
});
