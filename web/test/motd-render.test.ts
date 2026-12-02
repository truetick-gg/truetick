import { describe, it, expect } from "vitest";
import { parseMotd, motdLineCount, MOTD_DEFAULT_COLOR } from "@/lib/motd-render";

const texts = (motd: string) => parseMotd(motd).map((l) => l.map((s) => s.text).join(""));

describe("parseMotd", () => {
  it("plain text is one default-colour span", () =>
    expect(parseMotd("Hello")).toEqual([[{ text: "Hello", color: MOTD_DEFAULT_COLOR, bold: false, italic: false, underline: false, strike: false, obfuscated: false }]]));
  it("a colour code colours what follows", () => expect(parseMotd("§aGreen")[0][0].color).toBe("#55FF55"));
  it("a colour code resets bold, like the game", () => {
    const [bold, red] = parseMotd("§lB§cR")[0];
    expect(bold.bold).toBe(true);
    expect(red.bold).toBe(false);
    expect(red.color).toBe("#FF5555");
  });
  it("§r resets everything", () => {
    const spans = parseMotd("§a§lX§rY")[0];
    expect(spans[1]).toMatchObject({ text: "Y", color: MOTD_DEFAULT_COLOR, bold: false });
  });
  it("an unknown code is dropped with its §", () => expect(texts("a§zb")).toEqual(["ab"]));
  it("a trailing lone § is dropped", () => expect(texts("ab§")).toEqual(["ab"]));
  it("a literal \\n starts line two", () => expect(texts(String.raw`one\ntwo`)).toEqual(["one", "two"]));
  it("the list shows two lines at most", () => expect(texts(String.raw`a\nb\nc`)).toEqual(["a", "b"]));
});

describe("motdLineCount (same rule as the proxy's ownerMOTDLines)", () => {
  it.each([
    ["", 0],
    ["Solo", 1],
    [String.raw`Solo\n`, 1],
    [String.raw`a\nb`, 2],
    [String.raw`a\nb\nc`, 2],
  ])("%j → %i", (motd, n) => expect(motdLineCount(motd)).toBe(n));
});
