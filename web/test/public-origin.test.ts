import { describe, it, expect } from "vitest";
import { publicOrigin } from "@/lib/public-origin";

const h = (entries: Record<string, string>) => new Headers(entries);

describe("publicOrigin", () => {
  it("uses the forwarded host+proto behind the proxy", () => {
    expect(publicOrigin(h({ "x-forwarded-host": "truetick.gg", "x-forwarded-proto": "https" }), "localhost:3000", "http"))
      .toBe("https://truetick.gg");
  });

  it("never leaks the internal bind address when proxy headers name the public host", () => {
    expect(publicOrigin(h({ "x-forwarded-host": "truetick.gg" }), "localhost:3000", "http"))
      .toBe("https://truetick.gg"); // proto header absent -> public host still gets https
  });

  it("falls back to canonical https on an untrusted (forged) host", () => {
    expect(publicOrigin(h({ "x-forwarded-host": "evil.example" }), "localhost:3000", "http"))
      .toBe("https://truetick.gg");
  });

  it("keeps localhost for direct dev access", () => {
    expect(publicOrigin(h({ host: "localhost:3000" }), "localhost:3000", "http"))
      .toBe("http://localhost:3000");
  });

  // 2026-08-31: dev.truetick.gg was not in the allowlist, so every unlisted host
  // collapsed to the canonical one and https://dev.truetick.gg/dashboard answered
  // 307 -> https://truetick.gg/login. A session doing DEV work landed on the
  // production panel, with live customer servers, believing it was a sandbox.
  // The rule these tests hold: a host inside the zone we own is kept as-is;
  // everything else collapses. Stated as a rule, not as a list of today's hosts,
  // so adding eu.truetick.gg tomorrow cannot silently reopen the teleport.
  it("keeps any host inside the zone we own, so an environment never redirects into another", () => {
    for (const host of ["dev.truetick.gg", "truetick.gg", "www.truetick.gg", "app.truetick.gg", "eu.truetick.gg"]) {
      expect(publicOrigin(h({ "x-forwarded-host": host }), "localhost:3000", "http"))
        .toBe(`https://${host}`);
    }
  });

  it("collapses hosts outside our zone, including near-misses a bare suffix test would accept", () => {
    for (const host of [
      "evil.example",
      "nottruetick.gg",          // bare endsWith("truetick.gg") would accept this
      "eviltruetick.gg",         // and this
      "truetick.gg.evil.com",    // zone name as a left label
      "truetick.gg:8080",        // our name, unexpected port
      "dev.truetick.gg.evil.com",
    ]) {
      expect(publicOrigin(h({ "x-forwarded-host": host }), "localhost:3000", "http"))
        .toBe("https://truetick.gg");
    }
  });
});
