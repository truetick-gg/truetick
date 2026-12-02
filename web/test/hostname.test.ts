import { describe, it, expect } from "vitest";
import { parseLabel, serverHostname, isReservedLabel } from "../lib/hostname";

// Players join <label>.<domain>:25565 and the wake-proxy matches the MC
// handshake's ServerAddress against the stored hostname EXACTLY — so the
// stored hostname must be the full public name, and the label must be a
// valid DNS label (raw user input like "qa_test_server" broke prod).
describe("parseLabel", () => {
  it("normalizes underscores and case to a DNS label", () => {
    expect(parseLabel("qa_test_server")).toBe("qa-test-server");
    expect(parseLabel("My Server!")).toBe("my-server");
  });

  it("rejects input with no usable characters", () => {
    expect(parseLabel("---")).toBe("");
    expect(parseLabel("")).toBe("");
  });

  it("caps the label at 63 chars without a trailing dash", () => {
    const label = parseLabel("a".repeat(62) + "-b");
    expect(label.length).toBeLessThanOrEqual(63);
    expect(label.endsWith("-")).toBe(false);
  });
});

describe("serverHostname", () => {
  it("appends the public domain when configured", () => {
    expect(serverHostname("qa-test-server", "truetick.gg")).toBe("qa-test-server.truetick.gg");
  });

  it("falls back to the bare label in dev (no domain)", () => {
    expect(serverHostname("qa-test-server", undefined)).toBe("qa-test-server");
  });
});

describe("isReservedLabel", () => {
  it("flags system subdomains and node labels", () => {
    for (const r of ["www", "app", "api", "docs", "mc", "na", "eu", "admin"]) {
      expect(isReservedLabel(r)).toBe(true);
    }
  });
  it("is case-insensitive", () => {
    expect(isReservedLabel("WWW")).toBe(true);
  });
  it("allows normal names", () => {
    expect(isReservedLabel("mybest")).toBe(false);
  });
});
