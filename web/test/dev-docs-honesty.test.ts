import { describe, it, expect } from "vitest";
import fs from "node:fs";
import path from "node:path";
import { getPost } from "@/lib/blog";
import { AWAKE_BILLING, FLAT_DAILY } from "./copy-rules";

// docs.truetick.gg and the blog are published copy under the same rules as the
// landing (test/landing-honesty.test.tsx). The docs carried the dev-stand
// "~12 s" as a typical cold start in five places — it was measured once on
// Windows Docker Desktop with heap 1G and no CPU cap
// (docs/research/a2-coldstart-results.md), and production does not measure
// wake time at all (perf-03). The dev-loop post promised a redeploy "on every
// save", while truetick dev watches the built jar (cli/src/commands/dev.ts).

const DOCS = path.join(process.cwd(), "..", "docs-site", "pages");

function mdxFiles(dir: string, out: string[] = []): string[] {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) mdxFiles(p, out);
    else if (e.name.endsWith(".mdx")) out.push(p);
  }
  return out;
}

// A seconds figure sold as how long a server takes to come up. Emphasis
// markers are stripped first, so "**~12 s** to ready" reads as prose.
const BOOT_TIME: RegExp[] = [
  /\bcold[- ]start\b[^.\n]{0,40}?[~≈]?\s*\d+(?:\.\d+)?\s*(?:s|sec|secs|seconds)\b/i,
  /\bwak(?:e|es|ing)\b[^.\n]{0,30}?\bin\s+(?:about\s+|around\s+)?[~≈]?\s*\d+(?:\.\d+)?\s*(?:s|sec|secs|seconds)\b/i,
  /[~≈]?\s*\d+(?:\.\d+)?\s*(?:s|sec|secs|seconds)\b[^.\n]{0,15}\bto ready\b/i,
  // The hyphenated adjective, either side of the boot word: "a 12-second
  // cold start", "wakes in a 12-second window".
  /[~≈]?\d+(?:\.\d+)?-(?:s|sec|second)\b[^.\n]{0,20}?\b(?:cold[- ]start|wake|boot|start-?up)\b/i,
  /\b(?:cold[- ]start|wak(?:e|es|ing)|boots?)\b[^.\n]{0,40}?[~≈]?\d+(?:\.\d+)?-(?:s|sec|second)\b/i,
];

const SAVE = /\bon\s+(?:every|each)\s+save\b|\bedit,\s+save\b|\bevery\s+time\s+you\s+save\b/i;

describe("developer docs (docs-site/pages)", () => {
  const files = mdxFiles(DOCS);

  it("finds the pages — an empty walk would pass everything below", () => {
    expect(files.length).toBeGreaterThanOrEqual(10);
  });

  it("state no boot or wake time that production hasn't measured", () => {
    for (const f of files) {
      const src = fs.readFileSync(f, "utf8").replace(/\*/g, "");
      for (const re of BOOT_TIME) {
        const m = src.match(re);
        expect(m, `${path.relative(DOCS, f)}: "${m?.[0]}" — poll state instead of quoting a boot time`).toBeNull();
      }
    }
  });

  // The same hyphen gap the landing's SECONDS_FIGURE had: every pattern above
  // wants whitespace (or nothing) between the number and the unit.
  it("the boot-time rules read a hyphenated duration too", () => {
    for (const s of ["a 12-second cold start", "Paper wakes in a 12-second window", "a 12-second wake"]) {
      expect(BOOT_TIME.some(re => re.test(s)), s).toBe(true);
    }
  });

  it("never promise a redeploy on save", () => {
    for (const f of files) {
      expect(fs.readFileSync(f, "utf8"), path.relative(DOCS, f)).not.toMatch(SAVE);
    }
  });

  // concepts/billing.mdx said a community SMP "only pays while people are
  // actually playing" — the meter bills the idle wait after they leave too.
  // Same rules as the landing and content/ (test/copy-rules.ts), read the way
  // a reader meets the page: emphasis gone, line wraps joined.
  it("state billing as awake time, never play time", () => {
    for (const f of files) {
      const src = fs.readFileSync(f, "utf8").replace(/\*/g, "").replace(/\s+/g, " ");
      for (const { re, why } of AWAKE_BILLING) {
        const m = src.match(re);
        expect(m, `${path.relative(DOCS, f)}: "${m?.[0]}" — ${why}`).toBeNull();
      }
    }
  });

});

// errors.mdx says what Retry-After an onboarding 429 carries. The header is
// the seconds left in the refusing limiter's window, rounded up and at least 1
// (internal/api/onboardlimit.go retryAfterHeader — develop 346e6c81 and
// 36e76077), so the most it can say is the window itself. The windows are read
// from cmd/controlplane/main.go, where the limiters are built. The page used to
// print fixed values, two of them — device start 60, device poll 5 — against
// one-hour windows (delta review F11).
describe("errors.mdx: Retry-After", () => {
  const MAIN_GO = path.join(process.cwd(), "..", "cmd", "controlplane", "main.go");
  const UNIT: Record<string, number> = { Hour: 3600, Minute: 60, Second: 1 };
  const windowSecs = (name: string): number | null => {
    const m = new RegExp(String.raw`\b${name}\s*:=\s*api\.NewWindowLimiter\(\s*\d+\s*,\s*(?:(\d+)\s*\*\s*)?time\.(Hour|Minute|Second)\s*\)`)
      .exec(fs.readFileSync(MAIN_GO, "utf8"));
    return m ? Number(m[1] ?? 1) * UNIT[m[2]] : null;
  };

  it("names each onboarding limiter's window as the most it can say, and no other figure", () => {
    const windows = new Set<number>();
    for (const name of ["signupLim", "loginLim", "deviceStartLim", "devicePollLim"]) {
      const w = windowSecs(name);
      expect(w, `${name} := api.NewWindowLimiter(…) not found in cmd/controlplane/main.go`).not.toBeNull();
      windows.add(w!);
    }
    const para = fs.readFileSync(path.join(DOCS, "errors.mdx"), "utf8")
      .split(/\r?\n\s*\r?\n/)
      .find(p => p.includes("send `Retry-After`"));
    expect(para, "errors.mdx has no paragraph on which endpoints send `Retry-After`").toBeTruthy();
    const named = new Set([...para!.matchAll(/`(\d+)`/g)].map(m => Number(m[1])));
    for (const n of named) {
      expect(windows.has(n), `errors.mdx names ${n} s, which is no onboarding limiter's window (${[...windows].join(", ")})`).toBe(true);
    }
    for (const w of windows) expect(named.has(w), `errors.mdx doesn't name the ${w} s window`).toBe(true);
  });

  // The set check above passes the old fixed-value form "(signup `3600`, login
  // `600`, …)", and two windows swapped between endpoints. So: every figure is
  // a ceiling ("at most `N` for …"), each endpoint sits under exactly one
  // ceiling and it is that endpoint's own limiter window, and no endpoint is
  // followed straight by a figure (delta review F11, round 1). "Runs over an
  // hour" is refused too: it also reads as "exceeds an hour", and each window
  // is exactly an hour or exactly ten minutes.
  const ENDPOINTS: Record<string, string> = {
    signup: "signupLim", login: "loginLim", "device start": "deviceStartLim", "device poll": "devicePollLim",
  };
  const retryAfterProblems = (text: string): string[] => {
    const para = text.replace(/\s+/g, " ");
    const out: string[] = [];
    const fixed = para.match(/\b(?:signup|login|device (?:start|poll))\s+`\d+`/i);
    if (fixed) out.push(`names a fixed value: "${fixed[0]}"`);
    const ceilings = [...para.matchAll(/\bat most `(\d+)` for (.*?)(?=, whose\b|\.(?:\s|$))/g)];
    const figures = [...para.matchAll(/`\d+`/g)].length;
    if (ceilings.length !== figures) out.push(`${figures - ceilings.length} figure(s) not written as "at most \`N\` for <endpoints>"`);
    const ceilingOf = new Map<string, number>();
    for (const [, n, list] of ceilings) {
      for (const ep of Object.keys(ENDPOINTS)) {
        if (!new RegExp(String.raw`\b${ep}\b`, "i").test(list)) continue;
        if (ceilingOf.has(ep)) out.push(`${ep} sits under two ceilings`);
        ceilingOf.set(ep, Number(n));
      }
    }
    for (const [ep, lim] of Object.entries(ENDPOINTS)) {
      if (ceilingOf.get(ep) !== windowSecs(lim)) out.push(`${ep}: ceiling ${ceilingOf.get(ep)}, but ${lim}'s window is ${windowSecs(lim)} s`);
    }
    const over = para.match(/\bruns?\s+over\b[^,.]*/i);
    if (over) out.push(`"${over[0]}" also reads as "exceeds"`);
    return out;
  };

  it("pairs each endpoint with its own window, as a ceiling, never as a fixed value", () => {
    // The two regressions the set check lets through, so this can't go blind:
    expect(retryAfterProblems("Today only the onboarding endpoints send `Retry-After` (signup `3600`, login `600`, device start `60`,\ndevice poll `5` seconds).")).not.toEqual([]);
    expect(retryAfterProblems("That is at most `600` for signup, device start and device poll, whose limit windows are one hour, and at most `3600` for login, whose limit window is ten minutes.")).not.toEqual([]);
    const para = fs.readFileSync(path.join(DOCS, "errors.mdx"), "utf8")
      .split(/\r?\n\s*\r?\n/)
      .find(p => p.includes("send `Retry-After`"));
    expect(para, "errors.mdx has no paragraph on which endpoints send `Retry-After`").toBeTruthy();
    expect(retryAfterProblems(para!)).toEqual([]);
  });
});

describe("developer docs: libraries (docs-site/pages/libraries)", () => {
  // Added after @truetick/* 0.1.1 (f862f3ca): the CLI's `servers metrics` and
  // `servers tick-history`, the SDK's `servers.tickHistory`, the MCP tool
  // `get_server_tick_history`. A 0.1.1 user who runs one gets "unknown
  // command" (delta review F10). These pages mark every other 0.2.0 feature,
  // so a line naming one of these carries "0.2.0+", or the comment line
  // right above it does.
  const NEW_IN_020 = /\bservers\s+(?:metrics|tick-history)\b|\btickHistory\b|\bget_server_tick_history\b/;
  const unmarked020 = (text: string): string[] => {
    const lines = text.split(/\r?\n/);
    return lines.flatMap((l, i) =>
      NEW_IN_020.test(l) && !/0\.2\.0\+/.test(l) && !/0\.2\.0\+/.test(lines[i - 1] ?? "") ? [l.trim()] : []);
  };

  it("marks every 0.2.0-only command, method and tool it names with 0.2.0+", () => {
    expect(unmarked020("truetick servers metrics <id>             # live TPS/MSPT/players")).not.toEqual([]);
    const libs = mdxFiles(path.join(DOCS, "libraries"));
    let named = 0;
    for (const f of libs) {
      const text = fs.readFileSync(f, "utf8");
      named += text.split(/\r?\n/).filter(l => NEW_IN_020.test(l)).length;
      expect(unmarked020(text), path.relative(DOCS, f)).toEqual([]);
    }
    expect(named, "the library pages no longer name the 0.2.0 tick commands; revisit this test").toBeGreaterThanOrEqual(4);
  });

  // 0.1.x let `init --server <id> --create` mark a real server ephemeral =
  // true, and 0.2.0's `down` deletes by that flag alone (delta review F5). The
  // warning's way out is a re-run of `init --server <id>`, which writes
  // ephemeral = false but rewrites the whole file, detecting target, build and
  // artifact again and resetting on_deploy; editing the flag by hand keeps the
  // rest (cli/test/init.test.ts pins both). The warning names both, and what
  // the re-run resets.
  it("cli.mdx's down warning offers both ways out of a wrong ephemeral = true, and says what re-running init resets", () => {
    const cli = fs.readFileSync(path.join(DOCS, "libraries", "cli.mdx"), "utf8");
    const warning = [...cli.matchAll(/<Callout type="warning">([\s\S]*?)<\/Callout>/g)]
      .map(m => m[1].replace(/\s+/g, " "))
      .find(c => c.includes("ephemeral = true"));
    expect(warning, "cli.mdx has no warning callout about ephemeral = true").toBeTruthy();
    expect(warning).toContain("truetick init --server <id>");
    expect(warning).toContain("`ephemeral = false`");
    expect(warning).toMatch(/\bby hand\b/);
    expect(warning).toMatch(/\bwhole file\b/);
    for (const field of ["target", "build", "artifact", "on_deploy"]) expect(warning).toContain(`\`${field}\``);
  });
});

// The CLI prints to a terminal and the MCP server hands its tool descriptions
// to an agent: both are copy we publish, in npm tarballs that can't be
// replaced once a version is out. `truetick init --create` printed "idle =
// scale-to-zero = free" (delta review F7) while an idle server is billed until
// its idle timeout puts it to sleep, and no guard read cli/src. Source with
// comments stripped, as for the panel (test/landing-honesty.test.tsx): a
// comment that quotes a retired phrase is history, not output.
describe("CLI and MCP output (cli/src, mcp/src)", () => {
  const REPO = path.join(process.cwd(), "..");
  const tsFiles = (dir: string, out: string[] = []): string[] => {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) tsFiles(p, out);
      else if (e.name.endsWith(".ts")) out.push(p);
    }
    return out;
  };
  const files = ["cli", "mcp"].flatMap(pkg => tsFiles(path.join(REPO, pkg, "src")));
  const stripComments = (src: string) =>
    src.replace(/\/\*[\s\S]*?\*\//g, " ").replace(/(^|[^:])\/\/[^\n]*/g, "$1");

  it("finds both packages' sources — an empty walk would pass everything below", () => {
    expect(files.some(f => f.endsWith(path.join("cli", "src", "commands", "init.ts")))).toBe(true);
    expect(files.some(f => f.endsWith(path.join("mcp", "src", "tools.ts")))).toBe(true);
  });

  it("ties billing to awake time, never to play or to idling — and flat to the days it runs", () => {
    for (const f of files) {
      const text = stripComments(fs.readFileSync(f, "utf8")).replace(/\s+/g, " ");
      for (const { re, why } of [...AWAKE_BILLING, ...FLAT_DAILY]) {
        const m = text.match(re);
        expect(m, `${path.relative(REPO, f)}: "${m?.[0]}" — ${why}`).toBeNull();
      }
    }
  });
});

describe("dev-loop blog post", () => {
  it("promises a redeploy when the jar changes, not on every save", () => {
    const post = getPost("live-dev-loop-for-minecraft-plugins");
    expect(post, "post not found — slug changed?").toBeTruthy();
    expect(post!.description).not.toMatch(SAVE);
    expect(post!.html.replace(/<[^>]+>/g, "")).not.toMatch(SAVE);
  });
});
