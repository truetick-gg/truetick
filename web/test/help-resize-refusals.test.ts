import { describe, it, expect } from "vitest";
import fs from "node:fs";
import path from "node:path";

// The Resources pane prints GetResizeQuote's refusal reason word for word
// (components/server/ResourcesPane.tsx renders `quote.reason`), and Resize
// prints the apply path's error the same way. When the node gives no capacity
// reading, both refuse with resizeAdmissionWith's text, which the quote shows
// since the delta review's FA2; the help article the pane belongs to had no
// entry for it. The text is read from the Go source, so rewording either side
// turns this red.
const RESIZE_GO = path.join(process.cwd(), "..", "internal", "api", "resize.go");
const HELP = path.join(process.cwd(), "content", "help", "change-ram-plan.md");
const PANE = path.join(process.cwd(), "components", "server", "ResourcesPane.tsx");

function unavailableReason(): string | null {
  const src = fs.readFileSync(RESIZE_GO, "utf8");
  const m = /func \(s \*Service\) resizeAdmissionWith\([^)]*\) error \{\s*if !ok \{\s*return status\.Error\(codes\.FailedPrecondition, "([^"]+)"\)/.exec(src);
  return m ? m[1] : null;
}

describe("change-ram-plan help: resize refusals", () => {
  it("explains the no-capacity-reading refusal in the words the panel shows", () => {
    const reason = unavailableReason();
    expect(reason, "resizeAdmissionWith's ok=false refusal not found in internal/api/resize.go").not.toBeNull();
    const md = fs.readFileSync(HELP, "utf8");
    const troubleshooting = md.slice(md.indexOf("## Troubleshooting"));
    expect(md.indexOf("## Troubleshooting"), "the article has no Troubleshooting section").toBeGreaterThan(-1);
    expect(troubleshooting).toContain(`**"${reason}"**`);
  });

  // The pane asks for a quote only when the RAM select changes: pick() runs
  // from the select's onChange, and choosing the size that's already selected
  // fires no change event. "Pick the size again" alone gets no fresh check;
  // the stale refusal stays on screen (delta review, round 1). After a refused
  // Resize the pane re-quotes by itself (apply(): getResizeQuoteAction on
  // r.error), which is what the price-changed entry leans on.
  it("sends the reader nowhere that fetches no fresh quote", () => {
    const pane = fs.readFileSync(PANE, "utf8");
    expect(pane, "the RAM select no longer quotes on change; revisit this test").toMatch(/onChange=\{\(e\) => pick\(/);
    expect(pane, "a refused Resize no longer re-quotes; revisit the price-changed entry")
      .toMatch(/if \(r\.error\) \{[^}]*?getResizeQuoteAction\(id, target\)/);
    const md = fs.readFileSync(HELP, "utf8");
    const entries = md.slice(md.indexOf("## Troubleshooting")).split(/\r?\n\s*\r?\n/);
    for (const e of entries) {
      if (/\bpick\s+the\s+size\s+again\b/i.test(e)) {
        expect(e, "re-picking the selected size fires no change, so it gets no new quote").toMatch(/\breload\b|\banother\s+size\b/i);
      }
    }
    const unavailable = entries.find(e => e.includes(`**"${unavailableReason()}"**`));
    expect(unavailable).toMatch(/\breload the page\b/i);
  });
});
