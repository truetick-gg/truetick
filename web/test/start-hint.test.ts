import { describe, it, expect } from "vitest";
import { readFileSync } from "fs";
import { join } from "path";
import { HINT_CAPACITY, HINT_QUOTA, HINT_WALLET, startHintAction } from "@/lib/startHint";

describe("startHintAction", () => {
  it("links the empty-wallet reason to the wallet", () => {
    expect(startHintAction(HINT_WALLET)).toEqual({ href: "/dashboard/wallet", label: "Top up" });
  });

  it("offers nothing for reasons the owner can't fix from the panel", () => {
    expect(startHintAction(HINT_QUOTA)).toBeUndefined();
    expect(startHintAction(HINT_CAPACITY)).toBeUndefined();
    expect(startHintAction("")).toBeUndefined();
  });

  // The mapping is by text: if the server page rewords a hint, the link would
  // silently disappear. Pin that the page prints exactly these strings.
  it("matches the strings the server page actually prints", () => {
    const src = readFileSync(join(__dirname, "..", "app/dashboard/servers/[id]/page.tsx"), "utf8");
    for (const h of [HINT_QUOTA, HINT_CAPACITY, HINT_WALLET]) expect(src).toContain(JSON.stringify(h));
  });
});
