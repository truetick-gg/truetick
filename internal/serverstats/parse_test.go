package serverstats

import "testing"

// Wire captures, 2026-07-31: FABRIC 1.21.11 (ashsmp, eu-2) and PAPER 1.21.11
// (lobby, eu-1). Paper answers `tick query` with the same shape as Fabric —
// which is why both route to the same parser.
const (
	tickFabricRunning = "The game is running normallyTarget tick rate: 20.0 per second.\n" +
		"\x1b[0mAverage time per tick: 48.9ms (Target: 50.0ms)Percentiles: P50: 48.7ms P95: 51.7ms P99: 55.4ms. Sample: 100"
	tickFabricLagging = "The game is running, but can't keep up with the target tick rateTarget tick rate: 20.0 per second.\n" +
		"\x1b[0mAverage time per tick: 55.0ms (Target: 50.0ms)Percentiles: P50: 53.4ms P95: 60.2ms P99: 143.3ms. Sample: 100"
	tickPaperRunning = "The game is running normallyTarget tick rate: 20.0 per second.\n" +
		"\x1b[0mAverage time per tick: 0.1ms (Target: 50.0ms)Percentiles: P50: 0.1ms P95: 0.1ms P99: 0.1ms. Sample: 100"
	tickFrozen = "The game is frozenTarget tick rate: 20.0 per second.\n" +
		"\x1b[0mAverage time per tick: 5.8ms (Target: 50.0ms)Percentiles: P50: 5.8ms P95: 5.8ms P99: 5.8ms. Sample: 100"
)

func TestParseGameTime(t *testing.T) {
	got, err := parseGameTime("The time is 17879810")
	if err != nil || got != 17879810 {
		t.Fatalf("got %d, %v; want 17879810, nil", got, err)
	}
	if _, err := parseGameTime("Unknown or incomplete command"); err == nil {
		t.Fatal("a core without the command must error, not return 0")
	}
}

// The newer cores answer the SAME command with a different sentence. Wire
// captures over RCON on prod, 2026-08-12: PAPER 26.2 (emberbay, eu-1) and
// PAPER 26.1.2 (true, eu-3) — both real customer servers, read with
// `rcon-cli "time query gametime"`.
//
// This is not a hypothetical: the old pattern matched neither, parseGameTime
// failed every 5 s on both, and the scrape returns before `tick query` runs —
// so both servers had ZERO rows in server_tick_minutes for their whole life
// while every 1.21.11 neighbour on the same nodes had fresh buckets. Live TPS
// is the product's headline claim; on these cores it silently did not exist.
func TestParseGameTimeNewCoreWording(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want int64
	}{
		{"paper 26.2", "The game time is 29785726 tick(s)", 29785726},
		{"paper 26.1.2", "The game time is 15951 tick(s)", 15951},
	}
	for _, c := range cases {
		got, err := parseGameTime(c.raw)
		if err != nil || got != c.want {
			t.Errorf("%s: got %d, %v; want %d, nil", c.name, got, err, c.want)
		}
	}
}

func TestParseTickQuery(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		status  string
		target  float64
		avg     float64
		p95     float64
		wantErr bool
	}{
		{"fabric running", tickFabricRunning, "running", 20, 48.9, 51.7, false},
		{"fabric lagging", tickFabricLagging, "lagging", 20, 55.0, 60.2, false},
		{"paper running", tickPaperRunning, "running", 20, 0.1, 0.1, false},
		{"frozen is not a live loop", tickFrozen, "", 0, 0, 0, true},
		{"garbage", "Unknown or incomplete command", "", 0, 0, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseTickQuery(c.raw)
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, c.wantErr)
			}
			if c.wantErr {
				return
			}
			if got.Status != c.status || got.Target != c.target || got.AvgMspt != c.avg || got.P95 != c.p95 {
				t.Fatalf("got %+v, want status=%s target=%v avg=%v p95=%v",
					got, c.status, c.target, c.avg, c.p95)
			}
		})
	}
}

func TestParseTPS(t *testing.T) {
	// Paper /tps with §-color codes
	in := "§6TPS from last 1m, 5m, 15m: §a20.0, §a19.9, §a20.0"
	if got, err := parseTPS(in); err != nil || got != 20.0 {
		t.Fatalf("parseTPS = %v %v", got, err)
	}
	if _, err := parseTPS("garbage"); err == nil {
		t.Fatal("expected error on garbage")
	}
}

func TestParseMSPT(t *testing.T) {
	in := "§6Server tick times (avg/min/max) from last 5s, 10s, 1m.\n§6▸ §a1.50§7/§a3.00§7/§a8.00"
	if got, err := parseMSPT(in); err != nil || got != 1.50 {
		t.Fatalf("parseMSPT = %v %v", got, err)
	}
}

func TestParseForgeTPS(t *testing.T) {
	// Forge/NeoForge `tps` output: per-dimension lines then an Overall line.
	in := "Dim minecraft:overworld (minecraft:overworld): Mean tick time: 1.969 ms. Mean TPS: 20.000\n" +
		"Dim minecraft:the_nether (minecraft:the_nether): Mean tick time: 0.500 ms. Mean TPS: 20.000\n" +
		"Overall: Mean tick time: 2.500 ms. Mean TPS: 19.500"
	tps, mspt, err := parseForgeTPS(in)
	if err != nil || tps != 19.5 || mspt != 2.5 {
		t.Fatalf("parseForgeTPS = %v %v %v", tps, mspt, err)
	}
	if _, _, err := parseForgeTPS("Unknown or incomplete command"); err == nil {
		t.Fatal("expected error on non-forge output")
	}
}

func TestParseForgeTPS112(t *testing.T) {
	// Forge 1.12.2 (SkyFactory 4) writes a space before the colon ("Overall :"),
	// unlike newer Forge ("Overall:"). Verified against a live 1.12.2 server.
	in := "Dim  0 (overworld) : Mean tick time: 2.218 ms. Mean TPS: 20.000\n" +
		"Dim  2 (Storage Cell) : Mean tick time: 0.015 ms. Mean TPS: 20.000\n" +
		"Overall : Mean tick time: 2.497 ms. Mean TPS: 20.000"
	tps, mspt, err := parseForgeTPS(in)
	if err != nil || tps != 20.0 || mspt != 2.497 {
		t.Fatalf("parseForgeTPS(1.12.2) = %v %v %v", tps, mspt, err)
	}
}

func TestParseNeoForgeTPS(t *testing.T) {
	// NeoForge (1.21+) reshaped the output — verified against a live 1.21.1 server.
	in := "Overworld: 20.000 TPS (0.161 ms/tick)\n" +
		"The Nether: 20.000 TPS (0.011 ms/tick)\n" +
		"Overall: 19.500 TPS (2.191 ms/tick)"
	tps, mspt, err := parseForgeTPS(in)
	if err != nil || tps != 19.5 || mspt != 2.191 {
		t.Fatalf("parseForgeTPS(neoforge) = %v %v %v", tps, mspt, err)
	}
}

func TestParseList(t *testing.T) {
	if got, err := parseList("There are 4 of a max of 20 players online: alice, bob"); err != nil || got != 4 {
		t.Fatalf("parseList = %v %v", got, err)
	}
}

func TestParsePumpkinTPS(t *testing.T) {
	cases := []struct {
		name              string
		in                string
		wantTPS, wantMSPT float64
	}{
		{"plain", "TPS: 20.0 MSPT: 1.23ms", 20.0, 1.23},
		// Real mechanism (verified against pumpkin-util/src/text/{mod,color}.rs,
		// pinned commit faf8c50): Pumpkin colors its RCON output via the `colored`
		// crate's ANSI SGR escapes, not Minecraft's `§` legacy codes -- "\x1b[92m"
		// (bright green) here, terminated by "\x1b[0m".
		{"colored", "TPS: \x1b[92m19.7\x1b[0m MSPT: \x1b[92m12.40ms\x1b[0m", 19.7, 12.40},
		{"loaded", "TPS: 8.3 MSPT: 120.05ms", 8.3, 120.05},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tps, mspt, err := parsePumpkinTPS(tc.in)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if tps != tc.wantTPS || mspt != tc.wantMSPT {
				t.Fatalf("got tps=%v mspt=%v, want %v/%v", tps, mspt, tc.wantTPS, tc.wantMSPT)
			}
		})
	}
}

// Garbage must NOT turn into zeros: "0 TPS" is a claim about server state we
// never measured (project rule 5 — no fabricated numbers).
func TestParsePumpkinTPSRejectsGarbage(t *testing.T) {
	for _, in := range []string{"", "Unknown command", "TPS: 20.0", "MSPT: 1.23ms"} {
		if _, _, err := parsePumpkinTPS(in); err == nil {
			t.Fatalf("parsePumpkinTPS(%q) = nil error, want error", in)
		}
	}
}

// Measured over RCON on VANILLA and FABRIC 1.21.1 (itzg/minecraft-server:latest,
// 2026-07-30). The output carries an ANSI reset (\x1b[0m), no § codes, and the
// lines arrive concatenated exactly as below.
const rawTickRunning = "The game is running normallyTarget tick rate: 20.0 per second.\n" +
	"\x1b[0mAverage time per tick: 0.2ms (Target: 50.0ms)Percentiles: P50: 0.2ms P95: 0.2ms P99: 1.5ms, sample: 100"

// Same server after `tick freeze`: the tick loop is NOT running and the printed
// timings are left over from before the freeze. Reporting them would render a
// dead server as a healthy 20 TPS.
const rawTickFrozen = "The game is frozenTarget tick rate: 20.0 per second.\n" +
	"\x1b[0mAverage time per tick: 5.8ms (Target: 50.0ms)Percentiles: P50: 0.0ms P95: 0.9ms P99: 52.0ms, sample: 100"

// Same server after `tick rate 10`: the target is user-mutable from the web
// console, so it must be read from the output, never assumed to be 20.
const rawTickRate10 = "The game is running normallyTarget tick rate: 10.0 per second.\n" +
	"\x1b[0mAverage time per tick: 3.1ms (Target: 100.0ms)Percentiles: P50: 0.0ms P95: 0.9ms P99: 52.0ms, sample: 100"

func TestParseTickQueryRunning(t *testing.T) {
	got, err := parseTickQuery(rawTickRunning)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if got.Status != "running" {
		t.Errorf("status = %q, want running", got.Status)
	}
	if got.Target != 20.0 {
		t.Errorf("target = %v, want 20.0", got.Target)
	}
	if got.AvgMspt != 0.2 {
		t.Errorf("mspt = %v, want 0.2", got.AvgMspt)
	}
}

func TestParseTickQueryCustomTargetRate(t *testing.T) {
	got, err := parseTickQuery(rawTickRate10)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if got.Target != 10.0 || got.AvgMspt != 3.1 {
		t.Errorf("target/mspt = %v/%v, want 10.0/3.1", got.Target, got.AvgMspt)
	}
}

// Whitelist, not blacklist: only the two measured "live tick loop" states count.
// A frozen server prints stale timings; an unmeasured future state must fall to
// honest-empty rather than be assumed healthy.
func TestParseTickQueryRejectsNonRunningStates(t *testing.T) {
	for name, raw := range map[string]string{
		"frozen":    rawTickFrozen,
		"sprinting": "The game is sprintingTarget tick rate: 20.0 per second.\n\x1b[0mAverage time per tick: 0.1ms (Target: 50.0ms)Percentiles: P50: 0.1ms P95: 0.1ms P99: 0.2ms, sample: 100",
	} {
		if _, err := parseTickQuery(raw); err == nil {
			t.Errorf("%s: want error, got none", name)
		}
	}
}

// Input that carries none of the four known state-word phrases at all — not a
// recognized-but-dead game state like frozen/sprinting above, but RCON noise
// (an unrelated command's error text, or nothing). This hits the exact same
// `default:` branch of the state-word gate as TestParseTickQueryRejectsNonRunningStates,
// before the target/mean anchor checks are ever reached — kept as a separate
// test (rather than folded into either neighbor) because the two are a
// different failure in kind: "the world told us it isn't live" vs. "this
// isn't a tick-query answer in the first place."
func TestParseTickQueryRejectsUnrecognizedInput(t *testing.T) {
	for name, raw := range map[string]string{
		"unknown command": "Unknown or incomplete command, see below for errortick query<--[HERE]",
		"empty":           "",
	} {
		if _, err := parseTickQuery(raw); err == nil {
			t.Errorf("%s: want error, got none", name)
		}
	}
}

// Both inputs here DO pass the state-word gate (both contain "The game is
// running normally") and fail specifically on a missing target/mean anchor —
// unlike TestParseTickQueryRejectsUnrecognizedInput above, whose inputs never
// reach these checks at all.
func TestParseTickQueryRequiresBothNumbers(t *testing.T) {
	for name, raw := range map[string]string{
		"no mean":   "The game is running normallyTarget tick rate: 20.0 per second.",
		"no target": "The game is running normallyAverage time per tick: 0.2ms (Target: 50.0ms)",
	} {
		if _, err := parseTickQuery(raw); err == nil {
			t.Errorf("%s: want error, got none", name)
		}
	}
}

// Captured from a live Fabric 1.21.1 server loaded with 16k villagers on a
// 0.5-CPU cap (2026-07-30) — the state a STRUGGLING server prints. The status
// line is `commands.tick.status.lagging` from the game's own
// assets/minecraft/lang/en_us.json, and the tick loop is very much alive: this is
// the single most important sample to keep, because gating tick stats on the
// "running normally" string alone blanked the panel exactly when the tick was
// slipping.
const rawTickLagging = "The game is running, but can't keep up with the target tick rateTarget tick rate: 20.0 per second.\n" +
	"\x1b[0mAverage time per tick: 66.0ms (Target: 50.0ms)Percentiles: P50: 8.9ms P95: 102.0ms P99: 1563.3ms, sample: 100"

func TestParseTickQueryLagging(t *testing.T) {
	got, err := parseTickQuery(rawTickLagging)
	if err != nil {
		t.Fatalf("a lagging server must still report its tick: %v", err)
	}
	if got.Status != "lagging" {
		t.Errorf("status = %q, want lagging", got.Status)
	}
	if got.Target != 20.0 || got.AvgMspt != 66.0 {
		t.Errorf("target/mspt = %v/%v, want 20.0/66.0", got.Target, got.AvgMspt)
	}
	if got.P95 != 102.0 {
		t.Errorf("p95 = %v, want 102.0", got.P95)
	}
}

// `sprinting` stays rejected on purpose, and not merely for lack of a measurement:
// its rate line is commands.tick.query.rate.sprinting = "Target tick rate: %s per
// second (ignored, reference only)", so the target is not a ceiling and a rate
// derived against it would describe nothing.
//
// Contract test, not a discriminating one (same pattern as rate_test.go's
// "without configured interval" case from Task 1): this hits the exact same
// state-word `default:` branch as the "sprinting" subcase in
// TestParseTickQueryRejectsNonRunningStates, so deleting that branch would
// already be caught there. Kept anyway because it pins the specific historical
// wire shape — sprinting's rate line carries "(ignored, reference only)"
// immediately after a value that looks like a normal target — as its own named
// regression anchor, in case a future implementation ever tries to special-case
// parsing the target line before checking the state word.
func TestParseTickQueryRejectsSprintingRateLine(t *testing.T) {
	raw := "The game is sprintingTarget tick rate: 20.0 per second (ignored, reference only).\n" +
		"\x1b[0mAverage time per tick: 0.4ms"
	if _, err := parseTickQuery(raw); err == nil {
		t.Error("want error for the sprinting state, got none")
	}
}

// A non-positive target would derive to "0.0 TPS" on a healthy server — the worst
// fabricated number we could print. Unreachable via `tick rate` (it rejects <= 1.0),
// so this guards a reshaped output rather than a reachable game state.
func TestParseTickQueryRejectsNonPositiveTarget(t *testing.T) {
	raw := "The game is running normallyTarget tick rate: 0.0 per second.\n" +
		"\x1b[0mAverage time per tick: 0.2ms (Target: 50.0ms)Percentiles: P50: 0.2ms P95: 0.2ms P99: 1.5ms, sample: 100"
	if _, err := parseTickQuery(raw); err == nil {
		t.Error("want error for a zero target, got none")
	}
}

// P95 == 0 means "the output carried none" (tickQuery's own doc comment) — a
// tick-query answer that lacks a percentile section entirely must not be
// confused with a genuinely-measured 0ms tail.
func TestParseTickQueryMissingP95StaysZero(t *testing.T) {
	raw := "The game is running normallyTarget tick rate: 20.0 per second.\n" +
		"\x1b[0mAverage time per tick: 0.2ms (Target: 50.0ms)"
	got, err := parseTickQuery(raw)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if got.P95 != 0 {
		t.Errorf("p95 = %v, want 0 (absent)", got.P95)
	}
}
