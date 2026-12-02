// Single source for external links used by the public site.
// NEXT_PUBLIC_DISCORD_INVITE is read at build time (the landing is statically
// prerendered) — changing it requires a rebuild of the panel image.
const invite = process.env.NEXT_PUBLIC_DISCORD_INVITE;
// A production image without the invite would ship dead "Open Discord" /
// "Contact us" CTAs (the Event plan's only purchase channel). The Dockerfile
// sets REQUIRE_PUBLIC_LINKS=1 so the image build fails loudly instead; plain
// `npm run build` (CI check, local dev) stays green without the env.
if (!invite && process.env.REQUIRE_PUBLIC_LINKS === "1") {
  throw new Error("NEXT_PUBLIC_DISCORD_INVITE must be set when building the production image");
}
export const DISCORD_INVITE = invite ?? "#";

// OAuth2 invite that adds the TrueTick management bot to a user's own server
// (also read at build time). Optional — when unset the panel hides the
// "Add bot to your server" button instead of shipping a dead link, so it is NOT
// part of the REQUIRE_PUBLIC_LINKS gate.
export const DISCORD_BOT_INVITE = process.env.NEXT_PUBLIC_DISCORD_BOT_INVITE ?? "";

// Self-hosted developer docs portal (Nextra on Caddy). Stable public URL — hardcoded,
// not env-gated, so links never ship as "#".
export const DOCS_URL = "https://docs.truetick.gg";

// Public brand profiles for Organization.sameAs (schema.org) — hardcoded stable
// public URLs, same rationale as DOCS_URL so the entity's social graph never ships
// as "#". Only real, live profiles belong here: a sameAs pointing at a dead or
// wrong profile misinforms search engines about which "TrueTick" this is (there is
// a similarly-named competitor). Discord is added separately in jsonld.ts because
// it's env-gated. YouTube is intentionally omitted until its channel URL is confirmed.
export const SOCIAL_PROFILES: readonly string[] = [
  "https://x.com/Truetickgg",
  "https://github.com/truetick-gg",
  "https://www.youtube.com/@truetickgg",
  "https://www.trustpilot.com/review/truetick.gg",
];

// Public slug of the showcase server whose live status the landing hero reads
// (spec 2026-08-29-landing-redesign §4). A public slug, not a secret, so it is
// a constant rather than env: the value stays traceable from the code and
// cannot differ between builds. The server is flat 24/7 on NA specifically so
// the hero's normal state is a live reading — see spec §8.
export const SHOWCASE_SLUG = "demo-k0man9";
