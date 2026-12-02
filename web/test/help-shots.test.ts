import fs from "fs";
import path from "path";
import { execFileSync } from "child_process";
import { describe, it, expect } from "vitest";

type Shot = { file: string; slug: string; route: string; taken_at: string; depicts: string[] };

const ROOT = path.join(process.cwd(), "..");

// The public repository starts from one import commit with no parent. A file
// last touched by that commit has no known edit date (the import stamps every
// file with the same day), so it is treated like a file with no history.
function lastEdit(repoRelPath: string): string | null {
  const out = execFileSync("git", ["log", "-1", "--format=%cI %P", "--", repoRelPath], {
    cwd: ROOT, encoding: "utf8",
  }).trim();
  const [date, ...parents] = out.split(" ").filter(Boolean);
  return date && parents.length > 0 ? date : null;
}

// Collect every file under `dir`, at any depth, with paths relative to `dir`
// and normalized to forward slashes so they compare directly against the
// manifest's `file` values (e.g. "import-world/version-world-pane.png").
// A shallower, one-level-only walk would miss files dropped straight into
// the manifest's public dir or nested more than one folder deep — exactly
// the orphan this test exists to catch.
function walkFiles(dir: string, base = dir): string[] {
  const out: string[] = [];
  for (const entry of fs.readdirSync(dir)) {
    const full = path.join(dir, entry);
    if (fs.statSync(full).isDirectory()) {
      out.push(...walkFiles(full, base));
    } else {
      out.push(path.relative(base, full).split(path.sep).join("/"));
    }
  }
  return out;
}

// Four guards shared by every screenshot manifest in this repo: every
// manifest entry has a file on disk, every file on disk has a manifest
// entry (no orphans), every `depicts` path resolves to a real file, and —
// the rot detector — a shot taken before the component it depicts was last
// edited fails the build. That last one is the class that already produced
// stale promo screenshots twice; it is not optional for a new manifest to
// skip. `manifestPath` and `publicDir` are absolute paths.
function screenshotManifestGuards(label: string, manifestPath: string, publicDir: string) {
  describe(label, () => {
    const manifest: Shot[] = JSON.parse(fs.readFileSync(manifestPath, "utf8"));

    it("has a file on disk for every manifest entry", () => {
      for (const s of manifest) {
        const p = path.join(publicDir, s.file);
        expect(fs.existsSync(p), `manifest lists ${s.file}, not on disk`).toBe(true);
      }
    });

    it("has a manifest entry for every file on disk", () => {
      if (!fs.existsSync(publicDir)) return; // nothing captured yet — no orphans possible

      const onDisk = walkFiles(publicDir);
      // A walk that comes back empty while the directory exists is more likely
      // a broken walk than a folder someone emptied on purpose — the old
      // two-level walk had exactly this kind of silent gap (it only looked one
      // level deep and skipped top-level files entirely, so an orphan there
      // would never surface). Fail loudly instead of passing on zero
      // comparisons.
      expect(onDisk.length, `${publicDir} exists but the walk found no files in it`).toBeGreaterThan(0);

      const listed = new Set(manifest.map(s => s.file));
      for (const f of onDisk) {
        expect(listed.has(f), `${f} is on disk with no manifest entry`).toBe(true);
      }
    });

    it("points every depicts path at a file that exists", () => {
      for (const s of manifest) {
        for (const d of s.depicts) {
          expect(fs.existsSync(path.join(ROOT, d)), `${s.file}: depicts missing ${d}`).toBe(true);
        }
      }
    });

    // The rot detector. A screenshot taken before the component it depicts was
    // last edited is a claim about a UI that no longer exists — the class that
    // already produced stale promo screenshots twice.
    it("fails when a depicted component changed after the shot was taken", () => {
      const stale: string[] = [];
      for (const s of manifest) {
        for (const d of s.depicts) {
          const edited = lastEdit(d);
          // `taken_at` is a bare YYYY-MM-DD; `edited` is a full ISO timestamp
          // (%cI). Compare on the date part only — an edit on the same
          // calendar day as the shot is indistinguishable from "before the
          // shot was taken" and must not be flagged. A false alarm here is
          // worse than a miss: it trains people to ignore the sentinel.
          // Known bound: a component edited LATER the same day, after the
          // shot was actually taken, is genuinely stale but reads as "same
          // day" here and passes silently. Closing that would require
          // `taken_at` to carry a time, not just a date — the manifest schema
          // is fixed for the tasks that build on it, so this is a documented
          // gap, not an oversight.
          const editedDate = edited ? edited.slice(0, 10) : null;
          if (editedDate && editedDate > s.taken_at) {
            stale.push(`${s.file}: ${d} edited ${editedDate}, shot taken ${s.taken_at}`);
          }
        }
      }
      expect(stale, `retake these screenshots:\n${stale.join("\n")}`).toEqual([]);
    });
  });
}

screenshotManifestGuards(
  "help screenshots",
  path.join(process.cwd(), "content/help/_shots.json"),
  path.join(process.cwd(), "public/help"),
);

// Landing screenshots depict the same actively-developed panel the help
// screenshots do, so they rot exactly the same way: the design doc (§2, §8)
// only calls for shooting from a populated server so the shots aren't empty,
// it does not itself discuss staleness after capture — but the guard these
// shots share with help/_shots.json is the same instrument for the same risk.
screenshotManifestGuards(
  "landing screenshots",
  path.join(process.cwd(), "content/landing/_shots.json"),
  path.join(process.cwd(), "public/landing"),
);
