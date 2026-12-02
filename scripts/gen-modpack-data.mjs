#!/usr/bin/env node
// Regenerates web/content/modpacks.json from the public Modrinth API.
// Run from repo root: node scripts/gen-modpack-data.mjs
import { readFileSync, writeFileSync } from "node:fs";
import { buildDataset, retiredSlugs } from "../web/lib/modpacks-gen.mjs";

const UA = "truetick.gg marketing pages (contact: support@truetick.gg)";
const H = { headers: { "user-agent": UA } };

const facets = encodeURIComponent(JSON.stringify([["project_type:modpack"]]));
const search = await (await fetch(
  `https://api.modrinth.com/v2/search?facets=${facets}&index=downloads&limit=60`, H)).json();

// Packs already published stay candidates even if they slid out of Modrinth's top 60,
// so they compete on the same gate and download cap as everything else. One that still
// drops out lands in `retired` and its URL 308s to /modpacks rather than 404ing.
const prev = JSON.parse(readFileSync("web/content/modpacks.json", "utf8"));
const ids = new Set(search.hits.map(h => h.slug));
for (const p of prev.packs) ids.add(p.slug);

const published = new Set(prev.packs.map(p => p.slug));
const projects = [];
for (const id of ids) {
  let r = await fetch(`https://api.modrinth.com/v2/project/${id}`, H);
  if (!r.ok && r.status !== 404 && r.status !== 410) {
    await new Promise(res => setTimeout(res, 2000));
    r = await fetch(`https://api.modrinth.com/v2/project/${id}`, H);
  }
  if (!r.ok) {
    // A transient error on a published pack must not retire its page — only a real
    // 404/410 means it is gone. Abort without writing; rerun later.
    if (published.has(id) && r.status !== 404 && r.status !== 410) {
      console.error(`abort: published pack ${id} answered HTTP ${r.status}; dataset not written`);
      process.exit(1);
    }
    console.error(`skip ${id}: HTTP ${r.status}`);
    continue;
  }
  projects.push(await r.json());
  await new Promise(res => setTimeout(res, 150)); // be polite
}

// Every pack page promises "TrueTick installs <pack> ... automatically". The gate reads
// metadata; only a start proves the install. So a refresh updates the packs already
// published and admits NEW ones only with --admit-new, after each was booted on DEV
// through its page's own deep link. (2026-09-24: the unflagged refresh pulled in a
// 1.7.10 connector pack for someone's public server.)
const admitNew = process.argv.includes("--admit-new");
const candidates = admitNew ? projects : projects.filter(p => published.has(p.slug));
if (!admitNew) {
  const held = projects.filter(p => !published.has(p.slug)).length;
  console.log(`unpublished candidates held back: ${held} (rerun with --admit-new after booting the ones that pass on DEV)`);
}

const built = buildDataset(candidates, new Date());
const ds = { ...built, retired: retiredSlugs(prev, built.packs) };
const gated = candidates.length - ds.packs.length;
writeFileSync("web/content/modpacks.json", JSON.stringify(ds, null, 2) + "\n");
if (ds.retired.length) console.log(`retired (308 -> /modpacks): ${ds.retired.join(", ")}`);
console.log(`wrote web/content/modpacks.json: ${ds.packs.length} packs (${gated} gated out of ${candidates.length} candidates)`);
