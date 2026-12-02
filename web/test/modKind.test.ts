import { describe, expect, it } from "vitest";
import { modKindFor } from "@/lib/modKind";

describe("modKindFor", () => {
  it("says Plugins for PAPER and PURPUR", () => {
    expect(modKindFor("PAPER")).toEqual({ tab: "Plugins", singular: "plugin", plural: "plugins" });
    expect(modKindFor("PURPUR")).toEqual({ tab: "Plugins", singular: "plugin", plural: "plugins" });
  });

  it("says Mods for every mod loader", () => {
    expect(modKindFor("FABRIC")).toEqual({ tab: "Mods", singular: "mod", plural: "mods" });
    expect(modKindFor("FORGE")).toEqual({ tab: "Mods", singular: "mod", plural: "mods" });
    expect(modKindFor("NEOFORGE")).toEqual({ tab: "Mods", singular: "mod", plural: "mods" });
  });

  it("defaults to Mods rather than guessing Plugins for VANILLA/unknown/undefined", () => {
    expect(modKindFor("VANILLA")).toEqual({ tab: "Mods", singular: "mod", plural: "mods" });
    expect(modKindFor("")).toEqual({ tab: "Mods", singular: "mod", plural: "mods" });
    expect(modKindFor(undefined)).toEqual({ tab: "Mods", singular: "mod", plural: "mods" });
  });
});
