import type { MetadataRoute } from "next";

export default function robots(): MetadataRoute.Robots {
  const disallow = ["/dashboard/", "/login", "/signup"];
  // Answer-engine crawlers get the same access as everyone, stated explicitly so
  // there's no ambiguity that we want to be cited (being surfaced in AI answers is
  // a channel for us). Allow-all already permits them; these named groups are an
  // intentional signal, not a new grant. AI-training crawlers stay on the wildcard.
  const answerBots = ["OAI-SearchBot", "PerplexityBot", "ClaudeBot"];
  return {
    rules: [
      { userAgent: "*", allow: "/", disallow },
      ...answerBots.map(userAgent => ({ userAgent, allow: "/", disallow })),
    ],
    sitemap: "https://truetick.gg/sitemap.xml",
  };
}
