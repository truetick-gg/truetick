// Copy rules shared by the tests that read words we publish: the rendered
// marketing pages and the markdown under content/ (landing-honesty.test.tsx),
// and docs.truetick.gg (dev-docs-honesty.test.ts). One list, so a form caught
// on one surface is caught on all of them. The play-time claim below was first
// removed from the four pages the landing guard rendered, and it survived on
// the cost page and its FAQ, /about, /modpacks and every pack page, nine
// /compare pages, a blog heading, the install manifest and the developer
// docs, because nothing read those.
//
// A helper, not a test: vitest collects only *.test.* files.

export type CopyRule = { re: RegExp; why: string };

// Billing follows awake time, never play time. internal/billing/meter.go
// charges every running metered server on each 60 s tick, and counts every
// running free server against its grant, without looking at the player count.
// An empty server stays running for its idle timeout (the platform default, or
// 0-1440 min set per server) before it sleeps. So an evening's bill is the
// evening plus that wait, and copy that ties the bill to play errs in the
// direction that flatters us.
const AWAKE =
  "billing is awake time: the meter charges every running server each tick, players or not, including the idle wait after the last player leaves (internal/billing/meter.go)";

// The negated claim needs its own reason: what it gets wrong is WHICH empty
// time is free. An empty server is billed until its idle timeout puts it to
// sleep, and so is a start from the panel that nobody joins.
const NOBODY =
  "only time ASLEEP is unbilled — an empty server is billed until its idle timeout puts it to sleep, and so is a start nobody joins (internal/billing/meter.go bills every running server each tick)";

export const AWAKE_BILLING: CopyRule[] = [
  // "the hours you actually play", "time players play", "hours they play"
  { re: /\b(?:hours?|time)\s+(?:that\s+)?(?:players|people|you|they)\s+(?:actually\s+)?play(?:s|ed)?\b/i, why: AWAKE },
  // "by the hour you're actually playing"
  { re: /\bhours?\s+(?:you|they|players|people)(?:'re|\s+are)\s+(?:actually\s+)?playing\b/i, why: AWAKE },
  // "the hours it's actually played", "40 played hours", "played GB-hour"
  { re: /\bhours?\s+(?:it'?s\s+|it\s+is\s+)?(?:actually\s+)?played\b|\bplayed[\s-]+(?:GB[\s-]+)?hours?\b/i, why: AWAKE },
  // "pay-per-play", "pay per played hour"
  { re: /\bpay[\s-]+per[\s-]+play(?:ed)?\b/i, why: AWAKE },
  // "only pays while people are actually playing", "spend while people play".
  // Any "pay … while players/people" counts, whatever follows: people leaving
  // does not stop the meter, the server falling asleep does.
  { re: /\b(?:pays?|spends?|bills?|billed|charged)\b[^.]{0,20}\bwhile\s+(?:(?:players|people|someone|somebody|anyone)\b|you(?:'re|\s+are)?\s+(?:actually\s+)?play)/i, why: AWAKE },
  // "how much you actually play", offered as the input to a price
  { re: /\bhow\s+much\s+(?:you|they|players|people)\s+(?:actually\s+)?play\b/i, why: AWAKE },
  // "bills for what you actually play"
  { re: /\b(?:bills?|billed|charges?|charged|pays?)\s+(?:only\s+)?for\s+what\s+(?:you|they)\s+(?:actually\s+)?play/i, why: AWAKE },
  // "idle time is free", "Idle = free", "idle-free": only SLEEP is free. Also
  // with a term in between — `truetick init --create` printed "idle =
  // scale-to-zero = free" (delta review F7).
  { re: /\bidle\s+time\s+(?:is\s+)?free\b|\bidle\s+is\s+free\b|\bidle\s*[=-]\s*free\b|\bidle\s*=[^.]{0,40}?=\s*free\b/i,
    why: "an idle server is billed until it falls asleep (the idle timeout) — only sleep is free" },
  // The same claim, negated. "the hours nobody plays are hours you aren't
  // billed for" and "a week nobody plays costs nothing" sat on /pricing and in
  // its FAQ after every positive form was gone; "we don't charge for the hours
  // nobody's playing" sat on four /compare pages. A stretch of time defined by
  // nobody playing is what these rules refuse, in any wording of "nobody's".
  { re: /\b(?:hours?|time|minutes?|days?|weeks?|weekends?|nights?|evenings?|months?)\s+(?:that\s+|when\s+)?(?:nobody|no[\s-]?one)(?:['’]s|\s+is|\s+was|\s+are)?\s+(?:plays?|played|playing|on(?:line)?|around|connected|logged\s+in|logs?\s+in|joins?|there)\b/i,
    why: NOBODY },
  // "sleeps the server to $0 when nobody's on", "free while no one is playing":
  // a price of nothing pinned to nobody being on, rather than to sleep
  { re: /(?:\$0|\b(?:free|nothing|no\s+charge|not\s+(?:billed|charged)|(?:is|are)n['’]t\s+(?:billed|charged)))(?:\s+cost)?\s+(?:when|while|whenever|once|if)\s+(?:nobody|no[\s-]?one)(?:['’]s|\s+is|\s+was)?\s+(?:plays?|playing|on(?:line)?|around|connected|there)\b/i,
    why: NOBODY },
  // "you pay for runtime, not for a box sitting idle" (docs.truetick.gg): idle
  // IS runtime until the idle timeout ends it
  { re: /(?:\bnot|n['’]t)\s+(?:pay(?:ing)?\s+|billed\s+|charged\s+|charging\s+)?for\s+(?:an?\s+|the\s+)?(?:\w+\s+){0,2}?(?:sitting\s+|being\s+)?idle\b/i,
    why: "an idle server is billed until it falls asleep (the idle timeout) — only sleep is free" },
  // A "Pay for idle time?" row answered "no" or "only on the flat plan": the
  // metered plan pays for the idle wait too, until the idle timeout puts the
  // server to sleep. Four /compare tables answered "Only on the flat plan; the
  // metered plan bills $0 while the server is asleep". (question | them | us)
  { re: /\bpay\s+for\s+idle\s+time\?\s*\|[^|]*\|\s*(?:no\b|only\s+(?:on|if|with)\b)/i, why: NOBODY },
  // "Idle days on a flat server are skipped" (docs.truetick.gg): a flat day is
  // billed whenever the server ran that UTC day, players or not
  // (internal/billing/flat.go); only a day it stays stopped is unbilled.
  { re: /\bidle\s+days?\b[^.]{0,60}\b(?:skipped|free|not\s+(?:billed|charged))\b/i,
    why: "a flat server is billed for every UTC day it runs, players or not (internal/billing/flat.go) — only a day it stays stopped is unbilled" },
  // "pay-for-play", the form the /compare verdicts were planned with
  // (docs/superpowers/plans/2026-07-18-compare-4-competitors.md)
  { re: /\bpay[\s-]+for[\s-]+play(?:ed|ing)?\b/i, why: AWAKE },
  // "~5 h/day of play", "hours of play": the create form's metered estimate
  // assumed hours of play, while the meter bills hours awake (final review
  // copy:F7)
  { re: /\b(?:h|hrs?|hours?)(?:\s*\/\s*day|\s+(?:a|per)\s+day)?\s+of\s+play(?:ing|time)?\b/i, why: AWAKE },
];

// Flat is billed per UTC day it runs, not per month. internal/billing/flat.go
// sweeps running servers hourly and charges each at most one daily price per
// UTC day (DailyMicros = ramMB × rate / (1024 × 30)); a day it stays stopped
// isn't charged, a 31-day month of running is 31/30 of the monthly figure, and
// a mid-day RAM increase posts its own prorated charge (internal/api/resize.go),
// which is why lib/plan.ts never says "once". The panel said so after B17;
// the FAQ, /pricing, /minecraft-server-cost, a guide and a help article still
// sold flat as a fixed monthly price (final review copy:F8). Each rule needs
// "flat" earlier in the same sentence (a decimal point like "$3.00" doesn't
// end it), so a competitor's own "fixed monthly price", quoted on a /compare
// page, stays out of reach.
const PER_DAY =
  "flat is billed per UTC day it runs, players or not, and a day it stays stopped isn't charged (internal/billing/flat.go) — it is not a fixed monthly price";
const FLAT_BEFORE = String.raw`\bflat\b(?:[^.|]|\.\d){0,80}?`;

export const FLAT_DAILY: CopyRule[] = [
  // "flat is a fixed $3 per GB of RAM per month", "flat charges a fixed
  // monthly rate", "flat is what a fixed 24/7 plan … costs"
  { re: new RegExp(FLAT_BEFORE + String.raw`\bfixed\s+(?:monthly\b|24\/7\b|\$?\d[\d.,]*\s+(?:[\w-]+\s+){0,6}?(?:per|a)\s+month\b)`, "i"), why: PER_DAY },
  // "On flat, you pay $3.00 per GB of RAM per month whether or not anyone plays"
  { re: new RegExp(FLAT_BEFORE + String.raw`\bper\s+month\s+whether\b`, "i"), why: PER_DAY },
  // "Flat charges … per month and keeps the server up permanently"
  { re: new RegExp(FLAT_BEFORE + String.raw`\bup\s+permanently\b`, "i"), why: PER_DAY },
  // "flat billing runs once a day", "billed once per calendar day (UTC)"
  { re: new RegExp(FLAT_BEFORE + String.raw`\bonce\s+(?:a|per|each)\s+(?:(?:UTC|calendar)\s+){0,2}day\b`, "i"),
    why: "flat's daily price is charged at most once per UTC day it runs, but a mid-day RAM increase posts its own prorated charge (internal/api/resize.go) — say 'per UTC day it runs', never 'once'" },
];
