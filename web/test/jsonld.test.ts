import { describe, it, expect } from "vitest";
import { landingJsonLd, faqJsonLd, blogPostJsonLd, comparePageJsonLd, guideJsonLd, helpArticleJsonLd, devPageJsonLd } from "@/lib/jsonld";
import { DEFAULT_FAQ } from "@/lib/faq-data";

describe("landingJsonLd", () => {
  it("emits Organization + Service with USD offers and no ratings", () => {
    const ld = landingJsonLd();
    expect(ld["@context"]).toBe("https://schema.org");
    const graph = ld["@graph"] as Array<Record<string, any>>;
    const types = graph.map(n => n["@type"]);
    expect(types).toContain("Organization");
    expect(types).toContain("Service");
    const svc = graph.find(n => n["@type"] === "Service")!;
    expect(svc.offers.every((o: any) => o.priceCurrency === "USD")).toBe(true);
    expect(JSON.stringify(ld)).not.toContain("aggregateRating"); // honesty: no fabricated ratings
  });

  it("includes an Organization with a logo and a WebSite node", () => {
    const graph = landingJsonLd()["@graph"] as Array<Record<string, any>>;
    const org = graph.find(n => n["@type"] === "Organization")!;
    expect(String(org.logo)).toContain("/brand/");
    expect(org.url).toBe("https://truetick.gg");
    const site = graph.find(n => n["@type"] === "WebSite")!;
    expect(site).toBeTruthy();
    expect(site.url).toBe("https://truetick.gg");
  });

  it("lists the real brand profiles in Organization.sameAs (entity disambiguation)", () => {
    const graph = landingJsonLd()["@graph"] as Array<Record<string, any>>;
    const org = graph.find(n => n["@type"] === "Organization")!;
    expect(Array.isArray(org.sameAs)).toBe(true);
    const joined = (org.sameAs as string[]).join(" ");
    expect(joined).toContain("x.com/Truetickgg");
    expect(joined).toContain("github.com/truetick-gg");
    expect(joined).toContain("trustpilot.com/review/truetick.gg");
    // honesty: never ship a placeholder "#" into structured data
    expect(org.sameAs).not.toContain("#");
  });
});

describe("faqJsonLd", () => {
  it("maps every FAQ item to a Question/Answer pair", () => {
    const f = faqJsonLd(DEFAULT_FAQ);
    expect(f["@type"]).toBe("FAQPage");
    expect(f.mainEntity).toHaveLength(DEFAULT_FAQ.length);
    for (const q of f.mainEntity) {
      expect(q["@type"]).toBe("Question");
      expect(q.name).toBeTruthy();
      expect(q.acceptedAnswer["@type"]).toBe("Answer");
      expect(q.acceptedAnswer.text).toBeTruthy();
    }
  });
});

describe("blogPostJsonLd", () => {
  const post = { slug: "why-it-lags", title: "Why it lags", description: "Because.", date: "2026-06-08" };
  const graph = blogPostJsonLd(post)["@graph"] as Array<Record<string, any>>;

  it("emits a BlogPosting with dates, author and publisher", () => {
    const a = graph.find(n => n["@type"] === "BlogPosting")!;
    expect(a.headline).toBe("Why it lags");
    expect(a.datePublished).toBe("2026-06-08");
    expect(a.dateModified).toBe("2026-06-08");
    expect(a.author).toBeTruthy();
    expect(a.publisher).toBeTruthy();
    expect(a.url).toBe("https://truetick.gg/blog/why-it-lags");
  });

  it("dateModified follows updated when the post was edited", () => {
    const g = blogPostJsonLd({ ...post, updated: "2026-09-01" })["@graph"] as Array<Record<string, any>>;
    expect(g.find(n => n["@type"] === "BlogPosting")!.dateModified).toBe("2026-09-01");
  });

  it("emits a 3-level breadcrumb ending at the post", () => {
    const bc = graph.find(n => n["@type"] === "BreadcrumbList")! as { itemListElement: Array<{ item: string }> };
    expect(bc.itemListElement).toHaveLength(3);
    expect(bc.itemListElement[2].item).toBe("https://truetick.gg/blog/why-it-lags");
  });
});

describe("comparePageJsonLd", () => {
  const doc = { slug: "aternos", title: "TrueTick vs Aternos", description: "d", date: "2026-07-01", competitor: "Aternos" };
  const graph = comparePageJsonLd(doc)["@graph"] as Array<Record<string, any>>;
  it("emits an Article and a 3-level breadcrumb under /compare", () => {
    const a = graph.find(n => n["@type"] === "Article")!;
    expect(a.headline).toBe("TrueTick vs Aternos");
    const bc = graph.find(n => n["@type"] === "BreadcrumbList")! as { itemListElement: Array<{ item: string }> };
    expect(bc.itemListElement).toHaveLength(3);
    expect(bc.itemListElement[2].item).toBe("https://truetick.gg/compare/aternos");
  });
});

describe("guideJsonLd", () => {
  const doc = { slug: "how-to-make-a-minecraft-server", title: "How to make a Minecraft server", description: "d", date: "2026-07-01", steps: ["Pick a version", "Create the server", "Invite friends"] };
  const graph = guideJsonLd(doc)["@graph"] as Array<Record<string, any>>;
  it("emits a HowTo with one step per doc.steps entry", () => {
    const h = graph.find(n => n["@type"] === "HowTo")!;
    expect(h.name).toBe("How to make a Minecraft server");
    expect(h.step).toHaveLength(3);
    expect(h.step[0]["@type"]).toBe("HowToStep");
    expect(h.step[0].text).toBe("Pick a version");
  });

  it("guide Article dateModified falls back to date without updated", () => {
    const a = (guideJsonLd(doc)["@graph"] as Array<Record<string, any>>).find(n => n["@type"] === "Article")!;
    expect(a.dateModified).toBe("2026-07-01");
  });

  it("emits an Article carrying the dates HowTo can't", () => {
    const g = guideJsonLd({ ...doc, updated: "2026-09-23" })["@graph"] as Array<Record<string, any>>;
    const a = g.find(n => n["@type"] === "Article")!;
    expect(a.headline).toBe("How to make a Minecraft server");
    expect(a.datePublished).toBe("2026-07-01");
    expect(a.dateModified).toBe("2026-09-23");
    expect(a.author).toEqual({ "@id": "https://truetick.gg/#org" });
    expect(a.url).toBe("https://truetick.gg/guides/how-to-make-a-minecraft-server");
  });
});

describe("helpArticleJsonLd", () => {
  const doc = { slug: "import-world", title: "Import an existing world", description: "d", date: "2026-08-14" };
  const graph = helpArticleJsonLd(doc)["@graph"] as Array<Record<string, any>>;
  it("emits an Article and a 3-level breadcrumb under /help", () => {
    const a = graph.find(n => n["@type"] === "Article")!;
    expect(a.headline).toBe("Import an existing world");
    expect(a.url).toBe("https://truetick.gg/help/import-world");
    const bc = graph.find(n => n["@type"] === "BreadcrumbList")! as { itemListElement: Array<{ name: string; item: string }> };
    expect(bc.itemListElement).toHaveLength(3);
    expect(bc.itemListElement[1].name).toBe("Help");
    expect(bc.itemListElement[1].item).toBe("https://truetick.gg/help");
    expect(bc.itemListElement[2].item).toBe("https://truetick.gg/help/import-world");
  });
});

describe("devPageJsonLd", () => {
  it("emits a WebPage for /developers with no fabricated ratings", () => {
    const ld = devPageJsonLd();
    const page = (ld["@graph"] as Array<Record<string, any>>).find(n => n["@type"] === "WebPage")!;
    expect(page.url).toBe("https://truetick.gg/developers");
    expect(page.name).toMatch(/developer/i);
    expect(JSON.stringify(ld)).not.toMatch(/aggregateRating|ratingValue/i);
  });
});

import { modpackJsonLd } from "@/lib/jsonld";

describe("modpackJsonLd", () => {
  const pack = { slug: "atm10", title: "All the Mods 10", summary: "s", bodyExcerpt: "b", iconUrl: "i", loaders: ["neoforge"], gameVersions: ["1.21"], downloads: 1, followers: 1, updated: "2026-05-01", categories: [], modrinthUrl: "https://modrinth.com/modpack/atm10" };
  it("emits WebPage + Service/Offer + 3-level breadcrumb, no ratings", () => {
    const g = modpackJsonLd(pack as any)["@graph"] as Array<Record<string, any>>;
    expect(g.find(n => n["@type"] === "WebPage")!.url).toBe("https://truetick.gg/modpacks/atm10");
    const bc = g.find(n => n["@type"] === "BreadcrumbList")! as any;
    expect(bc.itemListElement).toHaveLength(3);
    expect(JSON.stringify(g)).not.toMatch(/aggregateRating/i);
  });

  it("advertises paid hosting offers only — no free ($0) offer a 2 GB tier can't fulfil", () => {
    const g = modpackJsonLd(pack as any)["@graph"] as Array<Record<string, any>>;
    const svc = g.find(n => n["@type"] === "Service")!;
    expect(svc.offers.length).toBeGreaterThan(0);
    expect(svc.offers.every((o: any) => o.priceCurrency === "USD")).toBe(true);
    expect(svc.offers.some((o: any) => o.price === "0.00")).toBe(false);
  });
});

