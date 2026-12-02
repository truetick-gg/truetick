import { describe, expect, it } from "vitest";
import { validateMotd } from "@/lib/motd";

describe("validateMotd", () => {
  it("accepts empty (clears) and normal text incl. § codes", () => {
    expect(validateMotd("")).toBeNull();
    expect(validateMotd("My cool server §a✔")).toBeNull();
  });
  it("rejects >128 chars", () => {
    expect(validateMotd("a".repeat(129))).toMatch(/128/);
  });
  it("rejects newlines/control chars", () => {
    expect(validateMotd("a\nb")).toMatch(/single line/);
    expect(validateMotd("a\tb")).toMatch(/single line/);
  });
  it("rejects C1 controls and unicode line separators", () => {
    expect(validateMotd("ab")).toMatch(/single line/);
    expect(validateMotd("a b")).toMatch(/single line/);
    expect(validateMotd("a b")).toMatch(/single line/);
  });
  it("accepts exactly 128 chars", () => {
    expect(validateMotd("ё".repeat(128))).toBeNull();
  });
});
