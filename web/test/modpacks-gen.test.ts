import { describe, it, expect } from "vitest";
// @ts-expect-error plain mjs module
import { passesGate, toPackMeta, buildDataset, retiredSlugs } from "@/lib/modpacks-gen.mjs";

const NOW = new Date("2026-07-02T00:00:00Z");
const base = {
  slug: "atm10", title: "All the Mods 10", description: "ATM10 kitchen sink",
  body: "x".repeat(400), icon_url: "https://cdn.modrinth.com/icon.png",
  loaders: ["neoforge"], game_versions: ["1.21", "1.21.1"],
  downloads: 2_000_000, followers: 9000, updated: "2026-05-01T00:00:00Z",
  categories: ["kitchen-sink"], server_side: "required",
};

describe("passesGate", () => {
  it("accepts a healthy pack", () => expect(passesGate(base, NOW)).toBe(true));
  it("accepts server_side optional", () =>
    expect(passesGate({ ...base, server_side: "optional" }, NOW)).toBe(true));
  it.each([
    ["no icon", { icon_url: "" }],
    ["short body", { body: "tiny" }],
    ["unsupported loader", { loaders: ["quilt"] }],
    ["no versions", { game_versions: [] }],
    ["low downloads", { downloads: 99_999 }],
    ["stale 2y+", { updated: "2024-06-01T00:00:00Z" }],
    ["empty description", { description: "" }],
    ["client-only (server_side unsupported)", { server_side: "unsupported" }],
    ["client-only (server_side unknown)", { server_side: "unknown" }],
    // Real 2026-09-24 bodies: the author says the Modrinth build isn't the full pack / isn't tested.
    ["author: no server pack on Modrinth", { body: "x".repeat(400) + " We are also unable to upload serverpacks here." }],
    ["author: mods that can't be added to Modrinth", { body: "x".repeat(400) + " There are many mods that can't be added to Modrinth (they don't allow it)." }],
    ["author: not fully tested", { body: "x".repeat(400) + " This modpack is not fully tested, expect bugs." }],
  ])("rejects: %s", (_n, patch) => expect(passesGate({ ...base, ...patch }, NOW)).toBe(false));
});

describe("toPackMeta", () => {
  it("maps fields, strips markdown, caps excerpt at 900", () => {
    const p = toPackMeta({ ...base, body: "# H\n**bold** " + "word ".repeat(400) });
    expect(p.slug).toBe("atm10");
    expect(p.modrinthUrl).toBe("https://modrinth.com/modpack/atm10");
    expect(p.bodyExcerpt.length).toBeLessThanOrEqual(900);
    expect(p.bodyExcerpt).not.toMatch(/[#*]/);
    expect(p.gameVersions.length).toBeLessThanOrEqual(8);
  });

  it("strips reference-style links and decodes/strips HTML entities", () => {
    const p = toPackMeta({ ...base, body: "See [the wiki][1] &amp; caf&eacute; " + "x".repeat(300) });
    expect(p.bodyExcerpt).toContain("the wiki");
    expect(p.bodyExcerpt).toContain("&");
    expect(p.bodyExcerpt).not.toContain("[1]");
    expect(p.bodyExcerpt).not.toContain("&eacute;");
  });

  it("decodes double-encoded entities without collapsing words", () => {
    const p = toPackMeta({
      ...base,
      body: "Pok&amp;eacute;mon caf&amp;eacute; &amp;mdash; ok " + "x".repeat(300),
    });
    expect(p.bodyExcerpt).toContain("Pokémon");
    expect(p.bodyExcerpt).toContain("café");
    expect(p.bodyExcerpt).toContain("—");
  });

  it("strips markdown tables entirely", () => {
    const p = toPackMeta({
      ...base,
      body:
        "Intro text here.\n\n| Loader | Version |\n| --- | --- |\n| Forge | 1.20.1 |\n\n" +
        "More prose after the table. " + "x".repeat(300),
    });
    expect(p.bodyExcerpt).not.toContain("|");
    expect(p.bodyExcerpt).not.toContain("---");
    expect(p.bodyExcerpt).toContain("Intro text here");
    expect(p.bodyExcerpt).toContain("More prose after the table");
  });

  it("falls back to summary when body is majority non-Latin", () => {
    const p = toPackMeta({
      ...base,
      description: "An English summary",
      body: "简体中文的介绍".repeat(60),
    });
    expect(p.bodyExcerpt).toBe("An English summary");
  });

  it("keeps the body excerpt for Latin-majority bodies", () => {
    const p = toPackMeta({ ...base, body: "A long English body ".repeat(30) });
    expect(p.bodyExcerpt.startsWith("A long English body")).toBe(true);
  });

  it("uses empty excerpt when both body and summary are non-Latin", () => {
    const p = toPackMeta({
      ...base,
      description: "厌倦了每次开局都是一样的钻石剑和弓？",
      body: "简体中文的介绍".repeat(60),
    });
    expect(p.bodyExcerpt).toBe("");
  });

  it("scrubs a host's bare domain link, not just its spaced name", () => {
    // Real 2026-09-24 body (heropack-verse): the promo was only a URL, no "Bisect Hosting".
    const p = toPackMeta({
      ...base,
      body: "A 1.7.10 superhero server with a vast variety of suits. It is not associated with the mod creator. https://bisecthosting.com/celestialnetwork " + "y".repeat(200),
    });
    expect(p.bodyExcerpt).not.toMatch(/bisect/i);
    expect(p.bodyExcerpt).toMatch(/superhero server/);
  });

  it("scrubs third-party host promo sentences but keeps surrounding prose", () => {
    const p = toPackMeta({
      ...base,
      body:
        "This modpack has great tech mods and a cozy questline. " +
        "Click the banner for a discount with Nodecraft server hosting! " +
        "I recommend using Bisec Hosting for your server needs. " +
        "Want to setup a server using our official server host, click the banner below! " +
        "Use our code withrage to get 25% discount! " +
        "Enjoy exploring the world and fighting bosses. " + "x".repeat(200),
    });
    expect(p.bodyExcerpt).not.toMatch(/nodecraft/i);
    expect(p.bodyExcerpt).not.toMatch(/bisec/i);
    expect(p.bodyExcerpt).not.toMatch(/banner/i);
    expect(p.bodyExcerpt).not.toMatch(/withrage/i);
    expect(p.bodyExcerpt).not.toMatch(/discount/i);
    expect(p.bodyExcerpt).toContain("This modpack has great tech mods and a cozy questline.");
    expect(p.bodyExcerpt).toContain("Enjoy exploring the world and fighting bosses.");
  });

  it("strips tilde emphasis, unescapes punctuation, collapses hr rules, tidies dangling separators", () => {
    const p = toPackMeta({
      ...base,
      body:
        "Craft ~~amazing~~ builds with swords, , bows and , shields " +
        "using version 1\\.20\\.1 now updated.\n\n---\n\nMore text after the rule. " +
        "x".repeat(200),
    });
    expect(p.bodyExcerpt).not.toContain("~");
    expect(p.bodyExcerpt).not.toContain("\\");
    expect(p.bodyExcerpt).toContain("1.20.1");
    expect(p.bodyExcerpt).not.toMatch(/,\s*,/);
    expect(p.bodyExcerpt).not.toMatch(/ ,/);
    expect(p.bodyExcerpt).toContain("swords, bows and shields");
    expect(p.bodyExcerpt).toContain("More text after the rule");
  });
});

describe("buildDataset", () => {
  it("gates, sorts by downloads desc, caps at 30, stamps fetchedAt", () => {
    const many = Array.from({ length: 40 }, (_, i) => ({ ...base, slug: `p${i}`, downloads: 100_000 + i }));
    const bad = { ...base, slug: "bad", downloads: 10 };
    const ds = buildDataset([...many, bad], NOW);
    expect(ds.packs.length).toBe(30);
    expect(ds.packs[0].downloads).toBeGreaterThan(ds.packs[29].downloads);
    expect(ds.packs.find((p: any) => p.slug === "bad")).toBeUndefined();
    expect(ds.fetchedAt).toBe(NOW.toISOString());
  });

  it("drops packs whose final excerpt is empty or non-Latin", () => {
    const good = { ...base, slug: "good", body: "This is a detailed modpack description. ".repeat(20) };
    const tableOnly = {
      ...base,
      slug: "battlearmorytacz",
      body: "| Loader | Version |\n| --- | --- |\n| Forge | 1.20 |\n".repeat(30),
      description: "中文简介",
    };
    const ds = buildDataset([good, tableOnly], NOW);
    const slugs = ds.packs.map((p: any) => p.slug);
    expect(slugs).toContain("good");
    expect(slugs).not.toContain("battlearmorytacz");
  });

  it("drops packs with a CJK-majority title even when the excerpt is Latin", () => {
    const good = { ...base, slug: "good-en", body: "This is a detailed modpack description. ".repeat(20) };
    const cjkTitle = {
      ...base,
      slug: "rso",
      title: "红石生电优化整合包",
      body: "This is a detailed modpack description. ".repeat(20),
    };
    const ds = buildDataset([good, cjkTitle], NOW);
    const slugs = ds.packs.map((p: any) => p.slug);
    expect(slugs).toContain("good-en");
    expect(slugs).not.toContain("rso");
  });

  it("drops packs with a CJK-majority summary even when the excerpt is Latin", () => {
    const good = { ...base, slug: "good-en", body: "This is a detailed modpack description. ".repeat(20) };
    const cjkSummary = {
      ...base,
      slug: "zombie-invade-100-days",
      description: "僵尸入侵一百天生存挑战整合包",
      body: "This is a detailed modpack description. ".repeat(20),
    };
    const ds = buildDataset([good, cjkSummary], NOW);
    const slugs = ds.packs.map((p: any) => p.slug);
    expect(slugs).toContain("good-en");
    expect(slugs).not.toContain("zombie-invade-100-days");
  });

  it("extracts Latin-majority metaSummary from bilingual description (CJK-then-EN)", () => {
    const bilingual = {
      ...base,
      slug: "zombie-invade-100-days",
      description: "僵尸入侵 100 天（…）—— Same as Forge Labs 100 Days but with more chaos mods and biome combinations. Challenge yourself.",
      body: "This is a detailed modpack description. ".repeat(20),
    };
    const ds = buildDataset([bilingual], NOW);
    expect(ds.packs.length).toBe(1);
    const p = ds.packs[0];
    expect(p.slug).toBe("zombie-invade-100-days");
    expect(p.metaSummary).toMatch(/^Same as Forge Labs/);
  });

  it("drops packs with no Latin-majority sentences (all-CJK or mixed-minimal-English)", () => {
    const allCjk = {
      ...base,
      slug: "all-cjk",
      description: "这是一个全中文的描述，没有任何英文",
      body: "This is a detailed modpack description. ".repeat(20),
    };
    const ds = buildDataset([allCjk], NOW);
    const slugs = ds.packs.map((p: any) => p.slug);
    expect(slugs).not.toContain("all-cjk");
  });

  it("normalizes whitespace in summary and metaSummary", () => {
    const multi = {
      ...base,
      slug: "whitespace-test",
      description: "This is a   summary with\nmultiple   spaces\n\nand newlines.",
      body: "This is a detailed modpack description. ".repeat(20),
    };
    const p = toPackMeta(multi);
    expect(p.summary).toBe("This is a summary with multiple spaces and newlines.");
    expect(p.metaSummary).toMatch(/^This is a summary/);
    expect(p.metaSummary).not.toContain("\n");
  });

  it("truncates metaSummary to ≤160 chars at sentence boundaries", () => {
    const long = {
      ...base,
      slug: "long-desc",
      description:
        "This is a very long summary that goes on and on and on with lots of detail. " +
        "This is a second sentence that is also quite long and adds even more information. " +
        "This is a third sentence for good measure.",
      body: "This is a detailed modpack description. ".repeat(20),
    };
    const p = toPackMeta(long);
    expect(p.metaSummary.length).toBeLessThanOrEqual(160);
    expect(p.metaSummary).toMatch(/^This is a very long summary/);
  });
});

describe("retiredSlugs", () => {
  it("keeps every slug that once had a page and is gone now, accumulating across refreshes", () => {
    const prev = { packs: [{ slug: "a" }, { slug: "b" }], retired: ["old"] };
    expect(retiredSlugs(prev, [{ slug: "a" }, { slug: "c" }])).toEqual(["b", "old"]);
  });

  it("drops a slug from the list once it is back in the dataset", () => {
    expect(retiredSlugs({ packs: [], retired: ["b"] }, [{ slug: "b" }])).toEqual([]);
  });
});
