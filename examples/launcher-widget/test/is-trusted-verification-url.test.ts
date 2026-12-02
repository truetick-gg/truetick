import { describe, it, expect } from "vitest";
import { isTrustedVerificationUrl } from "../src/widget";

const PANEL_ORIGIN = "https://truetick.gg";

describe("isTrustedVerificationUrl", () => {
  it("accepts an https URL on the panel origin", () => {
    expect(isTrustedVerificationUrl("https://truetick.gg/device?user_code=ABCD-1234", PANEL_ORIGIN)).toBe(true);
  });

  it("rejects http (not https)", () => {
    expect(isTrustedVerificationUrl("http://truetick.gg/device", PANEL_ORIGIN)).toBe(false);
  });

  it("rejects javascript:", () => {
    expect(isTrustedVerificationUrl("javascript:alert(1)", PANEL_ORIGIN)).toBe(false);
  });

  it("rejects data:", () => {
    expect(isTrustedVerificationUrl("data:text/html,<script>alert(1)</script>", PANEL_ORIGIN)).toBe(false);
  });

  it("rejects a different host", () => {
    expect(isTrustedVerificationUrl("https://evil.com/device", PANEL_ORIGIN)).toBe(false);
  });

  it("rejects a lookalike host", () => {
    expect(isTrustedVerificationUrl("https://truetick.gg.evil.com/device", PANEL_ORIGIN)).toBe(false);
  });

  it("rejects a malformed URL", () => {
    expect(isTrustedVerificationUrl("not a url", PANEL_ORIGIN)).toBe(false);
  });

  it("rejects an empty string", () => {
    expect(isTrustedVerificationUrl("", PANEL_ORIGIN)).toBe(false);
  });
});
