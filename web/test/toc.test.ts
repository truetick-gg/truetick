import { describe, it, expect } from "vitest";
import { slugify, injectHeadingIds } from "@/lib/toc";

describe("slugify", () => {
  it("lowercases and dashes spaces", () => {
    expect(slugify("TPS: the server’s heartbeat")).toBe("tps-the-servers-heartbeat");
  });
  it("drops punctuation and html entities", () => {
    expect(slugify("What &amp; why?")).toBe("what-why");
  });
});

describe("injectHeadingIds", () => {
  it("adds ids to h2 and collects toc in order", () => {
    const { html, toc } = injectHeadingIds("<h2>One</h2><p>x</p><h2>Two &amp; three</h2>");
    expect(html).toContain('<h2 id="one">One</h2>');
    expect(html).toContain('<h2 id="two-three">Two &amp; three</h2>');
    expect(toc).toEqual([{ id: "one", text: "One" }, { id: "two-three", text: "Two & three" }]);
  });
  it("suffixes duplicate ids", () => {
    const { toc } = injectHeadingIds("<h2>Setup</h2><h2>Setup</h2>");
    expect(toc.map(t => t.id)).toEqual(["setup", "setup-2"]);
  });
  it("strips inline tags from toc text", () => {
    const { toc } = injectHeadingIds("<h2>Use <code>/tps</code> now</h2>");
    expect(toc[0].text).toBe("Use /tps now");
  });
});
