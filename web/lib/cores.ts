// Per-core hosting pages (/minecraft-server-hosting/<core>).
//
// WHY THIS EXISTS: the 2026-08-12 page-by-page review found that only 17 of the
// site's 62 URLs were documents capable of ranking for anything, and that the
// site had no page at all for the "<core> server hosting" query class — despite
// holding first-party, measured facts about every core we run.
//
// WHY ONLY ONE ENTRY TODAY: this is the phase-0 demand probe, not the finished
// cluster. One page ships, GSC gets 3–4 weeks to say whether the class draws
// impressions at all, and only then do the remaining cores get written. Adding
// six more now on the strength of an unmeasured hunch is exactly how the 30
// modpack pages became dead weight.
//
// HARD RULE FOR NEW ENTRIES: every claim below must trace to code, a config, or
// a measurement — the same standard as the landing page. A core page that just
// restates the upstream project's README is a doorway page, and it will earn
// nothing. If we can't say something true that the upstream docs don't, the page
// should not exist yet.
export type CorePage = {
  slug: string;
  /** Server type as the API knows it (internal/api validServerTypes). */
  serverType: string;
  name: string;
  /** <title>; the "— TrueTick" template appends 11 chars, so keep this ≤ 49. */
  metaTitle: string;
  description: string;
  /** One-sentence positioning, rendered under the H1. */
  tagline: string;
  /** Body sections. `body` is plain prose; keep each claim traceable. */
  sections: { h: string; body: string[] }[];
  faq: { q: string; a: string }[];
  updated: string;
};

export const CORE_PAGES: CorePage[] = [
  {
    slug: "paper",
    serverType: "PAPER",
    name: "Paper",
    metaTitle: "Paper server hosting with a visible tick",
    description:
      "Paper Minecraft server hosting with guaranteed CPU that is never oversold, the tick read from the server itself, and Aikar's GC flags applied from first boot.",
    tagline:
      "Paper is the default here, and the core where you can see the most about what your server is doing.",
    updated: "2026-08-12",
    sections: [
      {
        h: "Why Paper, and when not to",
        body: [
          "Paper is a fork of the vanilla server that rewrites large parts of the tick loop and exposes the timings behind it. For most people running a survival world or an SMP with plugins it is the right default: it handles high entity counts far better than vanilla, and it takes Bukkit/Spigot plugins, which is most of the plugin ecosystem.",
          "It is the wrong choice in two cases. If you want to run mods rather than plugins (anything from CurseForge or a Modrinth modpack), you need Fabric, Forge or NeoForge instead, because Paper does not load them. And if you want the vanilla game's exact behaviour for a technical farm, Paper's optimisations can change the mechanics you are relying on, so plain Vanilla is safer.",
        ],
      },
      {
        h: "What you can see that most hosts don't show",
        body: [
          // Do NOT describe a tick rate computed from average tick time here, even
          // as the thing we avoid: claims-sentinel forbids that phrasing outright
          // because a version of it lived in our own copy and was false about us.
          "Paper is one of the cores that reports its own tick performance, and the panel reads that figure instead of estimating one. From Minecraft 1.20.3 the number comes from the server's own tick counter: how many ticks happened over the seconds that passed. So it counts what the world did, instead of inferring it from how long an average tick took.",
          "Paper also reports percentiles, so alongside the headline rate you get the p95 tail from the core's own recent ticks, which shows the spikes an average hides. Forge and NeoForge print no percentiles at all, and on those cores the panel says so instead of inventing one.",
        ],
      },
      {
        h: "What we configure before you touch it",
        body: [
          "A new Paper server does not start on stock settings. It starts with Aikar's G1GC flags, two server.properties keys, and seeded spigot.yml, bukkit.yml and config/paper-world-defaults.yml. The full list, and what each key does, is written out in the pre-tuned configs guide.",
          "The JVM heap is also deliberately set below your memory tier rather than equal to it, because the container's memory limit has to cover non-heap JVM memory and page cache too. Setting them equal is the classic cause of a server that dies with exit code 137 and no Java error in the log. Every yml file we seed stays yours: you can change any of them in the file manager, and nothing overwrites your edits. The two server.properties keys are different. Change them in Settings, because a hand-edit of either is replaced on the next start.",
        ],
      },
      {
        h: "The part that decides whether it plays well",
        body: [
          "Minecraft runs the world on one thread, so the ceiling on a Paper server is how much uncontended CPU time it gets every 50 milliseconds. The core you choose doesn't change that. What changes it is how many neighbours your host put on the same thread.",
          "Here, CPU is reserved per active server, and admission control refuses to start a server on a node that has no capacity left instead of squeezing it in. We measured what the alternative costs: one server on a thread versus three on the same thread. The run is published with the method, the raw samples and the runs that failed review.",
        ],
      },
    ],
    faq: [
      {
        q: "Can I install plugins on a Paper server here?",
        a: "Yes. The panel browses the Modrinth catalogue and installs plugins onto the server directly, and you can upload your own .jar files through the file manager if a plugin is not in the catalogue. Plugins are applied on the next start.",
      },
      {
        q: "Can I switch an existing server to Paper, or from Paper to something else?",
        a: "Yes, from the panel. Switching between Paper, Purpur and Vanilla keeps the same world. Moving to or from a mod loader (Fabric, Forge, NeoForge) is also possible, but mods and plugins are not interchangeable, so expect to redo that side of the setup.",
      },
      {
        q: "Does Paper work with Bedrock players?",
        a: "Not on its own, because Bedrock clients speak a different protocol. Crossplay works by running Geyser and Floodgate as plugins on the Paper server, which is one of the reasons plugin support matters when you pick a core.",
      },
      {
        q: "How much RAM does a Paper server need?",
        a: "For a small survival world or an SMP with a handful of plugins, 2-4 GB is comfortable; a busy plugin-heavy SMP is happier around 8 GB. There is no single right answer for every world, which is why the tick is visible in the panel and why you can resize yourself rather than opening a ticket.",
      },
    ],
  },
];

export function listCorePages(): CorePage[] {
  return CORE_PAGES;
}

export function getCorePage(slug: string): CorePage | null {
  return CORE_PAGES.find(c => c.slug === slug) ?? null;
}
