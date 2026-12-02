package memwatch_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"mchost/internal/memwatch"
	"mchost/internal/serverstats"
)

type harness struct {
	samples map[string]serverstats.Sample
	alerts  []string
	bodies  []string // full alert bodies, captured alongside subjects (alerts) — see TestAlertBodyReportsComputedFigures
	logs    []string
	now     time.Time
	mon     *memwatch.Monitor
}

func newHarness(cfg memwatch.Config) *harness {
	h := &harness{samples: map[string]serverstats.Sample{}, now: time.Unix(1700000000, 0)}
	h.mon = memwatch.New(memwatch.Deps{
		Running: func() []memwatch.Server { return []memwatch.Server{{ID: "s1", NodeID: "na-2"}} },
		Latest: func(id string) (serverstats.Sample, bool) {
			s, ok := h.samples[id]
			return s, ok
		},
		Notify: func(subject, body string) {
			h.alerts = append(h.alerts, subject)
			h.bodies = append(h.bodies, body)
		},
		Logf: func(f string, a ...any) { h.logs = append(h.logs, fmt.Sprintf(f, a...)) },
	}, cfg, func() time.Time { return h.now })
	return h
}

func cfgDefault() memwatch.Config {
	return memwatch.Config{
		MinHeadroomMB: 768,
		Sustain:       5 * time.Minute,
		Cooldown:      6 * time.Hour,
		LogInterval:   10 * time.Minute,
	}
}

// A breach shorter than Sustain must not alert; once sustained it alerts once.
func TestAlertsOnlyWhenSustained(t *testing.T) {
	h := newHarness(cfgDefault())
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 15900, MemLimitMB: 16384, HeapMaxMB: 12800}

	h.mon.Tick()
	if len(h.alerts) != 0 {
		t.Fatalf("alerted immediately: %v", h.alerts)
	}
	h.now = h.now.Add(2 * time.Minute)
	h.mon.Tick()
	if len(h.alerts) != 0 {
		t.Fatalf("alerted before sustain: %v", h.alerts)
	}
	h.now = h.now.Add(4 * time.Minute)
	h.mon.Tick()
	if len(h.alerts) != 1 {
		t.Fatalf("alerts = %v, want exactly 1 after sustain", h.alerts)
	}
	// Still breached, inside the cooldown → silent.
	h.now = h.now.Add(time.Hour)
	h.mon.Tick()
	if len(h.alerts) != 1 {
		t.Fatalf("alerted inside cooldown: %v", h.alerts)
	}
}

// A recovery that itself persists for Sustain clears the cooldown, so the
// next genuine breach alerts again.
func TestRecoveryResetsCooldown(t *testing.T) {
	cfg := cfgDefault()
	h := newHarness(cfg)
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 15900, MemLimitMB: 16384, HeapMaxMB: 12800}
	h.mon.Tick()
	h.now = h.now.Add(6 * time.Minute)
	h.mon.Tick()
	if len(h.alerts) != 1 {
		t.Fatalf("setup: alerts = %v, want 1", h.alerts)
	}

	h.samples["s1"] = serverstats.Sample{MemUsedMB: 13000, MemLimitMB: 16384, HeapMaxMB: 12800}
	h.now = h.now.Add(time.Minute)
	h.mon.Tick() // recovery begins
	h.now = h.now.Add(cfg.Sustain)
	h.mon.Tick() // recovery held for Sustain: re-arms the cooldown

	h.samples["s1"] = serverstats.Sample{MemUsedMB: 15900, MemLimitMB: 16384, HeapMaxMB: 12800}
	h.now = h.now.Add(time.Minute)
	h.mon.Tick()
	h.now = h.now.Add(6 * time.Minute)
	h.mon.Tick()
	if len(h.alerts) != 2 {
		t.Fatalf("alerts = %v, want 2 (a recovery held for Sustain must re-arm the cooldown)", h.alerts)
	}
}

// A recovery that does NOT persist for Sustain — a single sample before the
// server dips back below the threshold — must not re-arm the cooldown.
// Reproduces the incident the review caught: a server oscillating right
// around MinHeadroomMB (a GC pause, a page-cache eviction) must not re-page
// the operator on every single-tick dip below the threshold.
func TestFlappingRecoveryDoesNotRearmCooldown(t *testing.T) {
	cfg := cfgDefault()
	h := newHarness(cfg)
	breach := serverstats.Sample{MemUsedMB: 15900, MemLimitMB: 16384, HeapMaxMB: 12800}
	recovered := serverstats.Sample{MemUsedMB: 13000, MemLimitMB: 16384, HeapMaxMB: 12800}

	for cycle := 0; cycle < 3; cycle++ {
		h.samples["s1"] = breach
		h.mon.Tick()
		h.now = h.now.Add(cfg.Sustain + time.Minute) // breach sustains; may alert
		h.mon.Tick()

		h.samples["s1"] = recovered
		h.now = h.now.Add(time.Minute) // single recovery sample, never held
		h.mon.Tick()
	}

	if len(h.alerts) != 1 {
		t.Fatalf("alerts = %v, want exactly 1 (a single-sample recovery must not re-arm the cooldown)", h.alerts)
	}
}

// A server that stops appearing in Running() must have its tracked state
// dropped — otherwise a stale breachSince from before the server stopped
// could fire an alert the instant it reappears, and the state map would
// never bound itself across create/delete churn.
func TestChurnDropsStateForStoppedServers(t *testing.T) {
	cfg := cfgDefault()
	h := &harness{samples: map[string]serverstats.Sample{}, now: time.Unix(1700000000, 0)}
	running := true
	h.mon = memwatch.New(memwatch.Deps{
		Running: func() []memwatch.Server {
			if !running {
				return nil
			}
			return []memwatch.Server{{ID: "s1", NodeID: "na-2"}}
		},
		Latest: func(id string) (serverstats.Sample, bool) {
			s, ok := h.samples[id]
			return s, ok
		},
		Notify: func(subject, body string) { h.alerts = append(h.alerts, subject) },
		Logf:   func(f string, a ...any) { h.logs = append(h.logs, fmt.Sprintf(f, a...)) },
	}, cfg, func() time.Time { return h.now })

	h.samples["s1"] = serverstats.Sample{MemUsedMB: 15900, MemLimitMB: 16384, HeapMaxMB: 12800}
	h.mon.Tick() // breachSince set, not yet sustained

	running = false
	h.now = h.now.Add(cfg.Sustain)
	h.mon.Tick() // server stopped: its state must be dropped here

	running = true
	h.mon.Tick() // reappears at the same instant: a dropped state starts a fresh breach clock
	if len(h.alerts) != 0 {
		t.Fatalf("stale breach state survived churn: alerts = %v", h.alerts)
	}

	h.now = h.now.Add(cfg.Sustain)
	h.mon.Tick()
	if len(h.alerts) != 1 {
		t.Fatalf("alerts = %v, want exactly 1 once the fresh breach sustains", h.alerts)
	}
}

// No container reading (MemLimitMB == 0) or no heap exporter (HeapMaxMB == 0)
// means NO DATA — never a fabricated zero, never an alert (hard rule 5).
func TestSkipsServersWithoutReadings(t *testing.T) {
	for name, smp := range map[string]serverstats.Sample{
		"no container reading": {MemUsedMB: 0, MemLimitMB: 0, HeapMaxMB: 12800},
		"no heap exporter":     {MemUsedMB: 15900, MemLimitMB: 16384, HeapMaxMB: 0},
	} {
		h := newHarness(cfgDefault())
		h.samples["s1"] = smp
		h.mon.Tick()
		h.now = h.now.Add(10 * time.Minute)
		h.mon.Tick()
		if len(h.alerts) != 0 {
			t.Fatalf("%s: alerted on missing data: %v", name, h.alerts)
		}
		if len(h.logs) != 0 {
			t.Fatalf("%s: logged a measurement without data: %v", name, h.logs)
		}
	}
}

// A server with no fresh sample at all is skipped.
func TestSkipsServersWithoutSample(t *testing.T) {
	h := newHarness(cfgDefault())
	h.mon.Tick()
	if len(h.alerts) != 0 || len(h.logs) != 0 {
		t.Fatalf("acted without a sample: alerts=%v logs=%v", h.alerts, h.logs)
	}
}

// The harvest line is written at most once per LogInterval per server.
func TestLogsMeasurementAtInterval(t *testing.T) {
	h := newHarness(cfgDefault())
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 13000, MemLimitMB: 16384, HeapMaxMB: 12800}
	h.mon.Tick()
	if len(h.logs) != 1 {
		t.Fatalf("first tick logs = %d, want 1", len(h.logs))
	}
	h.now = h.now.Add(time.Minute)
	h.mon.Tick()
	if len(h.logs) != 1 {
		t.Fatalf("logged before the interval elapsed: %d", len(h.logs))
	}
	h.now = h.now.Add(10 * time.Minute)
	h.mon.Tick()
	if len(h.logs) != 2 {
		t.Fatalf("logs = %d, want 2 after the interval", len(h.logs))
	}
}

// TestAlertBodyReportsComputedFigures verifies the alert body carries the
// ACTUAL computed headroom and native-memory figures, not just that an alert
// fired. Every other test in this file asserts only on len(h.alerts)/subject
// text — none would catch nativeApprox's subtraction being accidentally
// inverted (HeapMaxMB - MemUsedMB instead of MemUsedMB - HeapMaxMB), which
// would leave the whole suite green while the operator-facing alert reports
// a negative "non-heap + page cache" figure.
func TestAlertBodyReportsComputedFigures(t *testing.T) {
	h := newHarness(cfgDefault())
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 15900, MemLimitMB: 16384, HeapMaxMB: 12800}
	h.mon.Tick()
	h.now = h.now.Add(6 * time.Minute)
	h.mon.Tick()

	if len(h.bodies) != 1 {
		t.Fatalf("bodies = %v, want exactly 1", h.bodies)
	}
	body := h.bodies[0]

	// headroom = MemLimitMB - MemUsedMB = 16384 - 15900 = 484 (below the 768 MB
	// threshold, which is why this ticks alert). nativeApprox = MemUsedMB -
	// HeapMaxMB = 15900 - 12800 = 3100.
	wantLines := []string{
		"within 768 MB", // m.cfg.MinHeadroomMB
		"container: 15900 MB used of 16384 MB limit",        // smp.MemUsedMB / smp.MemLimitMB verbatim
		"JVM heap max (committed, Xms=Xmx): 12800 MB",       // smp.HeapMaxMB verbatim
		"non-heap + page cache (approx, rss-heap): 3100 MB", // nativeApprox = MemUsedMB - HeapMaxMB, must be positive
	}
	for _, want := range wantLines {
		if !strings.Contains(body, want) {
			t.Fatalf("alert body missing %q\nfull body:\n%s", want, body)
		}
	}
}

// ---------------------------------------------------------------------------
// MinHeadroomPercent: effective threshold = max(MinHeadroomMB, percent% of
// that server's MemLimitMB) — see memwatch.go's Config.MinHeadroomMB doc.
// ---------------------------------------------------------------------------

func cfgWithPercent(percent float64) memwatch.Config {
	cfg := cfgDefault()
	cfg.MinHeadroomMB = 512
	cfg.MinHeadroomPercent = percent
	return cfg
}

// On a small tier, minHeadroomPercent(10%) of the limit is far below the
// 512 MB floor, so the floor governs. A server sitting just above the floor
// must NOT alert — if the code ever switched to the (smaller) percent bound
// here, this same fixture would incorrectly stay silent for a server well
// under the floor too, so the companion "small tier under floor" case below
// only makes sense once this one nails down "just above => quiet".
func TestSmallTierUsesFloorNotPercent(t *testing.T) {
	h := newHarness(cfgWithPercent(10))
	// 2 GB tier: 10% = 204.8 MB, far under the 512 MB floor, so the floor
	// (512) is the effective threshold. Headroom 520 MB is just above it.
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 2048 - 520, MemLimitMB: 2048, HeapMaxMB: 1024}
	h.mon.Tick()
	h.now = h.now.Add(10 * time.Minute)
	h.mon.Tick()
	if len(h.alerts) != 0 {
		t.Fatalf("alerted above the floor on a small tier: %v", h.alerts)
	}
}

// Same small tier, headroom now below the 512 MB floor: must alert once
// sustained. Together with the test above, this pins down that the floor
// (not the percent, which would put the threshold at ~205 MB and stay quiet
// well past 512 MB of headroom) is what governs a small tier.
func TestSmallTierAlertsBelowFloor(t *testing.T) {
	h := newHarness(cfgWithPercent(10))
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 2048 - 500, MemLimitMB: 2048, HeapMaxMB: 1024}
	h.mon.Tick()
	h.now = h.now.Add(6 * time.Minute)
	h.mon.Tick()
	if len(h.alerts) != 1 {
		t.Fatalf("alerts = %v, want exactly 1 below the floor on a small tier", h.alerts)
	}
}

// On a large tier, 10% of the limit is well above the 512 MB floor, so the
// percentage governs. Pick a headroom the OLD pure-512-MB threshold would
// have ignored (2000 MB > 512 MB, so pre-change code stays silent forever)
// but that is below 10% of a 24576 MB limit (2457.6 MB) — the fixed number
// alone would never catch this large a server heading toward its limit.
func TestLargeTierUsesPercentNotFloor(t *testing.T) {
	h := newHarness(cfgWithPercent(10))
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 24576 - 2000, MemLimitMB: 24576, HeapMaxMB: 19660}
	h.mon.Tick()
	h.now = h.now.Add(6 * time.Minute)
	h.mon.Tick()
	if len(h.alerts) != 1 {
		t.Fatalf("alerts = %v, want exactly 1 (10%% of the limit must govern on a large tier)", h.alerts)
	}
}

// The same large-tier headroom must NOT alert when MinHeadroomPercent <= 0:
// with the percent bound off, only the 512 MB floor applies, and 2000 MB of
// headroom is comfortably above it. This is the regression guard for "an old
// config with no minHeadroomPercent behaves exactly as before."
func TestMinHeadroomPercentZeroIsPureFloor(t *testing.T) {
	cfg := cfgDefault()
	cfg.MinHeadroomMB = 512
	cfg.MinHeadroomPercent = 0
	h := newHarness(cfg)
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 24576 - 2000, MemLimitMB: 24576, HeapMaxMB: 19660}
	h.mon.Tick()
	h.now = h.now.Add(10 * time.Minute)
	h.mon.Tick()
	if len(h.alerts) != 0 {
		t.Fatalf("alerted with minHeadroomPercent<=0 on headroom above the floor: %v", h.alerts)
	}
}

// The alert body must name the EFFECTIVE threshold (not always MinHeadroomMB)
// and say which bound produced it, so an operator reading the alert can tell
// why it fired at that value. Checked on both bounds: a floor-governed alert
// names the 512 MB floor, a percent-governed alert names the percent and the
// MB figure it resolves to for that server's limit.
func TestAlertBodyNamesEffectiveThresholdAndBound(t *testing.T) {
	t.Run("floor", func(t *testing.T) {
		h := newHarness(cfgWithPercent(10))
		h.samples["s1"] = serverstats.Sample{MemUsedMB: 2048 - 500, MemLimitMB: 2048, HeapMaxMB: 1024}
		h.mon.Tick()
		h.now = h.now.Add(6 * time.Minute)
		h.mon.Tick()
		if len(h.bodies) != 1 {
			t.Fatalf("bodies = %v, want exactly 1", h.bodies)
		}
		body := h.bodies[0]
		for _, want := range []string{"within 512 MB", "512 MB floor (minHeadroomMB)"} {
			if !strings.Contains(body, want) {
				t.Fatalf("alert body missing %q\nfull body:\n%s", want, body)
			}
		}
	})
	t.Run("percent", func(t *testing.T) {
		h := newHarness(cfgWithPercent(10))
		h.samples["s1"] = serverstats.Sample{MemUsedMB: 24576 - 2000, MemLimitMB: 24576, HeapMaxMB: 19660}
		h.mon.Tick()
		h.now = h.now.Add(6 * time.Minute)
		h.mon.Tick()
		if len(h.bodies) != 1 {
			t.Fatalf("bodies = %v, want exactly 1", h.bodies)
		}
		body := h.bodies[0]
		// 10% of 24576 MB = 2457.6 MB, i.e. "2458 MB" at %.0f.
		for _, want := range []string{"within 2458 MB", "10% of 24576 MB limit = 2458 MB (minHeadroomPercent)"} {
			if !strings.Contains(body, want) {
				t.Fatalf("alert body missing %q\nfull body:\n%s", want, body)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// nativeApprox (MemUsedMB - HeapMaxMB) is only meaningful once RSS has caught
// up to the committed heap (Xms=Xmx commits the heap; RSS counts only pages
// the JVM has actually touched). Below that point the subtraction goes
// negative -- impossible for a memory quantity (hard rule 5) -- so it must be
// reported as explicitly not-available, never as a number, let alone a
// negative one. Reproduces the 2026-07-28 incident:
// "nativeApprox=-3794MB" (ashsmp, rss=9006MB, heapMax=12800MB).
// ---------------------------------------------------------------------------

// The exact prod incident shape: RSS well below heapMax, headroom nowhere
// near the alert threshold, so this only ever surfaces on the harvest line --
// which is exactly how it reached prod undetected.
func TestHarvestLineOmitsNativeApproxWhenHeapNotFullyResident(t *testing.T) {
	h := newHarness(cfgDefault())
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 9006, MemLimitMB: 16384, HeapMaxMB: 12800, HeapUsedMB: 8000}
	h.mon.Tick()

	if len(h.logs) != 1 {
		t.Fatalf("logs = %v, want exactly 1", h.logs)
	}
	line := h.logs[0]
	if !strings.Contains(line, "nativeApprox=n/a (heap not fully resident)") {
		t.Fatalf("harvest line missing not-available nativeApprox\nline: %s", line)
	}
	if strings.Contains(line, "nativeApprox=-") {
		t.Fatalf("harvest line carries a negative nativeApprox (impossible memory quantity): %s", line)
	}
	// Must not carry ANY numeric nativeApprox figure when not resident.
	if strings.Contains(line, "nativeApprox=-3794MB") || strings.Contains(line, "nativeApprox=3794MB") {
		t.Fatalf("harvest line carries a fabricated numeric nativeApprox: %s", line)
	}
}

// Once RSS reaches (or exceeds) heapMax, the harvest line still reports the
// derived figure, with the same arithmetic as before this change.
func TestHarvestLineReportsNativeApproxWhenHeapFullyResident(t *testing.T) {
	h := newHarness(cfgDefault())
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 15900, MemLimitMB: 16384, HeapMaxMB: 12800, HeapUsedMB: 12700}
	h.mon.Tick()

	if len(h.logs) != 1 {
		t.Fatalf("logs = %v, want exactly 1", h.logs)
	}
	line := h.logs[0]
	// nativeApprox = MemUsedMB - HeapMaxMB = 15900 - 12800 = 3100, unchanged arithmetic.
	if !strings.Contains(line, "nativeApprox=3100MB") {
		t.Fatalf("harvest line missing numeric nativeApprox for a fully-resident heap\nline: %s", line)
	}
}

// The harvest line also carries HeapUsedMB now (serverstats.Sample already
// populates it end to end -- see internal/serverstats/collector.go and
// internal/clustersvc/controlserver.go): used-vs-committed heap is more
// informative than either alone for the ADR-0040 heap-reserve recalibration
// this harvest line feeds.
func TestHarvestLineIncludesHeapUsed(t *testing.T) {
	h := newHarness(cfgDefault())
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 9006, MemLimitMB: 16384, HeapMaxMB: 12800, HeapUsedMB: 8000}
	h.mon.Tick()

	if len(h.logs) != 1 {
		t.Fatalf("logs = %v, want exactly 1", h.logs)
	}
	if !strings.Contains(h.logs[0], "heapUsed=8000MB") {
		t.Fatalf("harvest line missing heapUsed\nline: %s", h.logs[0])
	}
}

// A server can also breach the alert threshold while its heap is not yet
// fully resident (a tight heap-to-limit reserve makes headroom small even
// though RSS hasn't caught up to heapMax yet). The alert body must carry the
// same explicit not-available wording as the harvest line, never a negative
// "non-heap + page cache" figure.
func TestAlertBodyOmitsNativeApproxWhenHeapNotFullyResident(t *testing.T) {
	h := newHarness(cfgDefault())
	// headroom = 13200 - 12500 = 700, below the 768 MB threshold => alerts.
	// RSS (12500) < HeapMaxMB (12800): heap not fully resident.
	h.samples["s1"] = serverstats.Sample{MemUsedMB: 12500, MemLimitMB: 13200, HeapMaxMB: 12800, HeapUsedMB: 12000}
	h.mon.Tick()
	h.now = h.now.Add(6 * time.Minute)
	h.mon.Tick()

	if len(h.bodies) != 1 {
		t.Fatalf("bodies = %v, want exactly 1", h.bodies)
	}
	body := h.bodies[0]
	if !strings.Contains(body, "non-heap + page cache (approx, rss-heap): n/a (heap not fully resident)") {
		t.Fatalf("alert body missing not-available nativeApprox\nfull body:\n%s", body)
	}
	if strings.Contains(body, "non-heap + page cache (approx, rss-heap): -") {
		t.Fatalf("alert body carries a negative non-heap figure (impossible memory quantity):\n%s", body)
	}
}
