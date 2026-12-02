package serverstats

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	colorRe = regexp.MustCompile("§.")              // §x color codes
	numRe   = regexp.MustCompile(`\d+\.?\d*`)       // first number
	listRe  = regexp.MustCompile(`There are (\d+)`) // player count
	// Forge `tps` summary line. Newer Forge writes "Overall: Mean tick time: …",
	// Forge 1.12.2 writes "Overall : Mean tick time: …" (space before the colon) —
	// \s* before the colon tolerates both.
	forgeRe = regexp.MustCompile(`Overall\s*:?\s*Mean tick time:\s*(\d+\.?\d*)\s*ms\.?\s*Mean TPS:\s*(\d+\.?\d*)`)
	// NeoForge 1.21+ reshaped it: "Overall: 20.000 TPS (0.191 ms/tick)"
	neoforgeRe = regexp.MustCompile(`Overall\s*:?\s*(\d+\.?\d*)\s*TPS\s*\((\d+\.?\d*)\s*ms/tick\)`)
	// Pumpkin (Rust core) prints both numbers in one line from the `tps`
	// command: "TPS: 20.0 MSPT: 1.23ms" (pumpkin/src/command/commands/tps.rs,
	// checked 2026-07-25). Its coloring is NOT the Minecraft `§` legacy code:
	// tps.rs builds a TextComponent with color_named(...), and the RCON sender
	// path (CommandSender::Rcon in pumpkin/src/command/mod.rs) renders text via
	// to_pretty_console(), which pipes named colors through the `colored` crate
	// -> ANSI SGR escapes (e.g. "\x1b[92m...\x1b[0m"), not "§a...". Verified
	// against pinned commit faf8c50 (pumpkin-util/src/text/{mod,color}.rs),
	// checked 2026-07-26. ansiRe below strips that in parsePumpkinTPS; colorRe
	// (the `§` stripper) would not match it at all.
	// Re-measured 2026-09-05 on the current pin (sha-8d0d0d3) over a raw RCON
	// socket: the answer arrives as the bytes "TPS: 20.0 MSPT: 0.10ms" — no
	// escape byte, no `§` — exactly as faf8c50 did in our containers. So the
	// stripping is defence in depth against a shape we have never actually
	// received here, not the observed one; keep tolerating both.
	ansiRe    = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	pumpkinRe = regexp.MustCompile(`TPS:\s*(\d+\.?\d*)\s*MSPT:\s*(\d+\.?\d*)\s*ms`)
	// `tick query` (Minecraft >= 1.20.3; Fabric inherits it, and — confirmed on
	// prod 2026-07-31 — Paper answers the same command with the same shape, so
	// this is now the shared parser for every Java core from 1.20.3 up, not only
	// Vanilla/Fabric). Measured over RCON on VANILLA/FABRIC 1.21.1 (2026-07-30)
	// and PAPER/FABRIC 1.21.11 (2026-07-31) — see parse_test.go for the raw
	// strings. Its output also carries an ANSI reset, like Pumpkin's, so it needs
	// stripANSI and not just the `§` stripper.
	//
	// Three separate anchors, because the line mixes one measured number, one
	// configured number and a state word, and only the combination is safe to report:
	//   - the state word gates everything (checked directly in parseTickQuery, not
	//     a regexp, because it selects one of a small closed set of exact phrases
	//     rather than extracting a number). `tick freeze` stops the loop but `tick
	//     query` KEEPS PRINTING the pre-freeze timings, so a parser that read only
	//     the numbers would show a dead server at a healthy 20 TPS.
	//     The four possible status lines are not guesswork — they are the
	//     `commands.tick.status.*` values in the game's own
	//     assets/minecraft/lang/en_us.json (read out of server-1.21.1.jar,
	//     2026-07-30):
	//       running    "The game is running normally"
	//       lagging    "The game is running, but can't keep up with the target tick rate"
	//       frozen     "The game is frozen"
	//       sprinting  "The game is sprinting"
	//     Both `running` and `lagging` mean a live loop, and LAGGING IS THE CASE THAT
	//     MATTERS: it is what a struggling server prints, so gating on `running`
	//     alone blanked the tick tiles exactly when the customer needs the number.
	//     (That is not hypothetical — the first version of this parser did it, and a
	//     live 1.21.1 Fabric server loaded with 16k villagers exposed it.)
	//     `sprinting` is excluded deliberately: its own rate line is
	//     `commands.tick.query.rate.sprinting` = "Target tick rate: %s per second
	//     (ignored, reference only)", so the target is not a ceiling and a derived
	//     rate from it would be meaningless. `frozen` is excluded because the loop
	//     is stopped and the printed timings are stale.
	//   - tickTargetRe is the CONFIGURED rate (`tick rate <n>`, settable by the owner
	//     from the web console), not an achieved one: it is the ceiling for the
	//     derived TPS, never the TPS itself.
	//   - tickMeanRe is the only genuinely measured value — mean tick time over the
	//     last 100 ticks (~5 s at 20 TPS).
	// The p95 tail is parsed too (tickP95Re, below) — the mean alone hides exactly
	// the kind of spike that makes a server feel laggy (ADR-0057).
	tickTargetRe = regexp.MustCompile(`Target tick rate:\s*(\d+\.?\d*)\s*per second`)
	tickMeanRe   = regexp.MustCompile(`Average time per tick:\s*(\d+\.?\d*)\s*ms`)
	// `time query gametime` → the world's own tick counter: the only number on
	// any core that says how many ticks actually happened, which is what TPS is.
	// TWO wordings, both captured over RCON on prod, neither guessed:
	//   "The time is 17879810"               PAPER/FABRIC 1.21.11 (2026-07-31)
	//   "The game time is 29785726 tick(s)"  PAPER 26.2 / 26.1.2 (2026-08-12)
	// The trailing " tick(s)" is deliberately not anchored — only the number is
	// load-bearing, and a later wording that keeps "time is <n>" still parses.
	// Getting this wrong is SILENT: an unrecognised sentence leaves the server
	// with no TPS at all (the scrape keeps the `tick query` MSPT it read first,
	// but a rate needs the counter) — both 26.x servers above had zero rows in
	// server_tick_minutes for their entire life while 1.21.11 servers on the
	// same nodes had fresh buckets. `tick query` itself is unchanged on those
	// cores (captured the same day, same shape the parsers below expect). A
	// plugin's own /time answering instead is the same silence; that is why a
	// Bukkit-family core is asked `minecraft:time query gametime` first
	// (execVanilla).
	gameTimeRe = regexp.MustCompile(`The (?:game )?time is (\d+)`)
	// P95 out of the same `tick query` line ADR-0057 already parses. The tail
	// is where a marginal server hurts: a 48.9ms mean with a 100ms p99 feels
	// like lag and reads like health.
	tickP95Re = regexp.MustCompile(`P95:\s*(\d+\.?\d*)\s*ms`)
	// semverRe reads a leading "major.minor[.patch]" off a version string,
	// tolerating trailing garbage (build metadata, "-pre1", etc). Used by
	// tickCommandAvailable (collector.go) to compare a server's reported
	// version against the 1.20.3 floor where `tick query` was added. Mirrors
	// web/lib/minecraft.ts:63's tickCapableCore so the Go poller and the panel
	// agree on the same floor.
	semverRe = regexp.MustCompile(`^(\d+)\.(\d+)(?:\.(\d+))?`)
)

func stripColors(s string) string { return colorRe.ReplaceAllString(s, "") }

// stripANSI removes ANSI SGR escape sequences (e.g. "\x1b[92m", "\x1b[0m") —
// the coloring Pumpkin's `colored`-crate console renderer emits over RCON.
// Unrelated to stripColors, which only strips the Minecraft legacy `§` codes.
func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// parseTPS reads the 1-minute TPS from Paper's /tps output.
func parseTPS(s string) (float64, error) {
	s = stripColors(s)
	i := strings.Index(s, ":")
	if i < 0 {
		return 0, fmt.Errorf("no tps in %q", s)
	}
	m := numRe.FindString(s[i:])
	if m == "" {
		return 0, fmt.Errorf("no tps number in %q", s)
	}
	return strconv.ParseFloat(m, 64)
}

// parseMSPT reads the first (avg) tick time from Paper's /mspt output.
func parseMSPT(s string) (float64, error) {
	// The header ("from last 5s, 10s, 1m.") has only integer tokens; the tick
	// averages are the first float-with-a-decimal. Take that as the avg MSPT.
	for _, v := range numRe.FindAllString(stripColors(s), -1) {
		if strings.Contains(v, ".") {
			return strconv.ParseFloat(v, 64)
		}
	}
	return 0, fmt.Errorf("no mspt in %q", s)
}

// parseForgeTPS reads the Overall TPS and mean tick time (our MSPT) from
// Forge/NeoForge `tps` output (per-dimension lines + an Overall summary).
// Both wire formats verified against live servers (Forge 1.20.1, NeoForge 1.21.1).
func parseForgeTPS(s string) (tps, mspt float64, err error) {
	clean := stripColors(s)
	if m := forgeRe.FindStringSubmatch(clean); len(m) >= 3 {
		mspt, _ = strconv.ParseFloat(m[1], 64)
		tps, _ = strconv.ParseFloat(m[2], 64)
		return tps, mspt, nil
	}
	if m := neoforgeRe.FindStringSubmatch(clean); len(m) >= 3 {
		tps, _ = strconv.ParseFloat(m[1], 64)
		mspt, _ = strconv.ParseFloat(m[2], 64)
		return tps, mspt, nil
	}
	return 0, 0, fmt.Errorf("no forge tps in %q", s)
}

// parsePumpkinTPS reads TPS and MSPT from Pumpkin's single-line `tps` output.
// Both numbers must be present: a partial match means the format changed, and
// a fabricated zero would read as "server at 0 TPS" in the panel.
func parsePumpkinTPS(s string) (tps, mspt float64, err error) {
	m := pumpkinRe.FindStringSubmatch(stripANSI(stripColors(s)))
	if len(m) < 3 {
		return 0, 0, fmt.Errorf("no pumpkin tps in %q", s)
	}
	tps, err = strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, 0, err
	}
	mspt, err = strconv.ParseFloat(m[2], 64)
	if err != nil {
		return 0, 0, err
	}
	return tps, mspt, nil
}

// parseGameTime reads the world tick counter out of `time query gametime`.
func parseGameTime(s string) (int64, error) {
	m := gameTimeRe.FindStringSubmatch(stripANSI(stripColors(s)))
	if len(m) < 2 {
		return 0, fmt.Errorf("no gametime in %q", s)
	}
	return strconv.ParseInt(m[1], 10, 64)
}

// tickQuery is everything `tick query` tells us: the loop's state word, the
// configured target (a ceiling, never a measurement), the measured mean tick
// time, and the p95 tail. P95 == 0 means the output carried none.
type tickQuery struct {
	Status  string // "running" | "lagging"
	Target  float64
	AvgMspt float64
	P95     float64
}

// parseTickQuery replaces parseVanillaTick: same three mandatory anchors
// (ADR-0057 §4), plus the state word and the tail, and it is now used by every
// Java core from 1.20.3 rather than only Vanilla/Fabric — Paper answers the
// same command with the same shape, and its own /mspt carries avg/min/max with
// no percentile at all (measured on prod, 2026-07-31).
func parseTickQuery(s string) (tickQuery, error) {
	clean := stripANSI(stripColors(s))
	var out tickQuery
	switch {
	case strings.Contains(clean, "The game is running normally"):
		out.Status = "running"
	case strings.Contains(clean, "The game is running, but can't keep up"):
		out.Status = "lagging"
	default:
		// frozen / sprinting / an unknown future state: the printed timings are
		// either stale or measured against a target that is not a ceiling.
		return tickQuery{}, fmt.Errorf("tick loop not running in %q", s)
	}
	tm := tickTargetRe.FindStringSubmatch(clean)
	if len(tm) < 2 {
		return tickQuery{}, fmt.Errorf("no target tick rate in %q", s)
	}
	mm := tickMeanRe.FindStringSubmatch(clean)
	if len(mm) < 2 {
		return tickQuery{}, fmt.Errorf("no mean tick time in %q", s)
	}
	var err error
	if out.Target, err = strconv.ParseFloat(tm[1], 64); err != nil {
		return tickQuery{}, err
	}
	// The target is the ceiling the caller derives TPS against, so a non-positive
	// one would turn into a flat "0.0 TPS" on a server that is ticking fine — a
	// fabricated number, and the worst-looking one we could print. `tick rate`
	// rejects values <= 1.0, so this is unreachable through the command; it guards
	// against a reshaped output being read as a measurement.
	if out.Target <= 0 {
		return tickQuery{}, fmt.Errorf("non-positive target tick rate in %q", s)
	}
	if out.AvgMspt, err = strconv.ParseFloat(mm[1], 64); err != nil {
		return tickQuery{}, err
	}
	if pm := tickP95Re.FindStringSubmatch(clean); len(pm) >= 2 {
		out.P95, _ = strconv.ParseFloat(pm[1], 64) // absent tail stays 0
	}
	return out, nil
}

// parseList reads the online player count from /list.
func parseList(s string) (int, error) {
	m := listRe.FindStringSubmatch(stripColors(s))
	if len(m) < 2 {
		return 0, fmt.Errorf("no count in %q", s)
	}
	return strconv.Atoi(m[1])
}
