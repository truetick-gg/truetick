package diagnose

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"time"

	"mchost/internal/serverstats"
)

// MobCap is one spawn category's current population against its cap, parsed
// from `paper mobcaps <world>`. Paper always prints the same fixed set of
// categories (monster, creature, ambient, ...) when the command answers at
// all — the list never grows or shrinks with population — which is what
// makes an empty MobCaps slice an unambiguous "the command did not answer,"
// never a genuine "zero of every category."
type MobCap struct {
	Category string
	Current  int
	Cap      int
}

// EntityCount is one entity type's ticking population, from one line of
// `paper entity list * <world>`'s per-type histogram (measured shape:
// "N (M) : minecraft:type" — count, chunk count, type id;
// docs/reports/2026-08-30-rcon-multipacket-measurement.md). Only the count
// and type are kept; the chunk count is not part of this diagnosis.
type EntityCount struct {
	Type  string
	Count int
}

// Content is the per-core-family "what's ticking" block: filled from
// Paper's own census commands. TopEntities and MobCaps are the ground truth
// — TickingEntities is derived from TopEntities' full parse (see Measure),
// not an independent reading, so it cannot disagree with the list it
// summarizes.
//
// There is deliberately no LoadedChunks field here. None of the commands
// measured in docs/reports/2026-08-30-rcon-multipacket-measurement.md
// (mobcaps, entity list, tps, mspt) reports a chunk count, and no other
// command was added in this task's scope. A zero-value int field with no
// writer is exactly the fabricated-zero shape rule 5 forbids — review
// caught this (R17) when the struct still carried one commented "always
// 0, don't read it as real" — and a nonexistent field cannot lie the way a
// silently-0 one can. Add it back only alongside a real measured source.
type Content struct {
	Block
	// TickingEntities is the sum of every entity type `paper entity list`
	// returned, not just the truncated TopEntities kept for display. It is
	// meaningful ONLY together with a non-empty TopEntities: both are 0/nil
	// together whenever the entity-list command did not answer (or its
	// answer was rejected as truncation-risky — see truncationRiskBytes),
	// and there is no separate liveness bit for this pair — TopEntities
	// being empty IS the "not measured" signal for TickingEntities too.
	// TestContentTickingEntitiesTracksTopEntities locks this pairing so it
	// is not just a comment.
	TickingEntities int
	MobCaps         []MobCap
	TopEntities     []EntityCount
}

// topEntitiesLimit bounds how many entity types Content keeps for display.
// TickingEntities is unaffected — it sums every type Exec returned, not just
// the kept top N.
const topEntitiesLimit = 10

// truncationRiskBytes gates a raw RCON response body against the classic
// Source-RCON single-packet body limit of 4096 bytes (internal/rcon/rcon.go
// itself only rejects size > 65536, which is this project's own sanity
// bound, not the protocol's real fragmentation point — Minecraft/Paper
// split a response into multiple RCON packets around 4096).
//
// docs/reports/2026-08-30-rcon-multipacket-measurement.md measured every
// content-census command well under that: 420-430B for `paper mobcaps
// <world>` and 787B for `paper entity list * <world>` on willowsmp's live
// 2871-entity, 30-distinct-type world (at only 3 of 70 players — the report
// argues, structurally, that both commands are bounded by a fixed
// category/type count rather than by population, and estimates a doubled
// diversity at ~1500-1600B even at the report's own worst case).
//
// 4000 leaves a wide margin below the 4096 boundary — more than double the
// report's own worst-case estimate, and 5x its highest actual reading — so
// this only trips on a response that has grown far past anything ever
// observed, exactly the situation where trusting rcon.Conn.Exec's
// single-frame read (internal/rcon/rcon.go:47-53) would silently hand back
// a truncated-but-well-formed-looking prefix instead of the whole answer.
const truncationRiskBytes = 4000

var (
	mobCapRe = regexp.MustCompile(`([A-Za-z_]+):\s*(\d+)\s*/\s*(\d+)`)
	entityRe = regexp.MustCompile(`(\d+)\s*\(\d+\)\s*:\s*([A-Za-z0-9_:./-]+)`)

	// sectionCodeRe matches one Minecraft legacy formatting code: a section
	// sign (U+00A7) followed by exactly one character. The extended hex
	// color form (`§x` followed by six `§h` pairs) is not a special case —
	// it strips as seven ordinary "§+one char" pairs in sequence (§x, §7,
	// §3, ...), which this single pattern already covers.
	sectionCodeRe = regexp.MustCompile("§.")
)

// stripSectionCodes removes every Minecraft §-formatting code from a raw
// RCON response before it is matched against mobCapRe/entityRe.
//
// Paper colors every category name and both numbers in `paper mobcaps
// <world>` (live capture, 2026-08-30,
// .superpowers/sdd/2026-08-30-lag-diagnostics-slice-1/task-7-regex-validation.md):
// `§c  monster§7: §r218§7/§r160`. mobCapRe requires "word" immediately
// before ":" and a digit immediately after it (through \s*) — both
// adjacencies the real wire never actually has, because a §-code sits in
// each one. Without this, parseMobCaps returns zero categories on every
// real Paper server, silently: execCensus sees a normal-sized, error-free
// response, so the failure never surfaces as an error — it just reads as
// "the owner's world has no ticking mobs," forever (confirmed live; see the
// report and TestContentParsesMobCapsLiveCapture, which was red before this
// function existed).
//
// Applied to BOTH parseMobCaps and parseEntityList, even though the same
// live capture shows `paper entity list * <world>` carrying no §-codes at
// all on this core/version. That absence is a property of today's
// measurement, not a guarantee — the day Paper starts coloring entity-list
// output too, an asymmetric strip would silently reintroduce exactly this
// bug in the other parser, and it would surface the same way: a clean
// empty state, not an error.
func stripSectionCodes(raw string) string {
	return sectionCodeRe.ReplaceAllString(raw, "")
}

// ContentProbe measures Content for one server over its RCON connection.
type ContentProbe struct {
	now func() time.Time
}

// NewContentProbe builds a probe using now as the clock stamped on a
// successful measurement.
func NewContentProbe(now func() time.Time) *ContentProbe {
	return &ContentProbe{now: now}
}

// Measure runs Paper's census commands and parses whatever answers.
// coreType gates whether the commands exist at all (serverstats.PaperFamily
// — reused rather than re-derived, so this package does not become a third
// copy of the core table that can drift from the other two silently).
// version is carried for parity with the rest of this package's probes and
// future per-version gating; the census commands themselves are not known
// to be version-gated, so it is unused today.
//
// levelName is the world the commands need explicitly: Paper's
// `mobcaps`/`entity list` refuse to guess a world at all (see the
// 2026-08-30 RCON report's "Отступление от буквальной формы команд" — the
// literal brief commands are themselves a Paper usage-error). An empty
// levelName is treated the same as a core that cannot answer at all:
// Absent, naming the reason, never a guessed "world" — this project has
// already lost a customer's data once to exactly that hardcoded guess (see
// world-import-inert-level-name).
func (c *ContentProbe) Measure(conn serverstats.RCONConn, coreType, version, levelName string) Content {
	if !serverstats.PaperFamily(coreType) {
		return Content{Block: Block{Absent: fmt.Sprintf("core %s has no Paper census commands", coreType)}}
	}
	if levelName == "" {
		return Content{Block: Block{Absent: "no level-name known for this server — refusing to guess a world"}}
	}

	var content Content
	var gotAny bool
	var lastErr error

	if raw, err := execCensus(conn, "paper mobcaps "+levelName); err != nil {
		lastErr = err
	} else if caps := parseMobCaps(raw); len(caps) > 0 {
		content.MobCaps = caps
		gotAny = true
	}

	if raw, err := execCensus(conn, "paper entity list * "+levelName); err != nil {
		lastErr = err
	} else if entities := parseEntityList(raw); len(entities) > 0 {
		for _, e := range entities {
			content.TickingEntities += e.Count
		}
		if len(entities) > topEntitiesLimit {
			entities = entities[:topEntitiesLimit]
		}
		content.TopEntities = entities
		gotAny = true
	}

	if !gotAny {
		reason := "paper census commands returned nothing usable"
		if lastErr != nil {
			reason = lastErr.Error()
		}
		return Content{Block: Block{Absent: reason}}
	}

	content.MeasuredAt = c.now()
	return content
}

// execCensus runs one census command through serverstats.RCONConn.Exec —
// the same single-frame Conn.Exec the collector's own tick-stat polling
// uses (internal/rcon/rcon.go's Exec does exactly one read()). It adds one
// guard Exec alone does not have: a response landing close to the RCON
// frame boundary is refused rather than trusted, since a single-read client
// cannot tell "the whole answer" from "the first frame of a longer one" —
// see truncationRiskBytes.
func execCensus(conn serverstats.RCONConn, cmd string) (string, error) {
	raw, err := conn.Exec(cmd)
	if err != nil {
		return "", fmt.Errorf("exec %q: %w", cmd, err)
	}
	if len(raw) >= truncationRiskBytes {
		return "", fmt.Errorf("exec %q: response %d bytes — within the single-packet truncation-risk margin (docs/reports/2026-08-30-rcon-multipacket-measurement.md)", cmd, len(raw))
	}
	return raw, nil
}

// parseMobCaps extracts every "category: current/cap" pair from a `paper
// mobcaps <world>` response. Any token that does not match this shape
// (Paper is known to print at least one non-numeric row, "misc: n/a") is
// simply skipped — we report only the pairs we can attach a real number to,
// never a guessed cap. raw is stripped of §-formatting codes first — see
// stripSectionCodes; without it, the real Paper wire format never matches
// at all (measured, not guessed — task-7-regex-validation.md).
func parseMobCaps(raw string) []MobCap {
	raw = stripSectionCodes(raw)
	matches := mobCapRe.FindAllStringSubmatch(raw, -1)
	caps := make([]MobCap, 0, len(matches))
	for _, m := range matches {
		current, err1 := strconv.Atoi(m[2])
		cap_, err2 := strconv.Atoi(m[3])
		if err1 != nil || err2 != nil {
			continue
		}
		caps = append(caps, MobCap{Category: m[1], Current: current, Cap: cap_})
	}
	return caps
}

// parseEntityList extracts every "count (chunks) : type" entry from a
// `paper entity list * <world>` response and sorts it by count, descending
// — the caller keeps only the top N, but sums every entry first (see
// Measure) so the total is not truncated along with the display list. raw
// is stripped of §-formatting codes first, same as parseMobCaps — this
// core/version's entity list happens to carry none (measured), but nothing
// guarantees the next one won't, and an asymmetric strip would be a silent
// trap for that day (see stripSectionCodes).
func parseEntityList(raw string) []EntityCount {
	raw = stripSectionCodes(raw)
	matches := entityRe.FindAllStringSubmatch(raw, -1)
	entities := make([]EntityCount, 0, len(matches))
	for _, m := range matches {
		count, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		entities = append(entities, EntityCount{Type: m[2], Count: count})
	}
	sort.SliceStable(entities, func(i, j int) bool { return entities[i].Count > entities[j].Count })
	return entities
}
