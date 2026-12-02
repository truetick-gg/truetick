// Pure gate/transform for the modpack dataset. No I/O — the script and tests import these.
const SUPPORTED = new Set(["forge", "neoforge", "fabric"]);
const SUPPORTED_SERVER_SIDE = new Set(["required", "optional"]);
const TWO_YEARS_MS = 2 * 365 * 24 * 3600 * 1000;
// Our page promises the pack auto-installs from its Modrinth manifest. A body where the
// author says the Modrinth build is incomplete, has no server pack, or isn't tested is the
// author telling us that promise is unproven — the metadata checks below can't see it.
const SELF_DISCLAIMED = /(?:unable to|can(?:no|')t) upload server ?packs?|no server ?packs?\b|server ?packs? (?:is|are) not (?:available|provided)|not fully tested|can(?:no|')t be added to modrinth/i;

export function passesGate(p, now) {
  if (!p.icon_url || !p.description) return false;
  if (!p.body || p.body.length < 300) return false;
  if (SELF_DISCLAIMED.test(p.body)) return false;
  if (!(p.loaders || []).some(l => SUPPORTED.has(l))) return false;
  if (!(p.game_versions || []).length) return false;
  if ((p.downloads || 0) < 100_000) return false;
  if (now.getTime() - new Date(p.updated).getTime() > TWO_YEARS_MS) return false;
  // Allowlist, not a denylist: Modrinth's "unknown" must fail alongside "unsupported" —
  // it let client-only packs (e.g. Lunar Client install guides) through a "Server Hosting" page.
  if (!SUPPORTED_SERVER_SIDE.has(p.server_side)) return false;
  return true;
}

// Named HTML entities seen in Modrinth modpack bodies, plus the common accented-Latin set.
// Unknown named entities are left LITERAL on purpose — deleting them silently mangles words
// (e.g. "Pok&eacute;mon" -> "Pokmon" was the bug; leaving an unrecognized "&foo;" as-is is safe).
const NAMED_ENTITIES = {
  amp: "&", lt: "<", gt: ">", quot: "\"", apos: "'", nbsp: " ",
  eacute: "é", egrave: "è", agrave: "à", acirc: "â",
  ecirc: "ê", euml: "ë", icirc: "î", iuml: "ï",
  ocirc: "ô", ucirc: "û", ugrave: "ù",
  ccedil: "ç", ntilde: "ñ",
  rsquo: "’", lsquo: "‘", ldquo: "“", rdquo: "”",
  mdash: "—", ndash: "–", hellip: "…",
  trade: "™", copy: "©", reg: "®", deg: "°", times: "×",
  ouml: "ö", uuml: "ü", auml: "ä", szlig: "ß",
};

// One decode pass: numeric entities (generic, any code point), then the named table.
// Unknown named entities pass through untouched (see NAMED_ENTITIES comment).
function decodeEntitiesOnce(text) {
  return text
    .replace(/&#x([0-9a-fA-F]+);/g, (_, hex) => String.fromCodePoint(parseInt(hex, 16)))
    .replace(/&#(\d+);/g, (_, dec) => String.fromCodePoint(parseInt(dec, 10)))
    .replace(/&([a-zA-Z]+);/g, (whole, name) => {
      const ch = NAMED_ENTITIES[name] ?? NAMED_ENTITIES[name.toLowerCase()];
      return ch !== undefined ? ch : whole;
    });
}

// Modrinth bodies sometimes double-encode ("&amp;eacute;" = "&" + "eacute;" literally).
// A single pass turns that into "&eacute;"; loop until stable (capped) to finish the job.
function decodeEntities(text) {
  let prev = text;
  for (let i = 0; i < 3; i++) {
    const next = decodeEntitiesOnce(prev);
    if (next === prev) return next;
    prev = next;
  }
  return prev;
}

// Drop markdown table lines wholesale (rows and `|---|` separators) — crude prose extraction
// has no business rendering table cells as a run-on sentence.
function stripTables(md) {
  return md
    .split(/\r?\n/)
    .filter(line => !line.trim().startsWith("|"))
    .join("\n");
}

// Pack bodies routinely plug a *different* hosting company (discount codes, "click the banner",
// "official server host" partnerships). We must never print a competitor's ad on our own pages —
// match is deliberately broad/case-insensitive; a false-positive drop of a clean sentence is a
// far smaller sin than printing someone else's promo.
const PROMO_PATTERN =
  // "\s?" not " ?": the domain form ("bisecthosting.com/<code>") has no space and slipped
  // through on the 2026-09-24 refresh. Every host we compare against is listed too.
  /nodecraft|bisec\w*\s?hosting|apex\s?hosting|shockbyte|kinetic\s?hosting|bloom\.host|server\.pro|aternos|exaroton|sparked\s?host|pebble\s?host|godlike\.(?:host|cz)|wise\s?hosting|tick\s?hosting|dathost|hostinger|discount|% off|promo ?code|use (our|the|my) code|click the banner|official (server )?host|partner(ed)? with .{0,40}host|affiliate/i;

// Split on sentence-ending punctuation followed by whitespace (a lookbehind, so a mid-word
// period like the one in "bloom.host" — never followed by whitespace — doesn't fracture the
// sentence and let half of a promo slip past the pattern above).
function dropPromoSentences(text) {
  return text
    .split(/(?<=[.!?])\s+/)
    .filter(sentence => !PROMO_PATTERN.test(sentence))
    .join(" ")
    .trim();
}

// crude markdown -> plaintext: drop tables, images/links syntax, html tags, headers, emphasis
function plaintext(md) {
  // Tag-stripping runs on raw markdown (before entity decode) so an escaped "&lt;div&gt;" in
  // prose can't turn into a fake "<div>" and get eaten here; entity decode runs right after,
  // before the header/emphasis strip below so a numeric entity's "#" (e.g. "&#39;") is resolved
  // to a real character before that step's blanket "#" removal would otherwise mangle it.
  const withoutTags = stripTables(md)
    .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\[([^\]]*)\]\[[^\]]*\]/g, "$1")
    .replace(/<[^>]+>/g, "");
  const normalized = decodeEntities(withoutTags)
    .replace(/^#{1,6}\s*/gm, "")
    // Backslash-escaped punctuation ("1\.20\.1", "vanilla\-plus") back to plain characters —
    // runs before the emphasis strip below so escaped emphasis chars fall through it too.
    .replace(/\\([^\w\s])/g, "$1")
    // Markdown horizontal rules ("---", "___" already caught by the char-class below; bare
    // "-----" is not) collapse to a separating space instead of surviving as a stray dash-run.
    .replace(/-{3,}/g, " ")
    .replace(/[*_`>#~]/g, "")
    .replace(/\s+/g, " ")
    // Tidy dangling separators left behind by stripped tokens: doubled commas ("a, , b"),
    // a stray space before a comma, and an "and" left dangling right before a comma.
    .replace(/,\s*,+/g, ",")
    .replace(/\s+,/g, ",")
    .replace(/\band,(?=\s|$)/gi, "and")
    .trim();
  return dropPromoSentences(normalized);
}

export function latinMajority(text) {
  const latin = (text.match(/[A-Za-z]/g) || []).length;
  const all = (text.match(/\p{L}/gu) || []).length;
  return all === 0 || latin / all >= 0.5;
}

function isLatinMajority(text) {
  return latinMajority(text);
}

// Reject packs with CJK-heavy titles (e.g., "红石生电优化【…】" on an English page).
// CJK range: Han (U+4E00–U+9FFF) + Hiragana (U+3040–U+309F) + Katakana (U+30A0–U+30FF) + Hangul (U+AC00–U+D7AF).
const CJK_PATTERN = /[一-鿿぀-ヿ가-힯]/;

// Split text into sentences on punctuation + whitespace. Treat "。" (CJK full stop),
// ".!?" + space, "——", "—" + space, and newlines as sentence boundaries.
function splitIntoSentences(text) {
  return text
    .replace(/\n+/g, " • ")  // Normalize newlines as sentence breaks
    .split(/(?:[.!?。])\s+|(?:——|—)\s+|(?:\s+•\s+)/)
    .map(s => s.trim())
    .filter(s => s.length > 0);
}

// Extract the first sentence(s) that are latin-majority, join and trim to ≤160 chars.
// If no latin-majority sentence exists, return empty string (pack will be filtered).
function extractLatinSummary(text) {
  const sentences = splitIntoSentences(text);
  const latinSentences = sentences.filter(isLatinMajority);

  if (latinSentences.length === 0) return "";

  let result = "";
  for (const sent of latinSentences) {
    const candidate = result ? result + " " + sent : sent;
    if (candidate.length <= 160) {
      result = candidate;
    } else {
      // Candidate exceeds limit; if we already have something, return it; else truncate this sentence.
      if (result) break;
      result = sent.length > 160 ? sent.slice(0, 160).trim() : sent;
      break;
    }
  }

  return result.trim();
}

export function toPackMeta(p) {
  let excerpt = plaintext(p.body || "");
  if (excerpt.length > 900) {
    excerpt = excerpt.slice(0, 900);
    excerpt = excerpt.slice(0, excerpt.lastIndexOf(" ")) + "…";
  }

  // Detect non-Latin-majority text and fall back to English summary for SEO.
  // If the description is also non-Latin, use empty string (no non-English content on EN pages).
  if (!isLatinMajority(excerpt)) {
    excerpt = isLatinMajority(p.description) ? p.description : "";
  }

  // Normalize whitespace in summary and extract Latin-majority meta summary.
  const normalizedSummary = (p.description || "").replace(/\s+/g, " ").trim();
  const metaSummary = extractLatinSummary(normalizedSummary);

  return {
    slug: p.slug, title: p.title, summary: normalizedSummary, bodyExcerpt: excerpt,
    metaSummary,
    iconUrl: p.icon_url, loaders: p.loaders, gameVersions: (p.game_versions || []).slice(-8),
    downloads: p.downloads, followers: p.followers ?? 0, updated: p.updated,
    categories: p.categories || [], modrinthUrl: `https://modrinth.com/modpack/${p.slug}`,
  };
}

export function buildDataset(projects, now) {
  const packs = projects
    .filter(p => passesGate(p, now))
    .sort((a, b) => b.downloads - a.downloads)
    .map(toPackMeta)
    .filter(p => latinMajority(p.bodyExcerpt) && p.bodyExcerpt.trim().length >= 80)
    // Honest EN-only pages: a CJK-fronted title or summary has no business on an English SEO
    // page even if the (separately gated) body excerpt happens to read Latin-majority.
    .filter(p => latinMajority(p.title) && latinMajority(p.summary))
    // Gate out CJK-titled packs entirely (e.g., "红石生电优化【…】").
    .filter(p => !CJK_PATTERN.test(p.title))
    // Reject packs with no extractable Latin meta summary (honesty: no fallback, just empty).
    .filter(p => p.metaSummary.length > 0)
    .slice(0, 30);
  return { fetchedAt: now.toISOString(), packs };
}

// Slugs that once had a page and no longer do. The page route 308s them to /modpacks
// instead of 404ing an indexed URL. Accumulates across refreshes; a slug that comes
// back into the dataset leaves the list.
export function retiredSlugs(prev, packs) {
  const live = new Set(packs.map(p => p.slug));
  const out = new Set(prev.retired || []);
  for (const p of prev.packs || []) out.add(p.slug);
  return [...out].filter(s => !live.has(s)).sort();
}
