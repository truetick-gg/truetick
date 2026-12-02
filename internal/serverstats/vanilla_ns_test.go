package serverstats

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A plugin can take a vanilla command over on a Bukkit-family core, and the
// collector then read nothing from that server, every poll: on prod
// 2026-09-25, 5 of 21 running servers had no TPS at all — EssentialsX answers
// `time query gametime` with its own /time help, and one server's list plugin
// restyles `list`. Bukkit keeps the vanilla commands as `minecraft:<name>`,
// answered by the game itself, so PAPER and PURPUR are asked that form first
// (execVanilla). The answers below are the shapes measured on prod that day.

const essentialsTimeHelp = "§6Command Help: §f/time\n§6Description: §fDisplay/Change the world time. Defaults to current world.\n§6Usage(s);\n/time §6- Displays the times in all worlds\n"

func collectorFor(conn *fakeConn, s ServerAddr) *Collector {
	c := New(func() []ServerAddr { return []ServerAddr{s} }, func(string) (RCONConn, error) { return conn, nil }, 5, time.Minute)
	c.pollInterval = 5 * time.Second
	return c
}

func TestCollectorMeasuresTPSPastAPluginsTimeCommand(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"list":                          "There are 0 out of maximum 50 players online.",
		"minecraft:list":                "There are 2 of a max of 50 players online: a, b",
		"tick query":                    rawTickRunning,
		"time query gametime":           essentialsTimeHelp,
		"minecraft:time query gametime": "The time is 1000",
	}}
	c := collectorFor(conn, ServerAddr{ID: "e1", RconAddr: "x", Type: "PAPER", Version: "1.21.11"})
	start := time.Now()
	c.now = func() time.Time { return start }
	c.tick(context.Background())
	if got, _ := c.Latest("e1"); !got.TickCountLive || got.TickCount != 1000 || got.Players != 2 {
		t.Fatalf("first pass: TickCount=%d live=%v players=%d, want 1000 and 2 read through minecraft:", got.TickCount, got.TickCountLive, got.Players)
	}

	conn.resp["minecraft:time query gametime"] = "The time is 1100"
	conn.calls = nil
	c.now = func() time.Time { return start.Add(5 * time.Second) }
	c.tick(context.Background())
	got, _ := c.Latest("e1")
	if got.TPSSource != TPSSourceMeasured || got.TPS != 20 {
		t.Fatalf("TPS = %v (%v), want a measured 20 past the plugin", got.TPS, got.TPSSource)
	}
	// One command per reading: the namespaced form answers, the plugin's
	// forms are never asked.
	if want := []string{"minecraft:list", "tick query", "minecraft:time query gametime"}; !reflect.DeepEqual(conn.calls, want) {
		t.Errorf("calls = %v, want %v", conn.calls, want)
	}
}

func TestCollectorReadsPlayersPastAPluginsListCommand(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"list":           " ❄ ᴏɴʟɪɴᴇ • ᴛʜᴇʀᴇ ᴀʀᴇ 2/300 ᴘʟᴀʏᴇʀꜱ ᴏɴʟɪɴᴇ ",
		"minecraft:list": "There are 2 of a max of 300 players online: a, b",
		"tps":            "§6TPS from last 1m, 5m, 15m: §a19.8, §a20, §a20",
		"mspt":           "§a2.50§7/§a4.0§7/§a9.0",
	}}
	// Paper below 1.20.3 reports its TPS itself (`tps`): no gametime read.
	c := collectorFor(conn, ServerAddr{ID: "l1", RconAddr: "x", Type: "PAPER", Version: "1.20.1"})
	c.tick(context.Background())
	got, ok := c.Latest("l1")
	if !ok || !got.PlayersLive || got.Players != 2 {
		t.Fatalf("players = %d live=%v ok=%v, want 2 read through minecraft:list", got.Players, got.PlayersLive, ok)
	}
	if got.TPSSource != TPSSourceCore || got.TPS != 19.8 {
		t.Fatalf("TPS = %v (%v), want the core's 19.8", got.TPS, got.TPSSource)
	}
}

// A Bukkit core whose namespaced form does not answer (commands.yml can remove
// it) still gets the plain one.
func TestCollectorFallsBackToThePlainFormOnBukkit(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"minecraft:list": "Unknown command. Type \"/help\" for help.",
		"list":           "There are 3 of a max of 20 players online: a, b, c",
		"tps":            "§6TPS from last 1m, 5m, 15m: §a19.8, §a20, §a20",
		"mspt":           "§a2.50§7/§a4.0§7/§a9.0",
	}}
	c := collectorFor(conn, ServerAddr{ID: "p1", RconAddr: "x", Type: "PURPUR", Version: "1.20.1"})
	c.tick(context.Background())
	if got, ok := c.Latest("p1"); !ok || !got.PlayersLive || got.Players != 3 {
		t.Fatalf("players = %d live=%v ok=%v, want 3 from the plain form", got.Players, got.PlayersLive, ok)
	}
}

// No player count, no live sample: every surface reads TickLive as "the count
// is real too" (the panel, the public page and badge, the assistant's power
// gate, player_samples), so tick stats without one would publish 0 players
// nobody counted — the scrape stops at the list, before any tick command.
func TestCollectorPublishesNothingLiveWithoutAPlayerCount(t *testing.T) {
	for _, s := range []ServerAddr{
		{ID: "b1", RconAddr: "x", Type: "PAPER", Version: "1.20.1"},
		{ID: "f1", RconAddr: "x", Type: "FABRIC", Version: "1.21.1"},
	} {
		conn := &fakeConn{resp: map[string]string{
			"list":           "Online (3): a, b, c",
			"minecraft:list": "Unknown or incomplete command, see below for error",
			"tps":            "§6TPS from last 1m, 5m, 15m: §a19.8, §a20, §a20",
			"mspt":           "§a2.50§7/§a4.0§7/§a9.0",
			"tick query":     rawTickRunning,
		}}
		c := collectorFor(conn, s)
		c.tick(context.Background())
		if got, ok := c.Latest(s.ID); ok && (got.TickLive || got.PlayersLive) {
			t.Fatalf("%s: published %+v without a player count", s.Type, got)
		}
		for _, cmd := range conn.calls {
			if cmd == "tps" || cmd == "mspt" || cmd == "tick query" {
				t.Fatalf("%s: calls = %v — tick stats read without a player count", s.Type, conn.calls)
			}
		}
	}
}

// Vanilla, Fabric, Forge and NeoForge have no `minecraft:` command names: they
// are asked the plain form only, even when it does not parse — a second
// command there could never succeed and would run on the server thread every
// poll.
func TestExecVanillaAsksOtherCoresThePlainFormOnly(t *testing.T) {
	for _, typ := range []string{"VANILLA", "FABRIC", "FORGE", "NEOFORGE", ""} {
		conn := &fakeConn{resp: map[string]string{"list": "garbage"}}
		if _, execErr, parseErr := execVanilla(conn, typ, "list", parseList); execErr != nil || parseErr == nil {
			t.Fatalf("%q: exec=%v parse=%v, want the parse error", typ, execErr, parseErr)
		}
		if want := []string{"list"}; !reflect.DeepEqual(conn.calls, want) {
			t.Fatalf("%q: calls = %v, want %v", typ, conn.calls, want)
		}
	}
}

// When no form parses, the error describes the answer to the form trusted
// most — the namespaced one on Bukkit — not the plugin's.
func TestExecVanillaReportsTheFirstFormsParseError(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"minecraft:time query gametime": "namespaced answer",
		"time query gametime":           "plugin answer",
	}}
	_, execErr, parseErr := execVanilla(conn, "PAPER", "time query gametime", parseGameTime)
	if execErr != nil || parseErr == nil || !strings.Contains(parseErr.Error(), "namespaced answer") {
		t.Fatalf("exec=%v parse=%v, want the namespaced form's parse error", execErr, parseErr)
	}
}

// A failed round trip on the fallback is the connection in trouble, not an
// unparseable answer: it comes back as execErr, so the scrape stops.
func TestExecVanillaSurfacesAnRCONErrorOnTheFallback(t *testing.T) {
	boom := errors.New("connection reset")
	conn := &fakeConn{
		resp: map[string]string{"minecraft:list": "Unknown command"},
		errs: map[string]error{"list": boom},
	}
	if _, execErr, _ := execVanilla(conn, "PAPER", "list", parseList); !errors.Is(execErr, boom) {
		t.Fatalf("execErr = %v, want the fallback's RCON error", execErr)
	}
}
