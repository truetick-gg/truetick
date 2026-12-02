import { describe, it, expect } from "vitest";
import { GET } from "@/app/llms.txt/route";

describe("llms.txt", () => {
  it("serves a plain-text map of the site's key pages", async () => {
    const res = await GET();
    expect(res.headers.get("content-type")).toMatch(/text\/plain/);
    const body = await res.text();
    expect(body).toMatch(/^# TrueTick/);
    expect(body).toContain("https://truetick.gg/pricing");
    expect(body).toContain("https://truetick.gg/developers");
    expect(body).toContain("https://docs.truetick.gg");
    expect(body).toContain("/compare/aternos");
    expect(body).toContain("/guides/how-to-make-a-minecraft-server");
    expect(body).toContain("/blog/live-dev-loop-for-minecraft-plugins");
  });

  it("stays honest: no superlative/fabricated-rating language", async () => {
    const body = await (await GET()).text();
    expect(body).not.toMatch(/best host|#1|cheapest|aggregateRating/i);
  });

  it("lists the modpack section", async () => {
    const body = await (await GET()).text();
    expect(body).toContain("https://truetick.gg/modpacks");
  });
});
