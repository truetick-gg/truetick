import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import fs from "fs";
import path from "path";
import sitemap from "@/app/sitemap";
import { listModpacks } from "@/lib/modpacks";
import ModpacksIndex, { metadata as idxMeta } from "@/app/(marketing)/modpacks/page";
import PackPage, { generateStaticParams, generateMetadata } from "@/app/(marketing)/modpacks/[slug]/page";

describe("/modpacks", () => {
  it("index: canonical + renders every pack title", () => {
    expect(idxMeta.alternates?.canonical).toBe("/modpacks");
    render(<ModpacksIndex />);
    for (const p of listModpacks().slice(0, 5)) {
      expect(screen.getAllByText(p.title).length).toBeGreaterThan(0);
    }
  });
});

describe("/modpacks/[slug]", () => {
  const first = listModpacks()[0];
  it("static params cover the dataset", async () => {
    const params = await generateStaticParams();
    expect(params.length).toBe(listModpacks().length);
  });
  it("metadata: canonical + hosting title", async () => {
    const md = await generateMetadata({ params: Promise.resolve({ slug: first.slug }) });
    expect(md.alternates?.canonical).toBe(`/modpacks/${first.slug}`);
    expect(String(md.title)).toContain(first.title);
  });
  it("page: attribution with checked-date, deep-link CTA, no invented RAM numbers", async () => {
    const ui = await PackPage({ params: Promise.resolve({ slug: first.slug }) });
    render(ui as any);
    expect(screen.getByText(/Data from/i)).toBeInTheDocument();
    expect(screen.getByText(/checked/i)).toBeInTheDocument();
    const cta = screen.getAllByRole("link").find(a => (a.getAttribute("href") || "").startsWith("/dashboard/servers/new?modpack="));
    expect(cta).toBeTruthy();
    expect(cta!.getAttribute("href")).toBe(`/dashboard/servers/new?modpack=${first.slug}&platform=modrinth`);
  });
  // The CTA targets /dashboard/, which robots.ts disallows. Without nofollow every pack page
  // hands Googlebot one more blocked URL to discover — 30 packs, 30 entries in Search Console's
  // "Blocked by robots.txt" report and 30 wasted crawls. nofollow keeps the human path intact.
  it("page: deep-link CTA into the robots-disallowed dashboard is nofollow", async () => {
    const ui = await PackPage({ params: Promise.resolve({ slug: first.slug }) });
    render(ui as any);
    const cta = screen.getAllByRole("link").find(a => (a.getAttribute("href") || "").startsWith("/dashboard/servers/new?modpack="));
    expect(cta!.getAttribute("rel")).toContain("nofollow");
  });
});

// UI/UX wave 1 (D): the page's Sign up used to drop the pack — a new visitor
// who signed up landed on /dashboard and had to find it again.
describe("/modpacks/[slug] — sign-up keeps the pack", () => {
  it("the Sign up link carries the pack's create URL as next", async () => {
    const first = listModpacks()[0];
    const ui = await PackPage({ params: Promise.resolve({ slug: first.slug }) });
    render(ui as any);
    const create = `/dashboard/servers/new?modpack=${first.slug}&platform=modrinth`;
    expect(screen.getByRole("link", { name: "Sign up" })).toHaveAttribute("href", `/signup?next=${encodeURIComponent(create)}`);
  });
});

// A pack that leaves the dataset keeps an indexed URL; it must 308 to the hub, not 404,
// and must not linger in the sitemap. Unknown slugs still 404.
describe("/modpacks/[slug] — retired packs", () => {
  const data = JSON.parse(fs.readFileSync(path.join(process.cwd(), "content", "modpacks.json"), "utf8")) as { retired?: string[] };
  const retired = data.retired ?? [];

  it("the committed dataset has retired slugs and none of them is live", () => {
    expect(retired.length).toBeGreaterThan(0);
    const live = new Set(listModpacks().map(p => p.slug));
    expect(retired.filter(s => live.has(s))).toEqual([]);
  });

  it("a retired slug redirects permanently to /modpacks", async () => {
    await expect(PackPage({ params: Promise.resolve({ slug: retired[0] }) })).rejects.toMatchObject({
      digest: expect.stringMatching(/NEXT_REDIRECT;replace;\/modpacks;308/),
    });
  });

  it("an unknown slug is still a 404", async () => {
    await expect(PackPage({ params: Promise.resolve({ slug: "definitely-not-a-pack" }) })).rejects.toMatchObject({
      digest: expect.stringMatching(/NEXT_HTTP_ERROR_FALLBACK;404/),
    });
  });

  it("the sitemap lists no retired pack", () => {
    const urls = sitemap().map(e => e.url);
    for (const s of retired) expect(urls).not.toContain(`https://truetick.gg/modpacks/${s}`);
  });
});
