// Shared FAQ copy — single source for the landing <Faq/> accordion AND the
// FAQPage JSON-LD (lib/jsonld). Keeping them on one list means the rendered Q&A
// and the structured data can never drift apart.
import { RATE_PER_GB_HR, FLAT_PER_GB_MO, FREE_GRANT_HOURS, FREE_PLAN_ENDED, FREE_RAM_GB, IDLE_SLEEP_MINUTES } from "./pricing";
import { PAY_METHODS_SHORT } from "./payment-methods";
import { FREE_REAP_RULE } from "./free-reap";

export type FaqItem = { q: string; a: string };

// The hours/day where a metered bill crosses over to cost the same as flat,
// for any RAM size (ramGB cancels out of metered >= flat — see computeBill in
// lib/pricing.ts). Derived from the same rate constants the calculator uses,
// so the FAQ answer below can never state a number the math doesn't back.
const METERED_CROSSOVER_HOURS_PER_DAY = FLAT_PER_GB_MO / (30 * RATE_PER_GB_HR);

// Flat's price for one UTC day, per GB: internal/billing/proration.go
// DailyMicros charges ramMB × the monthly rate / (1024 × 30) for each UTC day a
// flat server runs, and nothing for a day it stays stopped. A month is never
// charged as a unit.
const FLAT_PER_GB_DAY = FLAT_PER_GB_MO / 30;

export const DEFAULT_FAQ: FaqItem[] = [
  {
    q: "What is scale-to-zero and how does it save money?",
    // No wake time: the "~12s" once here was a dev-stand figure; production
    // doesn't measure wake time yet (test/landing-honesty.test.tsx). And no
    // "CPU core": what a running server holds is its tier's CPU share. Scoped
    // to the plans that sleep: flat is exempt from idle hibernation
    // (internal/idle/monitor.go) and is billed per UTC day it runs.
    a: `When nobody has been online for ${IDLE_SLEEP_MINUTES} minutes (the default; you can set your own per server), ${FREE_PLAN_ENDED ? "a metered server" : "a metered or free server"} goes to sleep instead of holding its CPU share all day. The next player who connects wakes it. How long that takes depends on the core, the mods and the world. On metered you pay for the GB-hours the server is awake and nothing for the hours it sleeps. A flat server doesn't sleep on its own and is billed for each UTC day it runs.`,
  },
  {
    q: "Why are you pricier per hour than free hosts like Aternos?",
    // No claim about how free hosts pack their nodes, not even by contrast:
    // nothing we have opened sources it. The answer stays on what we do and
    // what the customer can check.
    a: "Because a running server here holds CPU reserved for its plan, and we don't sell that CPU to anyone else. Reserving CPU for every running server limits how many fit on a node, and that is what the hourly price pays for. On cores that report tick data, the live TPS in your panel lets you check it.",
  },
  {
    q: "How do I know you aren't overselling my CPU?",
    a: "Open your server in the panel. It shows live TPS and MSPT and a 24-hour history, so you can check last night's peak as well as right now. On Paper, Purpur, Vanilla and Fabric from Minecraft 1.20.3 we count TPS off the world's own tick counter, so it is the rate your world really ran at. Paper and Purpur below 1.20.3, and Forge and NeoForge, report their own rate, and we show it as reported. Vanilla and Fabric below 1.20.3 have no tick command, so there is nothing to show. If we put too many servers on a core, these numbers would drop where you can see them.",
  },
  {
    q: "Can I migrate my existing world and plugins?",
    // 512 MB is the control plane's import cap (mirrored in
    // components/ImportWorld.tsx MAX_BYTES). No "takes a few minutes": nobody
    // has measured it.
    a: "Yes. Pack your world, plugins and configs into a .zip or .tar.gz of up to 512 MB and use Import world under the server's Settings → Version & world. The archive replaces the server's files, configs included. For anything bigger, upload the files over SFTP (Settings → SFTP access). You can also ask us in Discord to move it for you. If you leave later, download a backup and take your files with you.",
  },
  {
    q: "Who answers support, and how fast?",
    // Moved from the landing's ObjectionsRow (compression, 2026-11-09). No SLA:
    // there is none, and /contact records the founder's decision to state no
    // response time.
    a: "The people who build the platform, in Discord or at support@truetick.gg. We don't promise a reply time because we haven't measured one.",
  },
  {
    q: "Do you support mods and modpacks?",
    a: "Yes. Paper and Purpur plugins and Fabric, Forge and NeoForge modpacks install in one click from Modrinth. Bedrock crossplay is one click on the flat plan, on its own Bedrock port. It isn't on metered yet, because a Bedrock join can't wake a sleeping server.",
  },
  {
    q: "How does payment work?",
    // Per plan: GB-hours are metered's alone — flat is billed per UTC day it
    // runs (billing/flat.go) and free never draws on the wallet.
    a: `You top up a wallet by ${PAY_METHODS_SHORT} through Paddle, our merchant of record, and your paid servers draw that balance down: metered per active GB-hour, flat per UTC day it runs. There is no subscription. When the balance runs low, you top up again.`,
  },
];

// FAQ for the /free landing (free-tier public funnel spec §5, honesty-locked
// — same source-of-truth pattern as DEFAULT_FAQ: the visible <Faq/> accordion
// and the FAQPage JSON-LD both render from this one list, so they can't drift.
export const FREE_FAQ: FaqItem[] = [
  {
    q: "Is it actually free, or a trial?",
    a: "Actually free, every month — the free-hour grant resets on the 1st, no card required to start. It's a limited pilot, so the number of free servers per region is capped and shown live on this page.",
  },
  {
    q: "What happens when the free pool is full?",
    a: "You join the waitlist with one tap and we'll email you when a free server opens up. First come, first served — the number on this page is real, not a placeholder.",
  },
  {
    q: "What happens when my free hours run out?",
    // No promise that the server waits for you: the reaper (lib/free-reap.ts)
    // removes a free server nobody wakes for 30 days, counted from its last
    // start — and a server whose hours ran out can't be started before the
    // 1st, so that sleep counts toward them.
    a: `Your server sleeps until the 1st, when the hours reset — it isn't throttled in the meantime. One rule to know: ${FREE_REAP_RULE}. The days count from its last start, so a sleep until the 1st counts toward them. Upgrade to metered or flat anytime to keep playing on the same world.`,
  },
  {
    q: "Can I run mods on the free tier?",
    a: "Mods (Forge/Fabric) need at least 4 GB of RAM, which is a paid plan. The free tier is fixed at 2 GB, running Paper, Purpur, or Vanilla with plugins.",
  },
  {
    q: "Why so few free servers?",
    a: "Because the CPU behind them is real and never oversold. Free servers sleep when empty and wake on join, so they spend most of the month asleep. That is why the pool of free servers can be larger than the number awake at any one time. If every wake slot is busy when you join, you'll see \"Free pool is busy right now. Try again in a bit.\" There is no queue.",
  },
];

// FAQ for /minecraft-server-cost (SEO A3 #2) — same source-of-truth pattern
// as DEFAULT_FAQ/FREE_FAQ: the visible <Faq/> accordion and the FAQPage
// JSON-LD both render from this one list. Numbers are pulled from
// lib/pricing.ts constants (rule 6: every number traces to code), not typed
// in by hand.
const COST_FAQ_ALL: FaqItem[] = [
  {
    q: "How much does a Minecraft server cost per month?",
    // Awake time, not play time: the wait after the last player leaves is
    // billed like any other running minute (billing/meter.go). Flat is billed
    // per UTC day it runs (billing/flat.go), not as one monthly amount — so
    // awake hours are metered's alone, and every plan's price follows the RAM
    // (this answer once opened "It depends on how many hours a day your server
    // is awake, not which tier you pick"; delta review F9).
    a: `It depends on the plan and the RAM you pick. On metered, the bill follows how many hours a day your server is awake: $${RATE_PER_GB_HR} per active GB-hour. The wait after the last player leaves, before the server sleeps, counts as awake time, and a sleeping server costs nothing. On flat, it's $${FLAT_PER_GB_MO} per GB of RAM a month, charged as $${FLAT_PER_GB_DAY.toFixed(2)} per GB for each UTC day it runs, whether anyone's online or not. A day it stays stopped isn't charged. Set your RAM and daily hours in the calculator above to see your own number.`,
  },
  {
    q: "Is metered cheaper than a flat plan?",
    a: `Only up to a point. Metered bills every active GB-hour, so it wins when your server sleeps for long stretches of the day. Past roughly ${METERED_CROSSOVER_HOURS_PER_DAY.toFixed(1)} hours a day awake you've paid for a full month anyway, and flat becomes the cheaper choice. The crossover is the same for any RAM size. The 24/7 scenario above is past the crossover.`,
  },
  {
    q: "How much RAM do I need?",
    a: "For vanilla or Paper with plugins, 2-4 GB comfortably runs a small survival world or SMP with friends; step up toward 8 GB for a busier plugin-heavy SMP. Modded servers (Forge/Fabric) start at 4 GB, and heavy kitchen-sink packs usually run best at 8-16 GB. No single number fits every world, so start where your budget fits and watch the tick. TPS and MSPT are live in the dashboard on Forge and NeoForge packs, and on Fabric packs from Minecraft 1.20.3. On Fabric we count the world's own tick counter, so you see the rate it really ran at; older Fabric packs have no tick command at all, and the panel says so. You can resize later from the panel (self-serve up to 16 GB; 24/32 GB on request).",
  },
  {
    q: "Is there a free option?",
    a: `Yes: ${FREE_GRANT_HOURS} active hours a month on a ${FREE_RAM_GB} GB server, no card required. It has limits: free servers are limited per region (live availability shown on /free), and mods need at least 4 GB, which isn't available on the free tier.`,
  },
];

// The free plan ended (lib/pricing FREE_PLAN_ENDED, 2026-11-05): its answer
// leaves the page and the page's FAQPage JSON-LD together.
export const COST_FAQ: FaqItem[] = COST_FAQ_ALL.filter((f) => !(FREE_PLAN_ENDED && f.q === "Is there a free option?"));

// PRICING_FAQ — /pricing measured 378 words with no FAQPage (2026-08-12), thin
// for the page that has to answer "what will this actually cost me".
// Deliberately does NOT repeat COST_FAQ: that page answers "how much", this one
// answers "how the billing behaves". Same single-source rule — the visible
// accordion and the FAQPage JSON-LD both read this list, so they cannot drift.
//
// Honesty notes on specific answers below:
//   - the meter ticks every 60s and charges exactly one interval per tick
//     (internal/billing meterInterval); never describe this as per-second.
//   - "setup isn't metered" matches the pre-install/setup-mode behaviour the
//     modpack pages already state.
//   - no uptime, SLA or response-time claim anywhere in this list.
export const PRICING_FAQ: FaqItem[] = [
  {
    q: "What exactly am I charged for?",
    a: `On metered, the hours your server is awake, measured in GB-hours: RAM size × time awake × $${RATE_PER_GB_HR}. The meter ticks once a minute and charges exactly one interval per tick. A sleeping server accrues nothing, so a week asleep costs nothing. On flat, you pay $${FLAT_PER_GB_MO.toFixed(2)} per GB of RAM a month, charged as $${FLAT_PER_GB_DAY.toFixed(2)} per GB for each UTC day it runs, whether or not anyone plays. A day it stays stopped isn't charged.`,
  },
  {
    q: "When does a server sleep, and what wakes it?",
    // Asleep is what isn't billed — not "nobody playing": the meter bills the
    // idle wait before the server sleeps like any other running minute
    // (billing/meter.go), and a start nobody joins runs that same wait.
    a: `A metered server shuts down on its own once nobody has been on it for its idle timeout, which is ${IDLE_SLEEP_MINUTES} minutes by default and can be set per server. It starts again when a player connects, so nobody has to press anything first. You aren't billed for the hours it sleeps, but the idle wait before it sleeps is billed like any other awake minute. You can switch wake-on-join off if you'd rather control starts yourself.`,
  },
  {
    q: "Which is cheaper for me, metered or flat?",
    a: `It depends on how many hours a day the server is awake. The crossover is about ${METERED_CROSSOVER_HOURS_PER_DAY.toFixed(1)} hours a day, whatever RAM you pick. Below that, metered is cheaper. Above it you have paid for a full month anyway, and flat is cheaper. The calculator prices your own hours.`,
  },
  {
    q: "Do I pay while the server is installing or restoring?",
    a: "No. The first boot, installing a modpack from its manifest and restoring a backup run in setup mode, which isn't metered. Billing starts when the server is up.",
  },
  {
    q: "Can I switch between metered and flat, or change RAM later?",
    a: "Yes, from the panel, without a support ticket. Resizing RAM is self-serve up to 16 GB (24 and 32 GB are granted on request), and a server can move between metered and flat billing. There's no contract and no minimum term.",
  },
  {
    q: "What happens if my balance runs out?",
    // Mirrors the code, not a policy wish: wallet debits have no floor
    // (query.sql DebitWallet), the meter and the flat biller stop a server
    // once a charge leaves the balance at or below zero (billing/meter.go,
    // billing/flat.go), and no wake path runs an unfunded server
    // (lifecycle ErrInsufficientBalance). Auto top-up only queues an email
    // with a checkout link (billing/autotopup.go EmailLinkExecutor).
    // "Normally", not "at most": if the stop's Hibernate call fails, the
    // server keeps running and the next meter tick charges again, and
    // flat.go ignores its Hibernate error (the hourly sweep retries), so a
    // flat server still up at the next UTC day is charged that day too.
    a: "TrueTick is prepaid: you top up a wallet and servers draw it down, so no invoice arrives after the fact. The last charge can take the balance below zero, normally by one billing step per running server: a minute of metered time or a day of flat. The server then stops and won't start again until a top-up brings the balance back above zero. Auto top-up emails you a prefilled checkout link when the balance drops below a threshold you pick; it never charges your card on its own. Unspent credit is refundable; the refund policy explains how.",
  },
  {
    q: "Are there setup fees, egress charges or paid add-ons?",
    // Flat is charged per UTC day it runs, never a month as a unit (FLAT_PER_GB_DAY).
    a: `No. On metered the price is RAM × time awake; on flat it's RAM × each UTC day the server runs, at $${FLAT_PER_GB_DAY.toFixed(2)} per GB a day (the $${FLAT_PER_GB_MO.toFixed(2)} monthly rate ÷ 30). Backups, the file manager, the web console, tick metrics, subdomains and the API are included at no extra cost. RAM above 16 GB isn't self-serve, but it costs the same per GB.`,
  },
];
