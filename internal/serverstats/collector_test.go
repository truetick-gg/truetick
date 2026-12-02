package serverstats

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"mchost/internal/lifecycle"
)

type fakeConn struct {
	resp  map[string]string
	calls []string
	// errs optionally makes a specific command fail instead of returning
	// resp[cmd] — a plain resp map can only simulate "command answered with an
	// empty/garbage string", never "the RCON round trip itself errored", and
	// some failure paths (e.g. a dead connection mid-scrape) can only be
	// exercised through this.
	errs map[string]error
}

func (f *fakeConn) Exec(cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if err, ok := f.errs[cmd]; ok {
		return "", err
	}
	return f.resp[cmd], nil
}
func (f *fakeConn) Close() error { return nil }

func healthyDial(addr string) (RCONConn, error) {
	return &fakeConn{resp: map[string]string{
		"tps":  "§6TPS from last 1m, 5m, 15m: §a19.8, §a20, §a20",
		"mspt": "§a2.50§7/§a4.0§7/§a9.0",
		"list": "There are 3 of a max of 20 players online:",
	}}, nil
}

func TestCollectorTick(t *testing.T) {
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "127.0.0.1:26600"}} }
	c := New(running, healthyDial, 5, time.Minute)
	c.tick(context.Background())
	got, ok := c.Latest("s1")
	if !ok || got.TPS != 19.8 || got.MSPT != 2.50 || got.Players != 3 {
		t.Fatalf("sample = %+v ok=%v", got, ok)
	}
	if !got.PlayersLive || !got.TickLive {
		t.Fatalf("a Paper core answers both: %+v", got)
	}
	if len(c.Series("s1")) != 1 {
		t.Fatalf("series len = %d", len(c.Series("s1")))
	}
}

// Vanilla/Fabric answer `list` but have no tick-stat command at all. The player
// count must survive that: scrapeRCON used to discard an already-parsed count when
// tickStats failed, so the sample carried a fabricated Players=0 while Docker stats
// kept it fresh — and the idle monitor hibernated servers with real players on them
// (ADR-0048). Players and tick stats are independent signals.
func TestCollectorTicklessCoreStillCountsPlayers(t *testing.T) {
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "vanilla", RconAddr: "x", ContainerName: "mc_vanilla", CPUQuota: 1, MemLimitMB: 2048}}
	}
	dial := func(string) (RCONConn, error) {
		return &fakeConn{resp: map[string]string{
			"tps":  "Unknown or incomplete command",
			"list": "There are 5 of a max of 20 players online: a, b, c, d, e",
		}}, nil
	}
	c := New(running, dial, 5, time.Minute)
	c.logf = func(string, ...any) {} // the "no tick stats" line is asserted elsewhere
	c.SetStatsSource(func(context.Context, string) (lifecycle.ContainerStats, error) {
		return lifecycle.ContainerStats{CPUUsageNanos: 1_000_000, MemUsageBytes: 512 * 1024 * 1024}, nil
	})
	c.tick(context.Background())

	got, ok := c.Latest("vanilla")
	if !ok {
		t.Fatal("a tickless core with a working list must still yield a sample")
	}
	if got.Players != 5 || !got.PlayersLive {
		t.Fatalf("player count must survive a tick-stat failure: Players=%d PlayersLive=%v", got.Players, got.PlayersLive)
	}
	if got.TickLive {
		t.Fatal("TickLive must stay false — this core reports no TPS")
	}
	if got.TPS != 0 || got.MSPT != 0 {
		t.Fatalf("no tick stats means no numbers, got TPS=%v MSPT=%v", got.TPS, got.MSPT)
	}
}

// RCON down entirely: no list, no tick stats. The count is unknown, not zero —
// the idle monitor must fall back to its connection signal rather than read a
// fabricated empty server (ADR-0036 keeps the conns fallback for exactly this).
func TestCollectorDeadRCONLeavesPlayersUnknown(t *testing.T) {
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "s1", RconAddr: "x", ContainerName: "mc_s1", CPUQuota: 1, MemLimitMB: 2048}}
	}
	dial := func(string) (RCONConn, error) { return nil, fmt.Errorf("rcon down") }
	c := New(running, dial, 5, time.Minute)
	c.logf = func(string, ...any) {}
	c.SetStatsSource(func(context.Context, string) (lifecycle.ContainerStats, error) {
		return lifecycle.ContainerStats{CPUUsageNanos: 1_000_000, MemUsageBytes: 512 * 1024 * 1024}, nil
	})
	c.tick(context.Background())

	got, ok := c.Latest("s1")
	if !ok {
		t.Fatal("resource stats alone still make a sample")
	}
	if got.PlayersLive {
		t.Fatalf("dead RCON must leave the count unknown, got PlayersLive=true Players=%d", got.Players)
	}
}

func TestCollectorDialErrorNoSample(t *testing.T) {
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x"}} }
	dial := func(string) (RCONConn, error) { return nil, context.DeadlineExceeded }
	c := New(running, dial, 5, time.Minute)
	c.tick(context.Background())
	if _, ok := c.Latest("s1"); ok {
		t.Fatal("no sample expected on dial error")
	}
}

// A VELOCITY proxy (ADR-0050 §7) never publishes an RCON port at all (the
// itzg/mc-proxy image has none — provision.ImageProfile.NoRcon), so dialing
// it every tick would be a guaranteed-failing call for the life of the
// server. The collector must recognize the type and skip the dial entirely
// rather than let scrape() fail against it tick after tick — but per
// ADR-0050 §7, "RAM/CPU — docker stats" is still delivered for a proxy; only
// RCON/tick is absent. Players come from status-ping in phase 1d.
func TestCollectorSkipsRCONForProxyType(t *testing.T) {
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "p1", Type: "VELOCITY", RconAddr: "x", ContainerName: "mc_p1", CPUQuota: 1, MemLimitMB: 512}}
	}
	dialCalls := 0
	dial := func(string) (RCONConn, error) {
		dialCalls++
		return nil, fmt.Errorf("should never be called for a proxy")
	}
	c := New(running, dial, 5, time.Minute)
	c.SetStatsSource(func(context.Context, string) (lifecycle.ContainerStats, error) {
		return lifecycle.ContainerStats{CPUUsageNanos: 1_000_000, MemUsageBytes: 256 * 1024 * 1024}, nil
	})
	c.tick(context.Background())
	if dialCalls != 0 {
		t.Fatalf("dialCalls = %d, want 0 — proxy servers must never be RCON-dialed", dialCalls)
	}
	got, ok := c.Latest("p1")
	if !ok {
		t.Fatal("a proxy still gets Docker resource stats (ADR-0050 §7) — sample must not be absent")
	}
	if got.TickLive {
		t.Fatal("VELOCITY has no RCON at all — TickLive must stay false")
	}
	if got.MemLimitMB <= 0 {
		t.Fatalf("resource stats must have been collected: MemLimitMB=%v", got.MemLimitMB)
	}
}

const forgeTPSOut = "Dim minecraft:overworld (minecraft:overworld): Mean tick time: 1.969 ms. Mean TPS: 20.000\n" +
	"Overall: Mean tick time: 2.500 ms. Mean TPS: 19.500"

// A Forge server has no /tps but answers `forge tps` — the collector must fall
// back instead of reporting honest-empty forever on the most popular modded core.
func TestCollectorForgeFallback(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"tps":       "Unknown or incomplete command, see below for error",
		"forge tps": forgeTPSOut,
		"list":      "There are 2 of a max of 20 players online:",
	}}
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x"}} }
	c := New(running, func(string) (RCONConn, error) { return conn, nil }, 5, time.Minute)
	c.tick(context.Background())
	got, ok := c.Latest("s1")
	if !ok || got.TPS != 19.5 || got.MSPT != 2.5 || got.Players != 2 {
		t.Fatalf("sample = %+v ok=%v", got, ok)
	}
}

func TestCollectorNeoForgeFallback(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"tps": "Unknown or incomplete command, see below for error",
		// real NeoForge 1.21.1 wire format (differs from Forge's)
		"neoforge tps": "Overworld: 20.000 TPS (0.161 ms/tick)\nOverall: 19.500 TPS (2.191 ms/tick)",
		"list":         "There are 0 of a max of 20 players online:",
	}}
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x"}} }
	c := New(running, func(string) (RCONConn, error) { return conn, nil }, 5, time.Minute)
	c.tick(context.Background())
	if got, ok := c.Latest("s1"); !ok || got.TPS != 19.5 {
		t.Fatalf("sample = %+v ok=%v", got, ok)
	}
}

// Steady state must not re-probe the Paper commands every tick on a Forge
// server: the working flavor is remembered and tried first.
func TestCollectorRemembersFlavor(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"tps":       "Unknown or incomplete command, see below for error",
		"forge tps": forgeTPSOut,
		"list":      "There are 0 of a max of 20 players online:",
	}}
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x"}} }
	c := New(running, func(string) (RCONConn, error) { return conn, nil }, 5, time.Minute)
	c.tick(context.Background())
	conn.calls = nil
	c.tick(context.Background())
	for _, cmd := range conn.calls {
		if cmd == "tps" {
			t.Fatalf("second tick re-probed paper flavor: calls = %q", conn.calls)
		}
	}
}

// Observability: scrape failures must be logged (the collector used to swallow
// every error silently — undiagnosable in prod), but only on state CHANGE so a
// persistently failing server doesn't flood the log every tick.
func TestCollectorLogsScrapeFailureOnceAndRecovery(t *testing.T) {
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x"}} }
	fail := true
	dial := func(addr string) (RCONConn, error) {
		if fail {
			return nil, context.DeadlineExceeded
		}
		return healthyDial(addr)
	}
	c := New(running, dial, 5, time.Minute)
	var lines []string
	c.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

	c.tick(context.Background())
	c.tick(context.Background()) // same failure — must not log a duplicate
	if len(lines) != 1 || !strings.Contains(lines[0], "s1") || !strings.Contains(lines[0], "dial") {
		t.Fatalf("after 2 failing ticks: lines = %q", lines)
	}

	fail = false
	c.tick(context.Background())
	if len(lines) != 2 || !strings.Contains(lines[1], "recovered") {
		t.Fatalf("after recovery: lines = %q", lines)
	}
	c.tick(context.Background()) // healthy steady-state — silent
	if len(lines) != 2 {
		t.Fatalf("healthy tick must not log: %q", lines)
	}
}

// A vanilla/Fabric core answers RCON but has no tick-stat command at all — the
// log line must name the failing stage so prod logs distinguish parse failures
// from dead RCON, and must mention every flavor we tried.
// "tick" is tried first in the unknown-type probe cascade (Task 3 reordered
// tickFlavors so the modern command goes first). Its "tick query" is missing
// from this fixture too, so parseTickQuery's own error ("tick loop not
// running") is what surfaces as the first — and therefore reported — failure:
// still names its own stage, just a different flavor's than before the reorder.
func TestCollectorLogsParseStage(t *testing.T) {
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x"}} }
	dial := func(string) (RCONConn, error) {
		return &fakeConn{resp: map[string]string{
			"tps": "Unknown command", "list": "There are 0 of a max of 20 players online:",
		}}, nil
	}
	c := New(running, dial, 5, time.Minute)
	var lines []string
	c.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	c.tick(context.Background())
	if len(lines) != 1 || !strings.Contains(lines[0], "tick loop not running") || !strings.Contains(lines[0], "no tick stats") {
		t.Fatalf("lines = %q", lines)
	}
}

func TestResourceStatsTwoTickCPUPercent(t *testing.T) {
	now := time.Unix(1000, 0)
	dial := func(string) (RCONConn, error) { return nil, fmt.Errorf("rcon down") } // RCON irrelevant here
	servers := []ServerAddr{{ID: "s1", ContainerName: "mc_s1", CPUQuota: 1.0, MemLimitMB: 4096}}

	// cpu grows 0.5 core-second per 1 wall-second → 50% of a 1.0-core quota.
	var cpu uint64 = 10_000_000_000
	stats := func(_ context.Context, _ string) (lifecycle.ContainerStats, error) {
		c := cpu
		cpu += 500_000_000 // +0.5e9 ns per call
		return lifecycle.ContainerStats{CPUUsageNanos: c, MemUsageBytes: 2 * 1024 * 1024 * 1024}, nil
	}

	c := New(func() []ServerAddr { return servers }, dial, 60, time.Hour)
	c.now = func() time.Time { return now }
	c.SetStatsSource(stats)

	c.tick(context.Background()) // first reading: CPU unknown, RAM present
	s1, ok := c.Latest("s1")
	if !ok {
		t.Fatal("want sample after first tick (resource-only)")
	}
	if s1.TickLive {
		t.Fatal("RCON down → TickLive must be false")
	}
	if s1.CPUPercent != -1 {
		t.Fatalf("first tick CPU must be unknown(-1), got %v", s1.CPUPercent)
	}
	if s1.MemLimitMB != 4096 || s1.MemUsedMB < 2047 || s1.MemUsedMB > 2049 {
		t.Fatalf("RAM wrong: used=%v limit=%v", s1.MemUsedMB, s1.MemLimitMB)
	}

	now = now.Add(time.Second) // 1s later
	c.tick(context.Background())
	s2, _ := c.Latest("s1")
	if s2.CPUPercent < 49.5 || s2.CPUPercent > 50.5 {
		t.Fatalf("want ~50%% CPU, got %v", s2.CPUPercent)
	}
}

func TestResourceStatsQuotaZeroNoPanic(t *testing.T) {
	now := time.Unix(1000, 0)
	dial := func(string) (RCONConn, error) { return nil, fmt.Errorf("rcon down") }
	servers := []ServerAddr{{ID: "s1", ContainerName: "mc_s1", CPUQuota: 0, MemLimitMB: 4096}}
	stats := func(_ context.Context, _ string) (lifecycle.ContainerStats, error) {
		return lifecycle.ContainerStats{CPUUsageNanos: 1_000_000_000, MemUsageBytes: 1 << 30}, nil
	}

	c := New(func() []ServerAddr { return servers }, dial, 60, time.Hour)
	c.now = func() time.Time { return now }
	c.SetStatsSource(stats)
	c.tick(context.Background())
	now = now.Add(time.Second)
	c.tick(context.Background()) // must not divide-by-zero panic
	s, ok := c.Latest("s1")
	if !ok || s.CPUPercent != -1 {
		t.Fatalf("quota 0 → CPU unknown, got ok=%v cpu=%v", ok, s.CPUPercent)
	}
}

// The heap exporter is a separate signal from RCON/docker stats: when a heap
// source is wired and the endpoint answers, the sample carries the two gauges
// converted to MB.
func TestScrapeFillsHeapWhenSourceSet(t *testing.T) {
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "s1", RconAddr: "127.0.0.1:26600", ContainerName: "mc_s1", HeapURL: "http://127.0.0.1:29601/metrics", MemLimitMB: 4096}}
	}
	c := New(running, healthyDial, 5, time.Minute)
	c.SetHeapSource(func(context.Context, string) (uint64, uint64, error) {
		return 2 << 30, 3 << 30, nil // 2 GiB used, 3 GiB max
	})
	c.tick(context.Background())
	s, ok := c.Latest("s1")
	if !ok {
		t.Fatal("no sample")
	}
	if s.HeapUsedMB != 2048 || s.HeapMaxMB != 3072 {
		t.Fatalf("heap = %v/%v MB, want 2048/3072", s.HeapUsedMB, s.HeapMaxMB)
	}
}

// A heap read failure (dead/unreachable exporter) must never drop or degrade
// the rest of the sample — RCON tick stats must survive it, and heap must
// stay honestly zero rather than fabricate a reading.
func TestScrapeKeepsSampleWhenHeapSourceFails(t *testing.T) {
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "s1", RconAddr: "127.0.0.1:26600", ContainerName: "mc_s1", HeapURL: "http://127.0.0.1:29601/metrics", MemLimitMB: 4096}}
	}
	c := New(running, healthyDial, 5, time.Minute)
	c.logf = func(string, ...any) {} // the heap failure line is asserted elsewhere
	c.SetHeapSource(func(context.Context, string) (uint64, uint64, error) {
		return 0, 0, errors.New("connection refused")
	})
	c.tick(context.Background())
	s, ok := c.Latest("s1")
	if !ok {
		t.Fatal("heap failure must not drop the whole sample")
	}
	if !s.TickLive || s.Players != 3 {
		t.Fatalf("RCON tick stats must survive a heap failure: %+v", s)
	}
	if s.HeapUsedMB != 0 || s.HeapMaxMB != 0 {
		t.Fatalf("heap must stay zero on failure, got %v/%v", s.HeapUsedMB, s.HeapMaxMB)
	}
}

// Heap failures must not trigger a false "recovered" log. Before this test's
// fix, fillHeap wrote its error into the SAME lastErr map that tick() reads
// via noteScrapeErr/noteScrapeOK for RCON/resource failures. On a server
// whose RCON is healthy but whose heap read keeps failing, scrape() returns
// rconErr == nil, so tick() calls noteScrapeOK every time — which saw the
// heap error as "previous state", deleted it, and logged "scrape recovered"
// right after logging the heap failure. That pair repeated on EVERY tick
// forever. This isn't a corner case: HeapURL is set for a server as soon as
// heap metrics are enabled on its node, but the javaagent only lands at that
// server's NEXT restart — so every not-yet-restarted server spams this pair
// until it restarts. Heap needs its own dedup state, independent of RCON's.
func TestHeapFailureDoesNotSpamRecoveredLog(t *testing.T) {
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "s1", RconAddr: "127.0.0.1:26600", HeapURL: "http://127.0.0.1:29601/metrics"}}
	}
	c := New(running, healthyDial, 5, time.Minute)
	var lines []string
	c.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	c.SetHeapSource(func(context.Context, string) (uint64, uint64, error) {
		return 0, 0, errors.New("connection refused")
	})

	c.tick(context.Background())
	c.tick(context.Background())
	c.tick(context.Background())

	if len(lines) != 1 {
		t.Fatalf("want exactly one log line (failure once, no recovered spam) across 3 ticks, got %q", lines)
	}
	if !strings.Contains(lines[0], "s1") || !strings.Contains(lines[0], "heap") {
		t.Fatalf("log line = %q, want it to name s1 and heap", lines[0])
	}
}

// The "nothing collected" gate must count a heap-only successful read as a
// signal in its own right: RCON down + no resource-stats source configured +
// heap ok must still produce a stored sample carrying the heap numbers,
// instead of silently discarding a valid reading.
func TestScrapeKeepsHeapOnlySampleWhenRCONAndResourceFail(t *testing.T) {
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "s1", RconAddr: "x", HeapURL: "http://127.0.0.1:29601/metrics"}}
	}
	dial := func(string) (RCONConn, error) { return nil, errors.New("rcon down") }
	c := New(running, dial, 5, time.Minute)
	c.logf = func(string, ...any) {}
	c.SetHeapSource(func(context.Context, string) (uint64, uint64, error) {
		return 2 << 30, 3 << 30, nil // 2 GiB used, 3 GiB max
	})
	c.tick(context.Background())

	s, ok := c.Latest("s1")
	if !ok {
		t.Fatal("heap-only success must still produce a stored sample")
	}
	if s.HeapUsedMB != 2048 || s.HeapMaxMB != 3072 {
		t.Fatalf("heap = %v/%v MB, want 2048/3072", s.HeapUsedMB, s.HeapMaxMB)
	}
	if s.TickLive || s.PlayersLive {
		t.Fatalf("RCON was down — TickLive/PlayersLive must stay false: %+v", s)
	}
}

// A PUMPKIN server is probed with ONLY its own command: the paper->forge->
// neoforge cascade is meaningless there, and extra Execs are noise in their
// RCON log. The fixture's coloring is real ANSI SGR (the `colored` crate,
// verified against pumpkin-util/src/text/{mod,color}.rs, pinned commit
// faf8c50) -- Pumpkin does NOT use Minecraft's `§` legacy color codes.
func TestCollectorPumpkinFlavor(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"tps":  "TPS: \x1b[92m19.9\x1b[0m MSPT: \x1b[92m3.40ms\x1b[0m",
		"list": "There are 2 of a max of 20 players online:",
	}}
	dial := func(addr string) (RCONConn, error) { return conn, nil }
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "pk", RconAddr: "127.0.0.1:26700", Type: "PUMPKIN"}}
	}
	c := New(running, dial, 5, time.Minute)
	c.tick(context.Background())

	got, ok := c.Latest("pk")
	if !ok || got.TPS != 19.9 || got.MSPT != 3.40 || got.Players != 2 {
		t.Fatalf("sample = %+v ok=%v", got, ok)
	}
	if !got.TickLive || !got.PlayersLive {
		t.Fatalf("pumpkin answers both list and tps: %+v", got)
	}
	// Exactly one tick command ("tps"), preceded by the player-count probe
	// ("list") that every core answers -- not a substring check for "forge",
	// which would pass even if the cascade fired at every non-matching flavor.
	want := []string{"list", "tps"}
	if len(conn.calls) != len(want) {
		t.Fatalf("calls = %v, want %v", conn.calls, want)
	}
	for i, w := range want {
		if conn.calls[i] != w {
			t.Fatalf("calls = %v, want %v", conn.calls, want)
		}
	}
}

// Honesty: a server that stops running must stop reporting metrics (eviction),
// and a sample older than staleness must not be reported as live.
func TestCollectorEvictionAndStaleness(t *testing.T) {
	servers := []ServerAddr{{ID: "s1", RconAddr: "127.0.0.1:26600"}}
	running := func() []ServerAddr { return servers }
	c := New(running, healthyDial, 5, 10*time.Second)
	c.tick(context.Background())
	if _, ok := c.Latest("s1"); !ok {
		t.Fatal("expected live sample after scrape")
	}
	// s1 hibernates -> not in the running set -> evicted on the next tick.
	servers = nil
	c.tick(context.Background())
	if _, ok := c.Latest("s1"); ok {
		t.Fatal("hibernated server must not report metrics (eviction)")
	}
	if len(c.Series("s1")) != 0 {
		t.Fatal("series must be cleared on eviction")
	}

	// Staleness gate: a fresh sample whose clock has advanced past staleness is not live.
	servers = []ServerAddr{{ID: "s2", RconAddr: "127.0.0.1:26601"}}
	running2 := func() []ServerAddr { return servers }
	c2 := New(running2, healthyDial, 5, 10*time.Second)
	c2.tick(context.Background())
	c2.now = func() time.Time { return time.Now().Add(time.Minute) } // advance past staleness
	if _, ok := c2.Latest("s2"); ok {
		t.Fatal("stale sample must not be reported as live")
	}
}

// A VANILLA/FABRIC server >=1.20.3 answers the vanilla `tick query`. TPS is not
// in that output at all (Task 3 removed the formula that used to fill it in from
// the mean tick time): the FIRST pass has no previous counter reading to measure
// from, so TPSSource must stay Unspecified even though MSPT/status arrive fine;
// only a SECOND pass, with a fresh gametime delta, produces a measured TPS. The
// panel and the public metrics endpoint must be able to tell that measurement
// apart from a core-reported one either way.
func TestCollectorVanillaTickQuery(t *testing.T) {
	for _, typ := range []string{"VANILLA", "FABRIC"} {
		conn := &fakeConn{resp: map[string]string{
			"tick query":          rawTickRunning,
			"list":                "There are 2 of a max of 20 players online: a, b",
			"time query gametime": "The time is 1000",
		}}
		running := func() []ServerAddr {
			return []ServerAddr{{ID: "v1", RconAddr: "x", Type: typ}}
		}
		dial := func(string) (RCONConn, error) { return conn, nil }
		c := New(running, dial, 5, time.Minute)
		c.pollInterval = 5 * time.Second
		start := time.Now()
		c.now = func() time.Time { return start }
		c.tick(context.Background())

		got, ok := c.Latest("v1")
		if !ok || !got.TickLive {
			t.Fatalf("%s: sample = %+v ok=%v", typ, got, ok)
		}
		if got.MSPT != 0.2 {
			t.Errorf("%s: MSPT = %v, want the measured 0.2", typ, got.MSPT)
		}
		if got.TPSSource != TPSSourceUnspecified {
			t.Errorf("%s: first pass has no previous counter reading; TPSSource must be Unspecified, got %v", typ, got.TPSSource)
		}
		if got.Players != 2 {
			t.Errorf("%s: Players = %d, want 2", typ, got.Players)
		}

		// Second pass, 5s later: 100 ticks elapsed == exactly the 20 TPS target.
		conn.resp["time query gametime"] = "The time is 1100"
		conn.calls = nil
		c.now = func() time.Time { return start.Add(5 * time.Second) }
		c.tick(context.Background())

		got, ok = c.Latest("v1")
		if !ok {
			t.Fatalf("%s: second pass sample missing", typ)
		}
		if got.TPS != 20 {
			t.Errorf("%s: TPS = %v, want 20 (measured: 100 ticks / 5s)", typ, got.TPS)
		}
		if got.TPSSource != TPSSourceMeasured {
			t.Errorf("%s: TPSSource = %v, want measured — this loop covers VANILLA/FABRIC, which answer `tick query` and print no achieved rate", typ, got.TPSSource)
		}
		// Routing by core, not a probe cascade: exactly `list` + `tick query` +
		// the gametime read (only reached because HasTPS was false for `tick`).
		if len(conn.calls) != 3 || conn.calls[0] != "list" || conn.calls[1] != "tick query" || conn.calls[2] != "time query gametime" {
			t.Errorf("%s: calls = %v, want [list tick query time query gametime]", typ, conn.calls)
		}
	}
}

// MSPT and TPS are two independent measurements now (Task 3 removed the formula
// that used to derive one from the other): a mean tick time over the 50ms budget
// (measured directly, unaffected by this change) is reported alongside an
// actually slow measured rate on the world counter, not a number computed from it.
func TestCollectorMeasuredTPSFromSlowTicks(t *testing.T) {
	raw := "The game is running normallyTarget tick rate: 20.0 per second.\n" +
		"\x1b[0mAverage time per tick: 100.0ms (Target: 50.0ms)Percentiles: P50: 98.0ms P95: 120.0ms P99: 140.0ms, sample: 100"
	conn := &fakeConn{resp: map[string]string{
		"tick query":          raw,
		"list":                "There are 0 of a max of 20 players online:",
		"time query gametime": "The time is 1000",
	}}
	running := func() []ServerAddr { return []ServerAddr{{ID: "slow", RconAddr: "x", Type: "VANILLA"}} }
	dial := func(string) (RCONConn, error) { return conn, nil }
	c := New(running, dial, 5, time.Minute)
	c.pollInterval = 5 * time.Second
	start := time.Now()
	c.now = func() time.Time { return start }
	c.tick(context.Background())

	got, _ := c.Latest("slow")
	if got.MSPT != 100 {
		t.Errorf("MSPT = %v, want 100 (direct measurement)", got.MSPT)
	}

	// 50 ticks over 5s = 10 TPS actually measured — matches a loop that cannot
	// keep up with its 50ms budget, but this time from the counter, not a formula.
	conn.resp["time query gametime"] = "The time is 1050"
	c.now = func() time.Time { return start.Add(5 * time.Second) }
	c.tick(context.Background())

	got, _ = c.Latest("slow")
	if got.TPS < 9.9 || got.TPS > 10.1 {
		t.Errorf("TPS = %v, want ~10 (measured: 50 ticks / 5s)", got.TPS)
	}
	if got.TPSSource != TPSSourceMeasured {
		t.Errorf("TPSSource = %v, want measured", got.TPSSource)
	}
}

// A target the owner lowered with `tick rate 10` caps the MEASURED TPS too: the
// rate tracker treats a slight overshoot (within tolerance of the configured
// target) as rounding noise and clamps it, exactly as it would for any core —
// the loop cannot really exceed its own configured rate.
func TestCollectorMeasuredTPSCappedByTarget(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"tick query":          rawTickRate10,
		"list":                "There are 0 of a max of 20 players online:",
		"time query gametime": "The time is 1000",
	}}
	running := func() []ServerAddr { return []ServerAddr{{ID: "slowrate", RconAddr: "x", Type: "FABRIC"}} }
	dial := func(string) (RCONConn, error) { return conn, nil }
	c := New(running, dial, 5, time.Minute)
	c.pollInterval = 10 * time.Second
	start := time.Now()
	c.now = func() time.Time { return start }
	c.tick(context.Background())

	// 101 ticks / 10s = 10.1 TPS: just over the target of 10, within the rate
	// tracker's overshoot tolerance, so it must clamp to the target — not report
	// 322 (1000/3.1ms), and not the raw 10.1 either.
	conn.resp["time query gametime"] = "The time is 1101"
	c.now = func() time.Time { return start.Add(10 * time.Second) }
	c.tick(context.Background())

	got, _ := c.Latest("slowrate")
	if got.TPS != 10 {
		t.Errorf("TPS = %v, want 10 (target caps a within-tolerance overshoot)", got.TPS)
	}
	if got.TPSSource != TPSSourceMeasured {
		t.Errorf("TPSSource = %v, want measured", got.TPSSource)
	}
}

// A frozen server keeps printing pre-freeze timings. Tick stats must go
// honest-empty while the player count — an independent signal (ADR-0048) —
// survives.
func TestCollectorFrozenServerReportsNoTickStats(t *testing.T) {
	running := func() []ServerAddr { return []ServerAddr{{ID: "frozen", RconAddr: "x", Type: "VANILLA"}} }
	dial := func(string) (RCONConn, error) {
		return &fakeConn{resp: map[string]string{
			"tick query": rawTickFrozen,
			"list":       "There are 4 of a max of 20 players online: a, b, c, d",
		}}, nil
	}
	c := New(running, dial, 5, time.Minute)
	c.logf = func(string, ...any) {}
	c.tick(context.Background())

	got, ok := c.Latest("frozen")
	if !ok {
		t.Fatal("want a sample: the player count is still real")
	}
	if got.TickLive || got.TPS != 0 || got.MSPT != 0 {
		t.Errorf("frozen tick loop must yield no tick stats: %+v", got)
	}
	if got.Players != 4 || !got.PlayersLive {
		t.Errorf("player count must survive: Players=%d live=%v", got.Players, got.PlayersLive)
	}
}

// A Paper server with no readable version is guessed tick-capable
// (tickCommandAvailable treats an absent/unreadable version as "not evidence of
// absence") — but this fixture only answers the pre-1.20.3 /tps+/mspt commands,
// so the guess fails and tickStats must fall back to Paper's own legacy flavor
// (legacyFlavor) instead of leaving the server honest-empty. Either way, a core
// that reports its own TPS must be marked Core, never Measured.
func TestCollectorPaperFallsBackToOwnFlavorAndIsCoreSourced(t *testing.T) {
	running := func() []ServerAddr { return []ServerAddr{{ID: "p1", RconAddr: "x", Type: "PAPER"}} }
	c := New(running, healthyDial, 5, time.Minute)
	c.tick(context.Background())
	got, _ := c.Latest("p1")
	if !got.TickLive || got.TPSSource != TPSSourceCore {
		t.Errorf("Paper reports its own TPS (via the legacy fallback here): %+v", got)
	}
	if got.TPS != 19.8 || got.MSPT != 2.50 {
		t.Errorf("the fallback must carry the paper flavor's real numbers: %+v", got)
	}
}

// HasTPSReading is the one predicate every consumer must use to decide
// whether a Sample's TPS is an actual measurement — TickLive/live alone is
// NOT enough, since the `tick` flavor sets TickLive as soon as MSPT/status
// land, before rateTracker ever produces a rate.
func TestSampleHasTPSReading(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  TPSSource
		want bool
	}{
		{"unspecified", TPSSourceUnspecified, false},
		{"core", TPSSourceCore, true},
		{"measured", TPSSourceMeasured, true},
		// The case that decides allow-list vs block-list, and the only one that
		// can tell them apart. A future TPSSource must default to "no reading"
		// — the direction that renders an em-dash rather than a number nobody
		// verified — matching web/lib/tps.ts's hasTPSReading and
		// internal/discordbot/render.go's pb-enum twin, both of which are
		// allow-lists. `!= TPSSourceUnspecified` returns true here.
		{"a source this build does not know", TPSSource(99), false},
	} {
		s := Sample{TPSSource: tc.src}
		if got := s.HasTPSReading(); got != tc.want {
			t.Errorf("%s: HasTPSReading() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Paper is routed to the vanilla `tick` flavor from 1.20.3 so that every Java
// core answers one command with one parser; below the floor it keeps /tps+/mspt.
func TestFlavorRoutingByVersion(t *testing.T) {
	cases := []struct{ typ, version, want string }{
		{"PAPER", "1.21.11", "tick"},
		{"PAPER", "26.2", "tick"},    // year-style versions sort above the floor
		{"PAPER", "LATEST", "tick"},  // unreadable version is not evidence of absence
		{"PAPER", "1.20.1", "paper"}, // below the floor: no /tick command
		{"PURPUR", "1.21.11", "tick"},
		{"FABRIC", "1.21.11", "tick"},
		{"VANILLA", "1.19.4", ""},    // no tick stats at all below 1.20.3
		{"FORGE", "1.20.1", "forge"}, // two of these are live in the fleet
		{"NEOFORGE", "1.21.1", "neoforge"},
		{"PUMPKIN", "LATEST", "pumpkin"},
	}
	for _, c := range cases {
		if got := flavorFor(c.typ, c.version); got != c.want {
			t.Errorf("flavorFor(%q,%q) = %q, want %q", c.typ, c.version, got, c.want)
		}
	}
	// The half flavorFor's string cannot express, and the half tickStats acts
	// on: an empty flavor from a RECOGNIZED core is a settled answer, while an
	// empty flavor from an unrecognized one is the probe cascade's cue.
	for _, c := range []struct {
		typ, version string
		want         bool
	}{
		{"VANILLA", "1.19.4", true},
		{"PAPER", "1.20.1", true},
		{"", "1.21.11", false},
		{"SOMETHING_NEW", "1.21.11", false},
	} {
		if _, got := tickFlavorFor(c.typ, c.version); got != c.want {
			t.Errorf("tickFlavorFor(%q,%q) known = %v, want %v", c.typ, c.version, got, c.want)
		}
	}
}

// PaperFamily is version-independent, unlike flavorFor: from 1.20.3
// Paper/Purpur share the "tick" flavor string with Vanilla/Fabric, so only
// the core type (not the flavor routing) can still tell them apart — this
// is the predicate internal/diagnose's content probe gates its Paper-only
// census commands on.
func TestPaperFamily(t *testing.T) {
	for _, tc := range []struct {
		typ  string
		want bool
	}{
		{"PAPER", true},
		{"PURPUR", true},
		{"paper", true}, // case-insensitive, like every other core switch here
		{"VANILLA", false},
		{"FABRIC", false},
		{"FORGE", false},
		{"NEOFORGE", false},
		{"PUMPKIN", false},
		{"", false},
	} {
		if got := PaperFamily(tc.typ); got != tc.want {
			t.Errorf("PaperFamily(%q) = %v, want %v", tc.typ, got, tc.want)
		}
	}
}

// A recognized core with no tick command at this version must cost ZERO RCON
// round trips, not a four-command probe.
//
// tickFlavors is only for cores we cannot identify. Vanilla/Fabric below 1.20.3
// ARE identified — the answer is "there is no such command" — but the empty
// flavor introduced with the version floor looked exactly like "unknown core"
// to tickStats, so every poll ran `tick query`, `tps`, `forge tps` and
// `neoforge tps` on the server's own main thread, none of which can succeed and
// none of which is therefore ever memoized in c.flavor. Before this branch the
// same server cost ONE failing command (develop's flavorForType returned "tick"
// for Vanilla/Fabric at every version), so this was a 1→4 regression on a
// latency-sensitive thread.
func TestBelowFloorVanillaProbesNothing(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{}}
	c := New(func() []ServerAddr { return nil }, func(string) (RCONConn, error) { return conn, nil }, 60, time.Minute)

	if _, err := c.tickStats("s1", "VANILLA", "1.19.4", conn); !errors.Is(err, errNoTickCommand) {
		t.Fatalf("tickStats err = %v, want errNoTickCommand", err)
	}
	if len(conn.calls) != 0 {
		t.Errorf("below-floor VANILLA issued %d RCON commands (%v), want 0", len(conn.calls), conn.calls)
	}

	// The counter-check: an UNRECOGNIZED core must still probe, or this fix
	// would have closed the cascade for the one case it exists to serve.
	probe := &fakeConn{resp: map[string]string{}}
	if _, err := c.tickStats("s2", "", "1.21.11", probe); err == nil {
		t.Fatal("unknown core: want an error when no flavor answers")
	}
	if len(probe.calls) != len(tickFlavors) {
		t.Errorf("unknown core issued %d commands (%v), want the %d-flavor probe", len(probe.calls), probe.calls, len(tickFlavors))
	}
}

// The measured rate must reach the sample, and the sample must say where the
// number came from — a consumer that cannot tell a measurement from a core
// counter is being handed a claim it cannot check.
func TestScrapeFillsMeasuredTPS(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"list":                "There are 2 of a max of 20 players online: a, b",
		"tick query":          tickFabricRunning,
		"time query gametime": "The time is 1000",
	}}
	c := New(func() []ServerAddr { return nil }, func(string) (RCONConn, error) { return conn, nil }, 60, time.Minute)
	c.pollInterval = 5 * time.Second

	sv := ServerAddr{ID: "s1", Type: "FABRIC", Version: "1.21.11", RconAddr: "x"}

	var first Sample
	if err := c.scrapeRCON(sv, &first); err != nil {
		t.Fatalf("first scrape: %v", err)
	}
	if first.TPSSource != TPSSourceUnspecified {
		t.Fatal("first pass has no previous counter reading; TPS must be absent")
	}
	if !first.TickLive || first.MSPT != 48.9 || first.MSPTp95 != 51.7 || first.TickStatus != "running" {
		t.Fatalf("tick stats must land on the first pass anyway: %+v", first)
	}

	conn.resp["time query gametime"] = "The time is 1088" // 88 ticks
	c.now = func() time.Time { return time.Now().Add(5 * time.Second) }

	var second Sample
	if err := c.scrapeRCON(sv, &second); err != nil {
		t.Fatalf("second scrape: %v", err)
	}
	if second.TPSSource != TPSSourceMeasured {
		t.Fatalf("TPSSource = %v, want measured", second.TPSSource)
	}
	if second.TPS < 17.5 || second.TPS > 17.7 {
		t.Fatalf("TPS = %v, want ~17.6 (88 ticks / 5s) — NOT 20.0 from a 48.9ms mean", second.TPS)
	}
	if second.TargetTPS != 20 {
		t.Fatalf("TargetTPS = %v, want 20", second.TargetTPS)
	}
}

// A core that has the `tick` command but fails to answer `time query gametime`
// (RCON hiccup, permission issue, whatever) must not go silently unnoticed the
// way it used to (the two failure branches used to `return nil`, discarding the
// error before it ever reached noteScrapeErr — a server stuck on this failure
// sat without TPS AND without a single log line about why, forever). The
// failure must (1) be logged, and (2) NOT roll back what scrapeRCON already
// wrote into the sample: MSPT/status/players survive, only TPS stays honestly
// absent.
func TestCollectorGametimeExecFailureIsLoggedAndKeepsMSPT(t *testing.T) {
	conn := &fakeConn{
		resp: map[string]string{
			"tick query": tickFabricRunning,
			"list":       "There are 2 of a max of 20 players online: a, b",
		},
		errs: map[string]error{
			"time query gametime": errors.New("rcon timeout"),
		},
	}
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x", Type: "FABRIC"}} }
	dial := func(string) (RCONConn, error) { return conn, nil }
	c := New(running, dial, 5, time.Minute)
	var lines []string
	c.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	c.tick(context.Background())

	got, ok := c.Latest("s1")
	if !ok {
		t.Fatal("want a sample: MSPT/players are real even though gametime failed")
	}
	if !got.TickLive || got.MSPT != 48.9 {
		t.Errorf("MSPT/TickLive must survive a gametime failure: %+v", got)
	}
	if got.TPSSource != TPSSourceUnspecified || got.TPS != 0 {
		t.Errorf("TPS must stay honestly absent, not fabricated: %+v", got)
	}
	if got.Players != 2 || !got.PlayersLive {
		t.Errorf("player count must survive too: %+v", got)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "gametime") {
		t.Fatalf("a gametime failure must be logged exactly once, got lines = %q", lines)
	}
}

// The sibling failure mode: `time query gametime` answers (no RCON-level
// error), but the response can't be parsed (garbage, a truncated line, or —
// as simulated here by simply not mapping the command — an empty string).
// This is a DIFFERENT return statement in scrapeRCON than the Exec failure
// above (parseGameTime's error vs conn.Exec's), and it used to be swallowed
// the same way; both must independently surface as a logged, non-fatal error.
func TestCollectorGametimeParseFailureIsLoggedAndKeepsMSPT(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"tick query": tickFabricRunning,
		"list":       "There are 1 of a max of 20 players online: a",
		// no "time query gametime" entry: Exec succeeds with "", parseGameTime
		// then fails on that empty string — the OTHER failure branch.
	}}
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x", Type: "FABRIC"}} }
	dial := func(string) (RCONConn, error) { return conn, nil }
	c := New(running, dial, 5, time.Minute)
	var lines []string
	c.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	c.tick(context.Background())

	got, ok := c.Latest("s1")
	if !ok {
		t.Fatal("want a sample: MSPT/players are real even though gametime failed to parse")
	}
	if !got.TickLive || got.MSPT != 48.9 {
		t.Errorf("MSPT/TickLive must survive a gametime parse failure: %+v", got)
	}
	if got.TPSSource != TPSSourceUnspecified || got.TPS != 0 {
		t.Errorf("TPS must stay honestly absent, not fabricated: %+v", got)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "gametime") {
		t.Fatalf("a gametime parse failure must be logged exactly once, got lines = %q", lines)
	}
}

// Below Minecraft 1.20.3 the `tick` command does not exist, so a VANILLA/FABRIC
// server there stays honest-empty — and costs exactly ONE failing command per
// tick, not the three the old blind cascade burned (paper → forge → neoforge,
// none of which can ever answer on those cores). The player count, an independent
// signal (ADR-0048), still lands.
func TestCollectorPre1203VanillaStaysHonestEmpty(t *testing.T) {
	var conn *fakeConn
	running := func() []ServerAddr { return []ServerAddr{{ID: "old", RconAddr: "x", Type: "VANILLA"}} }
	dial := func(string) (RCONConn, error) {
		conn = &fakeConn{resp: map[string]string{
			"tick query": "Unknown or incomplete command, see below for errortick query<--[HERE]",
			"list":       "There are 1 of a max of 20 players online: a",
		}}
		return conn, nil
	}
	c := New(running, dial, 5, time.Minute)
	c.logf = func(string, ...any) {}
	c.tick(context.Background())

	got, ok := c.Latest("old")
	if !ok {
		t.Fatal("want a sample: the player count is real even with no tick stats")
	}
	if got.TickLive || got.TPS != 0 || got.MSPT != 0 || got.TPSSource != TPSSourceUnspecified {
		t.Errorf("no tick command must mean no numbers and no TPS source: %+v", got)
	}
	if got.Players != 1 || !got.PlayersLive {
		t.Errorf("player count must survive: Players=%d live=%v", got.Players, got.PlayersLive)
	}
	if len(conn.calls) != 2 || conn.calls[1] != "tick query" {
		t.Errorf("calls = %v, want exactly [list tick query] — no probe cascade", conn.calls)
	}
}

// End to end for the case that matters: a lagging Vanilla/Fabric server reports
// its lagging status and a mean tick over its 50ms budget on the FIRST pass
// (TickLive must not go honest-empty just because it's struggling — that was the
// first version of the status gate's bug, see rawTickLagging), and a SECOND pass
// with a matching gametime delta produces the measured (not target-pinned) rate.
func TestCollectorMeasuredTPSWhenLagging(t *testing.T) {
	conn := &fakeConn{resp: map[string]string{
		"tick query":          rawTickLagging,
		"list":                "There are 3 of a max of 20 players online: a, b, c",
		"time query gametime": "The time is 1000",
	}}
	running := func() []ServerAddr { return []ServerAddr{{ID: "lag", RconAddr: "x", Type: "FABRIC"}} }
	dial := func(string) (RCONConn, error) { return conn, nil }
	c := New(running, dial, 5, time.Minute)
	c.pollInterval = 5 * time.Second
	start := time.Now()
	c.now = func() time.Time { return start }
	c.tick(context.Background())

	got, ok := c.Latest("lag")
	if !ok || !got.TickLive {
		t.Fatalf("a lagging server must keep reporting: %+v ok=%v", got, ok)
	}
	if got.MSPT != 66 {
		t.Errorf("MSPT = %v, want the measured 66", got.MSPT)
	}
	if got.TickStatus != "lagging" {
		t.Errorf("TickStatus = %q, want lagging", got.TickStatus)
	}

	// 76 ticks / 5s = 15.2, the real slow rate this loop is achieving.
	conn.resp["time query gametime"] = "The time is 1076"
	c.now = func() time.Time { return start.Add(5 * time.Second) }
	c.tick(context.Background())

	got, ok = c.Latest("lag")
	if !ok {
		t.Fatal("second pass sample missing")
	}
	if want := 76.0 / 5.0; got.TPS < want-0.01 || got.TPS > want+0.01 {
		t.Errorf("TPS = %v, want ~%.2f (measured: 76 ticks / 5s), not the 20.0 target", got.TPS, want)
	}
	if got.TPSSource != TPSSourceMeasured || got.Players != 3 {
		t.Errorf("source/players wrong: TPSSource=%v Players=%d", got.TPSSource, got.Players)
	}
}

// One unresponsive server must not cost its healthy neighbours their samples.
//
// tick's budget is statsInterval (5s in prod, and the config comment pins the
// ceiling at 5.4s), while a single dial is allowed 3s. Scraped serially, one
// server whose RCON never answers therefore eats most of the node's budget and
// every server behind it in the slice goes unsampled — its sample ages past
// staleness (3 x statsInterval) and the panel reports an honest empty state for
// a server that is perfectly healthy. Degrading the metric we sell because of
// an unrelated sick neighbour is the failure this test pins.
//
// Deterministic on purpose: no wall-clock thresholds. The hung server blocks
// until the test releases it, and the test only requires that the healthy ones
// were sampled while it was still blocked.
func TestCollectorTickIsolatesAHungServer(t *testing.T) {
	release := make(chan struct{})
	defer close(release) // never leak the scrape goroutine, even on failure

	// The hung server is FIRST: under a serial loop everything after it waits.
	running := func() []ServerAddr {
		return []ServerAddr{
			{ID: "hung", RconAddr: "hung:26600"},
			{ID: "h1", RconAddr: "h1:26600"},
			{ID: "h2", RconAddr: "h2:26600"},
			{ID: "h3", RconAddr: "h3:26600"},
		}
	}
	dial := func(addr string) (RCONConn, error) {
		if strings.HasPrefix(addr, "hung:") {
			<-release
			return nil, errors.New("rcon dial timeout")
		}
		return healthyDial(addr)
	}

	c := New(running, dial, 5, time.Minute)
	done := make(chan struct{})
	go func() { defer close(done); c.tick(context.Background()) }()

	// Wait for the healthy servers to be sampled while "hung" is still blocked.
	deadline := time.After(2 * time.Second)
	for {
		n := 0
		for _, id := range []string{"h1", "h2", "h3"} {
			if _, ok := c.Latest(id); ok {
				n++
			}
		}
		if n == 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("only %d/3 healthy servers sampled while one server was hung: "+
				"a single unresponsive server is starving the rest of the node", n)
		case <-done:
			t.Fatal("tick finished before the hung server was released")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// Concurrency is bounded. The ceiling is not about RCON — parallel scrapes talk
// to different game servers — but about the shared docker daemon behind
// fillResource's statsFn. An unbounded fan-out would hand dockerd one request
// per running server at once, every statsInterval.
func TestCollectorTickCapsConcurrentScrapes(t *testing.T) {
	const servers = 24

	var mu sync.Mutex
	inFlight, peak := 0, 0

	running := func() []ServerAddr {
		out := make([]ServerAddr, 0, servers)
		for i := 0; i < servers; i++ {
			out = append(out, ServerAddr{ID: fmt.Sprintf("s%d", i), RconAddr: fmt.Sprintf("s%d:26600", i)})
		}
		return out
	}
	dial := func(addr string) (RCONConn, error) {
		mu.Lock()
		inFlight++
		if inFlight > peak {
			peak = inFlight
		}
		mu.Unlock()
		// Hold the slot long enough that a missing cap shows up as a high peak.
		time.Sleep(30 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		return healthyDial(addr)
	}

	// The cap can only be observed if the fleet is bigger than it. Asserting
	// "peak <= scrapeWorkers" alone would be vacuous: raising the constant would
	// raise the bar with it, so the test would keep passing for an effectively
	// unbounded fan-out. Fail loudly instead — whoever raises the cap has to
	// raise this fleet too, deliberately.
	if servers <= scrapeWorkers {
		t.Fatalf("scrapeWorkers = %d is not a bound at a fleet of %d: this test cannot "+
			"observe a cap it never reaches — raise the fleet size", scrapeWorkers, servers)
	}

	c := New(running, dial, 5, time.Minute)
	c.tick(context.Background())

	mu.Lock()
	got := peak
	mu.Unlock()
	if got > scrapeWorkers {
		t.Fatalf("peak concurrent scrapes = %d, want <= %d", got, scrapeWorkers)
	}
	if got != scrapeWorkers {
		t.Fatalf("peak concurrent scrapes = %d, want exactly %d: with %d servers queued "+
			"the pool should saturate", got, scrapeWorkers, servers)
	}
}

// lowTPSDial answers exactly like healthyDial except TPS is below
// TPSAlarmThreshold — enough, after three samples, to fire DipDown.
func lowTPSDial(string) (RCONConn, error) {
	return &fakeConn{resp: map[string]string{
		"tps":  "§6TPS from last 1m, 5m, 15m: §c12.0, §a20, §a20",
		"mspt": "§a2.50§7/§a4.0§7/§a9.0",
		"list": "There are 3 of a max of 20 players online:",
	}}, nil
}

// TestCollectorFeedsDipDetectorUnderSameGateAsAlerter: lag-diagnostics Task
// 10 (design doc §5) feeds a SECOND DipDetector instance — independent of
// the Alerter's own private one, which only ever acts when a webhook is
// configured — under the exact same gate the alerter itself is fed under
// (sample.TickLive && sample.HasTPSReading()), so an auto-snapshot sees
// every dip regardless of Discord config.
func TestCollectorFeedsDipDetectorUnderSameGateAsAlerter(t *testing.T) {
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x"}} }
	c := New(running, lowTPSDial, 5, time.Minute)
	d := NewDipDetector()
	var dipped []string
	c.SetDipDetector(d, func(serverID string) { dipped = append(dipped, serverID) })

	c.tick(context.Background())
	c.tick(context.Background())
	if len(dipped) != 0 {
		t.Fatalf("dipped after 2 low samples = %v, want none — DipDetector needs 3", dipped)
	}
	c.tick(context.Background())
	if len(dipped) != 1 || dipped[0] != "s1" {
		t.Fatalf("dipped = %v, want exactly [s1] on the third consecutive low sample", dipped)
	}
}

// TestCollectorDipDetectorNilSafe: SetDipDetector is never called in some
// deployments (or not yet, in main.go's own bring-up order) — the collector
// must not panic feeding a nil detector. Unlike Alerter, DipDetector's own
// Observe/Evict are not nil-receiver-safe (they lock a map field), so this
// guards the collector's OWN nil check, not DipDetector's.
func TestCollectorDipDetectorNilSafe(t *testing.T) {
	running := func() []ServerAddr { return []ServerAddr{{ID: "s1", RconAddr: "x"}} }
	c := New(running, lowTPSDial, 5, time.Minute)
	c.tick(context.Background()) // dipDetector is nil — must not panic
	if _, ok := c.Latest("s1"); !ok {
		t.Fatal("expected a sample even with no dip detector wired")
	}
}

// TestCollectorEvictsDipDetectorAlongsideAlerter: DipDetector.Evict must run
// at the exact same point as alerter.Evict (tick, after every scrape has
// landed) — a server that stops running must start a FRESH streak on its
// next dip, not resume a stale one carried across the gap (mirrors the
// collector's own metric eviction).
func TestCollectorEvictsDipDetectorAlongsideAlerter(t *testing.T) {
	servers := []ServerAddr{{ID: "s1", RconAddr: "x"}}
	running := func() []ServerAddr { return servers }
	c := New(running, healthyDial, 5, 10*time.Second)
	d := NewDipDetector()
	c.SetDipDetector(d, nil)

	low := Sample{TPS: 10, TPSSource: TPSSourceMeasured}
	d.Observe("s1", low)
	d.Observe("s1", low) // two lows recorded; a third would fire DipDown

	servers = nil // s1 no longer running
	c.tick(context.Background())

	if got := d.Observe("s1", low); got == DipDown {
		t.Fatal("dip fired on what should be a fresh streak — the collector never called DipDetector.Evict")
	}
}

// testNow is the instant these tests seed samples at. The collector's clock is
// pinned to it because Contention applies a staleness gate: with a wall clock,
// a sample stamped time.Unix(1001, 0) is decades stale and every Contention
// test would pass or fail for the wrong reason.
var testNow = time.Unix(1001, 0)

// newTestCollector builds a collector over a fixed running set with RCON
// disabled, for tests that only care about the Docker-stats half of a scrape.
// The addrs are seeded as the last resolved set too, so Contention can resolve
// quotas for tests that seed samples directly instead of scraping.
func newTestCollector(t *testing.T, addrs []ServerAddr) *Collector {
	t.Helper()
	c := New(func() []ServerAddr { return addrs }, func(string) (RCONConn, error) {
		return nil, fmt.Errorf("rcon disabled in test")
	}, 60, time.Hour)
	c.logf = func(string, ...any) {}
	c.now = func() time.Time { return testNow }
	c.rememberAddrs(addrs)
	return c
}

// scrapeOnceForTest runs exactly one tick with the clock pinned to at, which is
// what a CPU/throttle delta is measured against.
func (c *Collector) scrapeOnceForTest(at time.Time) {
	c.now = func() time.Time { return at }
	c.tick(context.Background())
}

func TestThrottlePctFromConsecutiveReadings(t *testing.T) {
	c := newTestCollector(t, []ServerAddr{{ID: "a", ContainerName: "mc_a", CPUQuota: 2.0, MemLimitMB: 8192}})
	readings := []lifecycle.ContainerStats{
		{CPUUsageNanos: 0, MemUsageBytes: 1 << 30, Throttle: lifecycle.Throttling{Periods: 100, ThrottledPeriods: 0, Known: true}},
		{CPUUsageNanos: 1e9, MemUsageBytes: 1 << 30, Throttle: lifecycle.Throttling{Periods: 200, ThrottledPeriods: 10, Known: true}},
	}
	i := 0
	c.SetStatsSource(func(ctx context.Context, name string) (lifecycle.ContainerStats, error) {
		st := readings[i]
		if i < len(readings)-1 {
			i++
		}
		return st, nil
	})
	c.scrapeOnceForTest(time.Unix(1000, 0))
	s, _ := c.Latest("a")
	if s.ThrottlePct != -1 {
		t.Fatalf("first reading must be unknown, got %v", s.ThrottlePct)
	}
	c.scrapeOnceForTest(time.Unix(1001, 0))
	s, _ = c.Latest("a")
	if s.ThrottlePct != 10 {
		t.Fatalf("throttle = %v, want 10 (Δ10/Δ100)", s.ThrottlePct)
	}
	if s.CPUPercent != 50 { // 1 core-second over 1 s wall against quota 2.0 = 50 %
		t.Fatalf("cpu%% = %v, want 50", s.CPUPercent)
	}
}

func TestContentionSumsCoresAndMaxThrottle(t *testing.T) {
	c := newTestCollector(t, []ServerAddr{
		{ID: "a", ContainerName: "mc_a", CPUQuota: 2.0, MemLimitMB: 8192},
		{ID: "b", ContainerName: "mc_b", CPUQuota: 1.0, MemLimitMB: 4096},
	})
	c.setLatestForTest("a", Sample{At: time.Unix(1001, 0), CPUPercent: 50, ThrottlePct: 3})   // 1.0 core
	c.setLatestForTest("b", Sample{At: time.Unix(1001, 0), CPUPercent: 150, ThrottlePct: 12}) // 1.5 core
	busy, thr, _, ok := c.Contention()
	if !ok || busy != 2.5 || thr != 12 {
		t.Fatalf("contention = (%v, %v, ok=%v), want (2.5, 12, true)", busy, thr, ok)
	}
	c2 := newTestCollector(t, nil)
	if _, _, _, ok := c2.Contention(); ok {
		t.Fatal("no samples → ok=false")
	}
}

// The delta rule refuses to speak in three cases that all zero-value to a
// clean-looking 0%: a runtime that reports no counters at all, a container
// restart that resets them, and a window in which the period counter did not
// move. Each must leave ThrottlePct at -1 even when the CPU% of the very same
// sample is a real measurement, so a reviewer can see the two are independent.
func TestThrottlePctUnknownWhenCountersCannotBeDiffed(t *testing.T) {
	known := func(periods, throttled uint64) lifecycle.Throttling {
		return lifecycle.Throttling{Periods: periods, ThrottledPeriods: throttled, Known: true}
	}
	cases := []struct {
		name          string
		first, second lifecycle.Throttling
	}{
		{"counters not reported now", known(100, 0), lifecycle.Throttling{Periods: 200, ThrottledPeriods: 10}},
		{"counters were not reported before", lifecycle.Throttling{Periods: 100}, known(200, 10)},
		{"container restart resets the counters", known(100, 10), known(50, 1)},
		{"throttled counter went backwards", known(100, 10), known(200, 5)},
		{"no scheduling period elapsed", known(100, 0), known(100, 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCollector(t, []ServerAddr{{ID: "a", ContainerName: "mc_a", CPUQuota: 2.0, MemLimitMB: 8192}})
			readings := []lifecycle.ContainerStats{
				{CPUUsageNanos: 0, MemUsageBytes: 1 << 30, Throttle: tc.first},
				{CPUUsageNanos: 1e9, MemUsageBytes: 1 << 30, Throttle: tc.second},
			}
			i := 0
			c.SetStatsSource(func(context.Context, string) (lifecycle.ContainerStats, error) {
				st := readings[i]
				if i < len(readings)-1 {
					i++
				}
				return st, nil
			})
			c.scrapeOnceForTest(time.Unix(1000, 0))
			c.scrapeOnceForTest(time.Unix(1001, 0))
			s, ok := c.Latest("a")
			if !ok {
				t.Fatal("want a sample")
			}
			if s.ThrottlePct != -1 {
				t.Fatalf("throttle = %v, want -1 (unknown)", s.ThrottlePct)
			}
			if s.CPUPercent != 50 {
				t.Fatalf("cpu%% = %v, want 50 - the CPU reading is independent of the throttle one", s.CPUPercent)
			}
		})
	}
}

// Neither a server whose CPU has not been read yet nor one whose quota is
// unknown can be priced in cores. Both are skipped whole: they must not count
// as 0 busy cores, must not contribute their throttle, and must not stamp
// their (newer) sample time on a reading they are not part of.
func TestContentionSkipsWhatItCannotPrice(t *testing.T) {
	c := newTestCollector(t, []ServerAddr{
		{ID: "priced", ContainerName: "mc_priced", CPUQuota: 2.0},
		{ID: "unread", ContainerName: "mc_unread", CPUQuota: 4.0},
		{ID: "noquota", ContainerName: "mc_noquota", CPUQuota: 0},
	})
	c.setLatestForTest("priced", Sample{At: testNow, CPUPercent: 25, ThrottlePct: 7})
	c.setLatestForTest("unread", Sample{At: testNow.Add(time.Second), CPUPercent: -1, ThrottlePct: -1})
	c.setLatestForTest("noquota", Sample{At: testNow.Add(2 * time.Second), CPUPercent: 100, ThrottlePct: 99})
	busy, thr, at, ok := c.Contention()
	if !ok || busy != 0.5 {
		t.Fatalf("busy = %v (ok=%v), want 0.5 - only the server we can price counts", busy, ok)
	}
	if thr != 7 {
		t.Fatalf("throttle = %v, want 7 - a skipped server does not contribute its throttle", thr)
	}
	if !at.Equal(testNow) {
		t.Fatalf("at = %v, want the newest COUNTED sample (%v), not a skipped one", at, testNow)
	}
}

// A server still in the running set whose scrapes stopped landing keeps its
// last sample in the latest map. Charging its old load to the node forever
// would be a measurement of a moment that has passed, so Contention applies
// the same staleness gate Latest does - and when every sample has aged out,
// the honest answer is "no reading", not "an idle node".
func TestContentionExcludesStaleSamples(t *testing.T) {
	c := newTestCollector(t, []ServerAddr{
		{ID: "fresh", ContainerName: "mc_fresh", CPUQuota: 2.0},
		{ID: "stuck", ContainerName: "mc_stuck", CPUQuota: 4.0},
	})
	stale := testNow.Add(-2 * time.Hour) // staleness is 1h in newTestCollector
	c.setLatestForTest("fresh", Sample{At: testNow, CPUPercent: 50, ThrottlePct: 4})
	c.setLatestForTest("stuck", Sample{At: stale, CPUPercent: 100, ThrottlePct: 90})
	busy, thr, at, ok := c.Contention()
	if !ok || busy != 1.0 {
		t.Fatalf("busy = %v (ok=%v), want 1.0 - the stuck server stopped reporting an hour ago", busy, ok)
	}
	if thr != 4 {
		t.Fatalf("throttle = %v, want 4 - a stale sample must not set the node maximum", thr)
	}
	if !at.Equal(testNow) {
		t.Fatalf("at = %v, want %v", at, testNow)
	}

	c.setLatestForTest("fresh", Sample{At: stale, CPUPercent: 50, ThrottlePct: 4})
	if busy, thr, at, ok := c.Contention(); ok {
		t.Fatalf("all samples stale -> ok=false, got (%v, %v, %v, ok=true)", busy, thr, at)
	}
}

// Every counted server has a CPU reading but none has a throttle one (an older
// agent build, or a runtime that reports no cgroup counters). 0 would read as
// "measured, clean" - the whole point of the -1 convention is that it cannot.
func TestContentionThrottleUnknownStaysMinusOne(t *testing.T) {
	c := newTestCollector(t, []ServerAddr{
		{ID: "a", ContainerName: "mc_a", CPUQuota: 2.0},
		{ID: "b", ContainerName: "mc_b", CPUQuota: 1.0},
	})
	c.setLatestForTest("a", Sample{At: testNow, CPUPercent: 50, ThrottlePct: -1})
	c.setLatestForTest("b", Sample{At: testNow, CPUPercent: 100, ThrottlePct: -1})
	busy, thr, _, ok := c.Contention()
	if !ok || busy != 2.0 {
		t.Fatalf("busy = %v (ok=%v), want 2.0 - a missing throttle must not cost the CPU reading", busy, ok)
	}
	if thr != -1 {
		t.Fatalf("throttle = %v, want -1 (nobody could be measured), never 0", thr)
	}
}

// A container that restarts and races past its pre-restart totals before the
// next scrape presents throttle counters that look like a plausible forward
// delta over a window that never happened. The cumulative CPU counter going
// backwards is what gives it away - the same restart detector the CPUPercent
// branch already relies on.
func TestThrottlePctUnknownWhenCPUCounterWentBackwards(t *testing.T) {
	c := newTestCollector(t, []ServerAddr{{ID: "a", ContainerName: "mc_a", CPUQuota: 2.0, MemLimitMB: 8192}})
	readings := []lifecycle.ContainerStats{
		{CPUUsageNanos: 5e9, MemUsageBytes: 1 << 30, Throttle: lifecycle.Throttling{Periods: 100, ThrottledPeriods: 0, Known: true}},
		{CPUUsageNanos: 1e9, MemUsageBytes: 1 << 30, Throttle: lifecycle.Throttling{Periods: 150, ThrottledPeriods: 5, Known: true}},
	}
	i := 0
	c.SetStatsSource(func(context.Context, string) (lifecycle.ContainerStats, error) {
		st := readings[i]
		if i < len(readings)-1 {
			i++
		}
		return st, nil
	})
	c.scrapeOnceForTest(time.Unix(1000, 0))
	c.scrapeOnceForTest(time.Unix(1001, 0))
	s, ok := c.Latest("a")
	if !ok {
		t.Fatal("want a sample")
	}
	if s.ThrottlePct != -1 {
		t.Fatalf("throttle = %v, want -1 - the CPU counter went backwards, so the container restarted", s.ThrottlePct)
	}
	if s.CPUPercent != -1 {
		t.Fatalf("cpu%% = %v, want -1 for the same reason", s.CPUPercent)
	}
}
