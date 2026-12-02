package diagnose

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// fakeConn implements serverstats.RCONConn over two fixture maps, keyed by
// the exact command string. calls records every command sent, in order, so
// a test can assert on what was (or was not) asked — e.g. that a probe with
// no level-name never sends a guessed command at all.
type fakeConn struct {
	resp  map[string]string
	err   map[string]error
	calls []string
}

func (f *fakeConn) Exec(cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if f.err != nil {
		if err, ok := f.err[cmd]; ok {
			return "", err
		}
	}
	if f.resp != nil {
		if raw, ok := f.resp[cmd]; ok {
			return raw, nil
		}
	}
	return "", nil
}

func (f *fakeConn) Close() error { return nil }

// TestContentAbsentOnNonPaperCore: Forge has no `paper mobcaps`. The block
// must say the core cannot answer — a zeroed census would read as "no
// entities."
func TestContentAbsentOnNonPaperCore(t *testing.T) {
	conn := &fakeConn{}
	c := NewContentProbe(time.Now).Measure(conn, "FORGE", "1.21.1", "world")
	if c.Measured() {
		t.Fatal("content measured on FORGE — the census commands do not exist there")
	}
	if c.Absent == "" {
		t.Fatal("absent block carries no reason")
	}
	if c.TickingEntities != 0 {
		t.Fatal("an absent block carries a count")
	}
	if len(conn.calls) != 0 {
		t.Fatalf("core gate must reject before any RCON round trip, got calls: %v", conn.calls)
	}
}

// TestContentAbsentOnMissingLevelName: R9 forbids guessing "world" when the
// server's real level-name is unknown to this code — that exact class of bug
// (a hardcoded folder name that does not match what the customer actually
// named their world) already cost data once (world-import-inert-level-name).
// A Paper core with no level-name must refuse, not guess.
func TestContentAbsentOnMissingLevelName(t *testing.T) {
	conn := &fakeConn{}
	c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "")
	if c.Measured() {
		t.Fatal("content measured with no level-name known")
	}
	if c.Absent == "" {
		t.Fatal("absent block carries no reason")
	}
	if len(conn.calls) != 0 {
		t.Fatalf("must not guess a world and send a command anyway, got calls: %v", conn.calls)
	}
}

// TestContentParsesMobCapsOverCap: the willowsmp case — creatures 7x over the
// cap keep ticking even though they stop spawning, and that is the number the
// owner needs to see. Command carries the world explicitly (R9: `paper
// mobcaps` alone is a Paper usage-error, not a census — see
// docs/reports/2026-08-30-rcon-multipacket-measurement.md).
func TestContentParsesMobCapsOverCap(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"paper mobcaps world": "Mobcaps in world: monster: 1571/1440, creature: 1416/205, ambient: 301/15",
	}}
	c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")
	if !c.Measured() {
		t.Fatalf("block absent: %q", c.Absent)
	}
	var creature *MobCap
	for i := range c.MobCaps {
		if c.MobCaps[i].Category == "creature" {
			creature = &c.MobCaps[i]
		}
	}
	if creature == nil {
		t.Fatal("creature cap not parsed")
	}
	if creature.Current != 1416 || creature.Cap != 205 {
		t.Fatalf("got %d/%d, want 1416/205", creature.Current, creature.Cap)
	}
}

// TestContentPartialFailureKeepsWhatLanded: one command failing must not
// throw away another that answered. A diagnosis with mob caps but no census
// is still a useful diagnosis (spec §4).
func TestContentPartialFailureKeepsWhatLanded(t *testing.T) {
	conn := &fakeConn{
		resp: map[string]string{"paper mobcaps world": "Mobcaps in world: creature: 10/205"},
		err:  map[string]error{"paper entity list * world": errors.New("timeout")},
	}
	c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")
	if len(c.MobCaps) == 0 {
		t.Fatal("mob caps discarded because a different command failed")
	}
	if !c.Measured() {
		t.Fatalf("partial data must still read as measured: absent=%q", c.Absent)
	}
	if len(c.TopEntities) != 0 || c.TickingEntities != 0 {
		t.Fatal("the failed command must not contribute fabricated data")
	}
}

// TestContentParsesEntityCensus: `paper entity list * <world>` prints a
// per-type histogram ("N (M) : minecraft:type" — count, chunk count, type;
// docs/reports/2026-08-30-rcon-multipacket-measurement.md). TickingEntities
// is the sum across every type Exec actually returned, not just the
// truncated top-N kept in TopEntities.
func TestContentParsesEntityCensus(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"paper entity list * world": "1200 (900) : minecraft:cow, 30 (12) : minecraft:zombie, 5 (5) : minecraft:item",
	}}
	c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")
	if !c.Measured() {
		t.Fatalf("block absent: %q", c.Absent)
	}
	if c.TickingEntities != 1235 {
		t.Fatalf("TickingEntities = %d, want 1235 (sum of every parsed type)", c.TickingEntities)
	}
	if len(c.TopEntities) == 0 {
		t.Fatal("entity census parsed nothing")
	}
	if c.TopEntities[0].Type != "minecraft:cow" || c.TopEntities[0].Count != 1200 {
		t.Fatalf("top entity = %+v, want minecraft:cow/1200 first (sorted by count desc)", c.TopEntities[0])
	}
}

// TestContentTruncationRiskYieldsAbsentNotGuess is rulling R8: the
// 2026-08-30 RCON report measured every content-census command at well under
// the classic Source RCON single-packet limit (4096 bytes) on willowsmp's
// live 2871-entity world, but that measurement was taken at 3 of 70 players
// — an extrapolation, not a guarantee. A response that lands close to the
// frame boundary must be refused, not trusted as a (possibly truncated)
// number: rcon.Conn.Exec reads exactly one wire frame and cannot tell "the
// whole answer" from "the first frame of a longer one."
func TestContentTruncationRiskYieldsAbsentNotGuess(t *testing.T) {
	oversized := "monster: 1/1, " + strings.Repeat("creature: 999999999/1, ", 400) // well past 4000 bytes
	if len(oversized) < truncationRiskBytes {
		t.Fatalf("test fixture too small to trip the guard: %d bytes", len(oversized))
	}
	conn := &fakeConn{resp: map[string]string{
		"paper mobcaps world": oversized,
	}}
	c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")
	if len(c.MobCaps) != 0 {
		t.Fatal("an oversized, truncation-risky response was parsed as if it were complete")
	}
	if c.Measured() {
		t.Fatal("nothing else answered — the block must be absent, not a partial success built on a guess")
	}
	if !strings.Contains(c.Absent, "byte") {
		t.Fatalf("absent reason should name the truncation risk, got %q", c.Absent)
	}
}

// TestContentTickingEntitiesTracksTopEntities locks the convention documented
// on Content.TickingEntities: there is no separate liveness bit for it, so
// TopEntities being empty/non-empty IS the "was this measured" signal for
// TickingEntities too. Review flagged this pairing as an undocumented,
// unenforced convention (the same shape of gap that made LoadedChunks a
// silent fabricated zero, R17) — this test is what keeps it from drifting
// back into one.
func TestContentTickingEntitiesTracksTopEntities(t *testing.T) {
	t.Run("entity-list command failed: both empty together", func(t *testing.T) {
		conn := &fakeConn{
			resp: map[string]string{"paper mobcaps world": "Mobcaps in world: creature: 10/205"},
			err:  map[string]error{"paper entity list * world": errors.New("timeout")},
		}
		c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")
		if len(c.TopEntities) != 0 || c.TickingEntities != 0 {
			t.Fatalf("TopEntities and TickingEntities must be absent together, got TopEntities=%v TickingEntities=%d", c.TopEntities, c.TickingEntities)
		}
	})

	t.Run("entity-list response is truncation-risky: both empty together", func(t *testing.T) {
		oversized := strings.Repeat("999 (1) : minecraft:cow, ", 300)
		if len(oversized) < truncationRiskBytes {
			t.Fatalf("test fixture too small to trip the guard: %d bytes", len(oversized))
		}
		conn := &fakeConn{resp: map[string]string{
			"paper mobcaps world":       "Mobcaps in world: creature: 10/205",
			"paper entity list * world": oversized,
		}}
		c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")
		if len(c.TopEntities) != 0 || c.TickingEntities != 0 {
			t.Fatalf("TopEntities and TickingEntities must be absent together on a truncation-risky response, got TopEntities=%v TickingEntities=%d", c.TopEntities, c.TickingEntities)
		}
	})

	t.Run("more entity types than the display limit: the sum is not truncated with the list", func(t *testing.T) {
		var sb strings.Builder
		want := 0
		for i := 0; i < topEntitiesLimit+2; i++ {
			count := 100 - i // descending, so parse order matches display order
			want += count
			fmt.Fprintf(&sb, "%d (1) : minecraft:type%d, ", count, i)
		}
		conn := &fakeConn{resp: map[string]string{"paper entity list * world": sb.String()}}
		c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")
		if !c.Measured() {
			t.Fatalf("block absent: %q", c.Absent)
		}
		if len(c.TopEntities) != topEntitiesLimit {
			t.Fatalf("TopEntities len = %d, want the display limit %d", len(c.TopEntities), topEntitiesLimit)
		}
		if c.TickingEntities != want {
			t.Fatalf("TickingEntities = %d, want %d — the full parse, not just the %d kept for display", c.TickingEntities, want, topEntitiesLimit)
		}
	})
}

// rawMobCapsCapture and rawEntityListCapture are VERBATIM RCON response
// bodies captured live from willowsmp (eu-3, Paper 1.21.11-132-ver/1.21.11
// @c5eb079, real level-name "world" from server.properties) — not sentences
// composed to look plausible. See
// .superpowers/sdd/2026-08-30-lag-diagnostics-slice-1/task-7-regex-validation.md.
//
// Rule 10 applies to test fixtures the same way it applies to a landing-page
// claim: a fixture that looks like the real thing is a GUESS about the wire
// format until it is actually measured. The first mobCaps fixture this
// package shipped with (colon-separated, no formatting codes — the same
// shape as the task-7 brief's own sample) passed the unit test, passed
// review, and would have shipped a permanently, silently empty mob-cap
// census in production: Paper interleaves Minecraft §-color codes at
// exactly the two adjacencies mobCapRe needs clean ("word§X:" and
// ":§Xdigit"), which no invented string happened to reproduce.
const rawMobCapsCapture = `Mobcaps for world: §bworld§r (663 spawnable chunks)
§c  monster§7: §r218§7/§r160
§a  creature§7: §r294§7/§r22
§7  ambient: §r55§7/§r34
§x§7§3§2§4§f§f  axolotls§7: §r0§7/§r11
§x§3§5§4§1§e§6  underground_water_creature§7: §r17§7/§r11
§x§0§0§6§e§f§f  water_creature§7: §r31§7/§r11
§x§0§0§b§3§f§f  water_ambient§7: §r0§7/§r45
§x§6§3§6§3§6§3  misc§7: §rn§7/§ra
`

const rawEntityListCapture = `Total Ticking: 481, Total Non-Ticking: 710
  37 (118) : minecraft:item
  21 (102) : minecraft:pig
  37 (74) : minecraft:chicken
  39 (68) : minecraft:sheep
  21 (75) : minecraft:cow
  75 (17) : minecraft:creeper
  57 (13) : minecraft:zombie
  49 (11) : minecraft:skeleton
  43 (12) : minecraft:bat
  1 (51) : minecraft:chest_minecart
  33 (3) : minecraft:villager
  4 (27) : minecraft:drowned
  5 (23) : minecraft:wolf
  6 (19) : minecraft:enderman
  13 (9) : minecraft:squid
  12 (4) : minecraft:glow_squid
  10 (5) : minecraft:spider
  3 (11) : minecraft:horse
  1 (11) : minecraft:bee
  3 (9) : minecraft:nautilus
  0 (12) : minecraft:rabbit
  0 (8) : minecraft:donkey
  0 (7) : minecraft:arrow
  5 (2) : minecraft:experience_orb
  0 (7) : minecraft:turtle
  0 (4) : minecraft:zombie_nautilus
  0 (3) : minecraft:dolphin
  3 (0) : minecraft:player
  0 (2) : minecraft:cat
  1 (1) : minecraft:witch
  1 (0) : minecraft:happy_ghast
  1 (0) : minecraft:leash_knot
  0 (1) : minecraft:oak_boat
  0 (1) : minecraft:wind_charge
* First number is ticking entities, second number is non-ticking entities
`

// TestContentParsesMobCapsLiveCapture is R20 (round-2 review): this fixture
// is byte-for-byte the response captured from willowsmp, section-sign color
// codes included — not a cleaned-up guess. Before stripSectionCodes existed
// this test went red with zero parsed categories, exactly the "silently
// empty forever" failure the live capture found — see task-7-report.md for
// the confirmed-red run. Reverting stripSectionCodes must turn this red
// again; that is the point of using the real bytes instead of a synthetic
// fixture.
func TestContentParsesMobCapsLiveCapture(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"paper mobcaps world": rawMobCapsCapture,
	}}
	c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")
	if !c.Measured() {
		t.Fatalf("block absent against a real captured response: %q", c.Absent)
	}
	want := map[string][2]int{
		"monster":                    {218, 160},
		"creature":                   {294, 22},
		"ambient":                    {55, 34},
		"axolotls":                   {0, 11},
		"underground_water_creature": {17, 11},
		"water_creature":             {31, 11},
		"water_ambient":              {0, 45},
	}
	if len(c.MobCaps) != len(want) {
		t.Fatalf("parsed %d categories, want %d: %+v", len(c.MobCaps), len(want), c.MobCaps)
	}
	for _, cap := range c.MobCaps {
		wantPair, ok := want[cap.Category]
		if !ok {
			t.Errorf("unexpected category %q parsed", cap.Category)
			continue
		}
		if cap.Current != wantPair[0] || cap.Cap != wantPair[1] {
			t.Errorf("%s = %d/%d, want %d/%d", cap.Category, cap.Current, cap.Cap, wantPair[0], wantPair[1])
		}
	}
	// "misc" carries "n/a" (never numeric, even after §-stripping: "misc:
	// n/a") — must stay dropped, not coerced to a fabricated 0/0.
	for _, cap := range c.MobCaps {
		if cap.Category == "misc" {
			t.Fatalf("misc has no real cap (n/a) and must not appear parsed: %+v", cap)
		}
	}
}

// TestContentParsesEntityListLiveCapture pairs with the mobcaps live
// capture above for symmetry (R20's own instruction, and the fix comment on
// stripSectionCodes: entity list carries no §-codes on THIS core/version,
// but that is a property of today's measurement, not a guarantee). Locks
// the real response shape captured live, not just the synthetic one already
// covered by TestContentParsesEntityCensus above.
func TestContentParsesEntityListLiveCapture(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"paper entity list * world": rawEntityListCapture,
	}}
	c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")
	if !c.Measured() {
		t.Fatalf("block absent against a real captured response: %q", c.Absent)
	}
	if c.TickingEntities != 481 {
		t.Fatalf(`TickingEntities = %d, want 481 (the capture's own "Total Ticking: 481")`, c.TickingEntities)
	}
	if len(c.TopEntities) != topEntitiesLimit {
		t.Fatalf("TopEntities len = %d, want the display limit %d (34 distinct types were captured)", len(c.TopEntities), topEntitiesLimit)
	}
	if c.TopEntities[0].Type != "minecraft:creeper" || c.TopEntities[0].Count != 75 {
		t.Fatalf("top entity = %+v, want minecraft:creeper/75", c.TopEntities[0])
	}
}

// TestContentMixedOutcomeMeasuresOneHalfWithoutFabricatingTheOther is the
// mixed-outcome test Task 7 deferred as a minor. It is the PRECONDITION for
// the producer-side gate in internal/clustersvc/nodeserver.go
// (TestNodeServerDiagnoseTickingEntitiesGatedByTopEntities): that gate only
// matters if ContentProbe can actually return a block that is Measured()==
// true while the entity half is absent. It can, and this pins the exact
// shape — one census command answering and the other not is a routine
// outcome, not a corner case (they are two separate RCON round-trips, and
// execCensus refuses either one independently on a truncation-risky size).
//
// Both directions are covered, because the block's overall liveness must
// follow whichever half DID answer, never the one that didn't.
func TestContentMixedOutcomeMeasuresOneHalfWithoutFabricatingTheOther(t *testing.T) {
	t.Run("mobcaps answered, entity list hit the truncation guard", func(t *testing.T) {
		oversized := strings.Repeat("999 (1) : minecraft:cow, ", 300)
		if len(oversized) < truncationRiskBytes {
			t.Fatalf("fixture too small to trip the guard: %d bytes", len(oversized))
		}
		conn := &fakeConn{resp: map[string]string{
			"paper mobcaps world":       "Mobcaps in world: creature: 1416/205",
			"paper entity list * world": oversized,
		}}
		c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")

		if !c.Measured() {
			t.Fatalf("block absent (%q) — the mobcaps half DID answer, so the block measured something", c.Absent)
		}
		if len(c.MobCaps) != 1 || c.MobCaps[0].Current != 1416 || c.MobCaps[0].Cap != 205 {
			t.Fatalf("MobCaps = %+v, want the half that answered to be kept", c.MobCaps)
		}
		// ...and the half that did not answer stays absent. Measured()==true
		// here is exactly why a consumer must NOT use it as the gate for
		// ticking_entities: this is the state that would put a 0 on the wire.
		if len(c.TopEntities) != 0 || c.TickingEntities != 0 {
			t.Fatalf("entity half must stay absent: TopEntities=%v TickingEntities=%d", c.TopEntities, c.TickingEntities)
		}
	})

	t.Run("entity list answered, mobcaps did not", func(t *testing.T) {
		conn := &fakeConn{
			resp: map[string]string{"paper entity list * world": "1400 (12) : minecraft:cow, 200 (4) : minecraft:sheep"},
			err:  map[string]error{"paper mobcaps world": errors.New("timeout")},
		}
		c := NewContentProbe(time.Now).Measure(conn, "PAPER", "1.21.11", "world")

		if !c.Measured() {
			t.Fatalf("block absent (%q) — the entity half DID answer", c.Absent)
		}
		if len(c.TopEntities) != 2 || c.TickingEntities != 1600 {
			t.Fatalf("entity half = %v / %d, want both types and their sum", c.TopEntities, c.TickingEntities)
		}
		// An empty MobCaps is unambiguous by construction: Paper prints its
		// whole fixed category set or nothing at all (MobCap's doc comment),
		// so this is "the command did not answer", never "zero of every
		// category".
		if len(c.MobCaps) != 0 {
			t.Fatalf("MobCaps = %+v, want empty — the mobcaps command errored", c.MobCaps)
		}
	})
}
