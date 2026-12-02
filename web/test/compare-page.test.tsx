import { describe, it, expect } from "vitest";
import { generateStaticParams, generateMetadata } from "@/app/(marketing)/compare/[slug]/page";
import { getDoc } from "@/lib/content";

describe("/compare/[slug]", () => {
  it("statically generates one page per compare doc, min 3", async () => {
    const params = await generateStaticParams();
    expect(params.length).toBeGreaterThanOrEqual(3);
    expect(params.map((p: any) => p.slug)).toContain("aternos");
  });
  it("sets a self canonical", async () => {
    const md = await generateMetadata({ params: Promise.resolve({ slug: "aternos" }) });
    expect(md.alternates?.canonical).toBe("/compare/aternos");
  });
  it("uses a short metaTitle so the SERP <title> doesn't truncate", async () => {
    const doc = getDoc("compare", "aternos")!;
    expect(doc.metaTitle).toBeTruthy();
    const md = await generateMetadata({ params: Promise.resolve({ slug: "aternos" }) });
    expect(String(md.title)).toBe(doc.metaTitle);
    // "%s — TrueTick" template adds the brand suffix; keep the full SERP title short.
    expect(String(md.title).length + " — TrueTick".length).toBeLessThanOrEqual(62);
  });
});
