import { describe, it, expect } from "vitest";
import { generateStaticParams, generateMetadata } from "@/app/(marketing)/guides/[slug]/page";
import { getDoc } from "@/lib/content";

describe("/guides/[slug]", () => {
  it("generates the pillar guide with HowTo steps in frontmatter", async () => {
    const params = await generateStaticParams();
    expect(params.map((p: any) => p.slug)).toContain("how-to-make-a-minecraft-server");
    const doc = getDoc("guides", "how-to-make-a-minecraft-server")!;
    expect((doc.steps ?? []).length).toBeGreaterThanOrEqual(3);
  });
  it("sets a self canonical", async () => {
    const md = await generateMetadata({ params: Promise.resolve({ slug: "how-to-make-a-minecraft-server" }) });
    expect(md.alternates?.canonical).toBe("/guides/how-to-make-a-minecraft-server");
  });
});
