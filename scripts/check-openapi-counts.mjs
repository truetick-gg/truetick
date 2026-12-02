// check-openapi-counts.mjs — fail when a doc's "N operations / N paths" claim
// disagrees with the public OpenAPI spec it describes.
//
// Usage: node scripts/check-openapi-counts.mjs <openapi.json> <doc> [<doc>...]
//
// Why this exists: docs-site, mcp/README.md and docs/api/quickstart.md each state
// the size of the public API in prose. Adding one RPC makes all of them false at
// once, and nothing noticed for as long as it took a human to re-read them.
//
// Why it does NOT reuse gen-openapi.sh's old `grep -c '"x-required-scope"'`:
// that grep counts SCOPE ANNOTATIONS, not operations. A keyAnyScope operation
// (WhoAmI) carries a security requirement but no x-required-scope, so the grep
// undercounts by one and would have "confirmed" the very number that was wrong.
// The prose says "operations", so the guard counts operations: HTTP methods
// under `paths`, exactly what a reader of the API Reference sees listed.

import { readFileSync } from "node:fs";

// Must stay identical to operationMethods in cmd/gen-public-openapi/main.go —
// the two count the same artifact, so a list that differs by construction will
// eventually differ in fact. grpc-gateway emits neither options nor head today,
// which is exactly why a drift here would go unnoticed until it did.
const HTTP_METHODS = ["get", "put", "post", "delete", "options", "head", "patch"];

const [specPath, ...docPaths] = process.argv.slice(2);
if (!specPath || docPaths.length === 0) {
  console.error("usage: node check-openapi-counts.mjs <openapi.json> <doc> [<doc>...]");
  process.exit(2);
}

const spec = JSON.parse(readFileSync(specPath, "utf8"));
const paths = spec.paths ?? {};
const pathCount = Object.keys(paths).length;
let opCount = 0;
for (const item of Object.values(paths)) {
  for (const method of HTTP_METHODS) {
    if (item[method]) opCount++;
  }
}

// Each claim is "<number> ...up to 15 chars... operations|paths" — loose enough
// to survive rewording ("79 REST operations"), tight enough not to match prose
// numbers that are about something else.
const CLAIM = /(\d+)[^0-9]{0,15}?(operations|paths)/g;

const expected = { operations: opCount, paths: pathCount };
const failures = [];
let checked = 0;

for (const docPath of docPaths) {
  const text = readFileSync(docPath, "utf8");
  const lines = text.split(/\r?\n/);
  lines.forEach((line, i) => {
    for (const m of line.matchAll(CLAIM)) {
      checked++;
      const claimed = Number(m[1]);
      const kind = m[2];
      if (claimed !== expected[kind]) {
        failures.push(
          `${docPath}:${i + 1}: claims ${claimed} ${kind}, spec has ${expected[kind]}\n` +
            `      ${line.trim()}`
        );
      }
    }
  });
}

// A guard that checks nothing is worse than no guard: it reads as green. If the
// docs were renamed or reworded past the pattern, say so instead of passing.
if (checked === 0) {
  console.error(
    `ERROR: no "N operations" / "N paths" claim found in any of: ${docPaths.join(", ")}\n` +
      "       The guard is no longer guarding anything — update it or the docs."
  );
  process.exit(1);
}

if (failures.length > 0) {
  console.error(
    `ERROR: the public spec has ${opCount} operations across ${pathCount} paths, ` +
      `but ${failures.length} published claim(s) say otherwise:`
  );
  for (const f of failures) console.error(`  - ${f}`);
  console.error(
    "\n       Every number we publish has to trace to a measurement. Fix the prose\n" +
      "       (or the spec) and re-run scripts/gen-openapi.sh."
  );
  process.exit(1);
}

console.log(
  `==> counts OK: ${opCount} operations across ${pathCount} paths; ` +
    `${checked} published claim(s) agree`
);
