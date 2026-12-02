import { describe, it, expect } from "vitest";
import { cx } from "@/components/ui/cx";
describe("cx", () => {
  it("joins truthy strings with spaces", () => { expect(cx("btn", "btn-primary")).toBe("btn btn-primary"); });
  it("drops falsy values", () => { expect(cx("btn", false, undefined, null, "", "on")).toBe("btn on"); });
  it("returns empty string for no truthy parts", () => { expect(cx(false, undefined)).toBe(""); });
});
