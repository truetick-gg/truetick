/** @type {import('next-sitemap').IConfig} */
// The docs portal is a Nextra static export (`output: 'export'` → ./out). Nextra
// does not emit a sitemap or robots.txt, so the whole dev-docs asset was invisible
// to crawlers. next-sitemap runs as `postbuild`, enumerates the exported routes and
// writes sitemap.xml + robots.txt into ./out, which Caddy serves from /srv/docs.
// robots.txt points crawlers at the sitemap so docs.truetick.gg can be indexed and
// submitted to Search Console / Bing as its own asset.
module.exports = {
  siteUrl: "https://docs.truetick.gg",
  generateRobotsTxt: true,
  outDir: "./out",
  robotsTxtOptions: {
    policies: [{ userAgent: "*", allow: "/" }],
  },
};
