import fs from "fs";
import path from "path";
import { describe, it, expect } from "vitest";

// Doc-vs-panel drift sentinel for the network docs.
//
// This branch shipped the same class of defect three times: prose that
// describes a panel that no longer behaves that way (or never did). It is not
// catchable by reading either side alone, and neither side has a test that
// covers the other — so the checks here are deliberately literal, pinned to the
// strings the panel and Velocity/Paper actually produce.
const GUIDE = fs.readFileSync(
  path.join(process.cwd(), "content/guides/minecraft-server-network.md"), "utf8",
);
const HELP = fs.readFileSync(
  path.join(process.cwd(), "content/help/server-networks.md"), "utf8",
);
const PANEL = fs.readFileSync(
  path.join(process.cwd(), "components/dashboard/NetworkManager.tsx"), "utf8",
);

describe("network docs match the panel", () => {
  // Final review, I8: both docs said the auth-mode switch asks you to type the
  // network's NAME. NetworkManager passes `requireText: proxyHostname` — and a
  // network has no name in the product at all, so a reader following this is
  // looking for a field that cannot exist.
  it("does not promise a confirmation field that asks for a network name", () => {
    for (const [name, doc] of [["guide", GUIDE], ["help", HELP]] as const) {
      expect(doc, `${name}: networks have no name to type`).not.toMatch(/network's name/i);
      expect(doc, `${name}: names what the dialog really asks for`).toMatch(/proxy's hostname/i);
    }
  });

  // Final review, I5: the guide dropped both kick strings when the manual
  // wiring steps went away — but the arc makes them MORE reachable, not less
  // (a backend attached while running, a partial restart after a mode change).
  // They're what an owner pastes into a search box, so they have to be findable
  // in the text verbatim.
  it("keeps the two kick messages an owner would search for", () => {
    expect(GUIDE).toContain("Backend server is online-mode!");
    expect(GUIDE).toContain("This server requires you to connect with Velocity");
  });

  // Live-QA fix wave 2, C1. Every sentence the guide puts in quotes as
  // something the Network tab says has to be a sentence the tab can actually
  // say — the guide is what an owner trusts when the panel is silent, and it
  // tells them in as many words to skip a restart the tab isn't asking for.
  // The proxy's first-start line is the one that made that composite false:
  // the tab had no such line at all, so in the guide's own Step-1-first order
  // (proxy running before the network exists) the owner was told to skip the
  // one restart that makes the network route players.
  it("only quotes Network-tab sentences the panel can actually render", () => {
    for (const quoted of [
      "Network configuration changed after this backend last started",
      "Network configuration changed after this proxy last started",
      "This proxy has only started once",
      "Not started yet",
    ]) {
      expect(PANEL, `panel must render: ${quoted}`).toContain(quoted);
      expect(GUIDE, `guide must tell the owner about: ${quoted}`).toContain(quoted);
    }
  });
});
