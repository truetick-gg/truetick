package serverstats

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"mchost/internal/lifecycle"
)

// TPSSource says how a Sample's TPS was obtained. Unspecified is load-bearing:
// an agent node on an older build sends proto3 zeros, and this is the only
// thing that tells "no reading" apart from "measured zero" (the same defect
// that bit the paid/free core split — see docs/ops/fleet.md).
type TPSSource uint8

const (
	TPSSourceUnspecified TPSSource = iota
	// TPSSourceCore means the core itself reports an achieved rate: Paper and
	// Purpur BELOW the 1.20.3 tick floor (`/tps`), Forge and NeoForge
	// (`<loader> tps`), and Pumpkin (`tps`).
	TPSSourceCore
	// TPSSourceMeasured means TPS was computed by this collector from two
	// readings of the world tick counter (rateTracker), taken with
	// `time query gametime` — NOT with `tick query`, which supplies mspt, the
	// p95 tail and the status word and prints no achieved rate at all. That is
	// the whole reason the counter has to be read by a second command
	// (ADR-0060 §1); an earlier version of this comment named the wrong one,
	// in the file that defines the enum.
	//
	// Nor is this a Vanilla/Fabric-only path. Every core routed to the `tick`
	// flavor is measured this way, which since Task 3 includes Paper and
	// Purpur from 1.20.3 — the larger half of the fleet.
	TPSSourceMeasured
)

type Sample struct {
	TPS     float64
	MSPT    float64
	Players int
	At      time.Time
	// PlayersLive means `list` actually answered this pass, so Players is a real
	// count rather than its zero value. Independent of TickLive: every core answers
	// `list`, but a core reports tick stats only if it has a command for them
	// (see flavorFor). Consumers that act on emptiness (the idle monitor) MUST
	// gate on this — a fabricated zero hibernates a server with players on it
	// (ADR-0048).
	PlayersLive bool
	TickLive    bool // RCON tick stats (MSPT/tick status) are real this sample
	// TPSSource says how TPS was obtained, and travels the whole way to the
	// public API. Unspecified is load-bearing: an agent node on an older build
	// sends proto3 zeros, and this is the only thing that tells "no reading"
	// apart from "measured zero" (the same defect that bit the paid/free core
	// split — see docs/ops/fleet.md).
	TPSSource TPSSource
	// TargetTPS is the configured ceiling (`tick rate`), not an achievement:
	// shown next to the measurement so 17.6 reads as "of 20". Only the `tick`
	// flavor reports one; every other flavor leaves this 0.
	TargetTPS float64
	// MSPTp95 is the tail; 0 = the core printed none.
	MSPTp95 float64
	// TickStatus is the loop's own word for its state: "running" | "lagging" |
	// "" (core has no such output). A quote, never our interpretation.
	TickStatus string
	// TickCount is the raw world tick counter behind TPS, carried so that
	// consumers can measure over THEIR window instead of averaging our
	// per-poll ratios: a mean of ratios is not a ratio, and it drifts as soon
	// as polls are unevenly spaced. The 60-second headline and the minute
	// buckets both recompute from these two numbers.
	// TickCountLive gates it — a fresh world legitimately reads 0.
	TickCount     int64
	TickCountLive bool
	// Resource usage (Docker). CPUPercent == -1 means unknown (no prior reading);
	// MemLimitMB == 0 means no container reading.
	CPUPercent float64
	// ThrottlePct is 100 x (delta throttled_periods / delta periods) since the
	// previous reading of this container (cgroup cpu.stat via docker stats):
	// the share of scheduling periods in which the kernel took the CPU away
	// from the container because it had spent its quota. -1 = unknown (first
	// reading, counter reset, or throttling not reported by the runtime) and
	// must never be rendered or aggregated as a measured 0 - "we did not
	// measure" and "we measured and it was clean" are opposite claims (the
	// same trap TPSSourceUnspecified above exists to avoid).
	ThrottlePct float64
	MemUsedMB   float64
	MemLimitMB  float64
	// JVM heap (from the in-container exporter agent). 0 = no reading — either
	// the server has no exporter (proxies never get one) or the last read
	// failed; either way this must never be confused with a real zero.
	HeapUsedMB float64
	HeapMaxMB  float64
}

// HasTPSReading reports whether TPS is an actual measurement (core-reported
// or measured from the world tick counter) rather than the honest zero-value
// that accompanies TPSSourceUnspecified. This is the ONE predicate for "does
// this sample's TPS number mean anything" — every consumer that renders TPS
// (not just decides whether tick data exists at all, which is TickLive) must
// gate on this, or an honest absence prints as a measured 0.0. TickLive can
// be true with HasTPSReading false: the `tick` flavor sets TickLive as soon
// as MSPT/status land, before rateTracker ever produces a rate (first poll
// after start/wake, or any other Observe ok=false case, e.g. a
// pause-when-empty world).
// An ALLOW-LIST, not `!= TPSSourceUnspecified`, to match its two twins:
// web/lib/tps.ts's hasTPSReading and internal/discordbot/render.go's pb-enum
// version both name the values that DO carry a reading. A block-list makes any
// future TPSSource default to "this is a measurement", which is the unsafe
// direction for a predicate whose whole job is to stop an absence rendering as
// a number — and it would do so silently, in three places that were supposed to
// agree.
func (s Sample) HasTPSReading() bool {
	switch s.TPSSource {
	case TPSSourceCore, TPSSourceMeasured:
		return true
	}
	return false
}

// RCONConn is the subset of *rcon.Conn the collector uses.
type RCONConn interface {
	Exec(cmd string) (string, error)
	Close() error
}

// Dialer opens an RCON connection (pre-bound with the password in production).
type Dialer func(rconAddr string) (RCONConn, error)

// StatsFunc reads one point-in-time container reading: cumulative CPU
// nanoseconds and current memory bytes (as before) plus the cgroup's CFS
// throttle counters, which the collector turns into a per-sample ThrottlePct
// and Contention aggregates node-wide. nil on the collector disables resource
// metrics (e.g. in tests).
type StatsFunc func(ctx context.Context, container string) (lifecycle.ContainerStats, error)

type cpuReading struct {
	nanos uint64
	at    time.Time
	// throttle is the CFS counter pair read alongside nanos. It lives next to
	// it because both are cumulative: a percentage exists only as a delta
	// between two readings of the SAME container, and Throttling.Known says
	// whether this reading carried counters at all.
	throttle lifecycle.Throttling
}

// ServerAddr identifies a running server + its derived RCON address, plus the
// alerting context (hostname for messages, webhook URL; "" = alerts off).
type ServerAddr struct {
	ID              string
	RconAddr        string
	Hostname        string
	AlertWebhookURL string
	ContainerName   string  // Docker container name; "" = skip resource stats
	CPUQuota        float64 // allocated cpus (CPU% denominator)
	MemLimitMB      float64 // allocated RAM in MB (RAM denominator)
	HeapURL         string  // container exporter /metrics URL; "" = skip heap (e.g. proxies, ADR-0050)
	// Type is the server's core (PAPER, PURPUR, ..., VELOCITY). Only checked to
	// skip RCON for proxy cores that don't run one at all (see scrapeRCON); ""
	// is treated like any Minecraft-family core (RCON is attempted as before).
	Type string
	// Version is the Minecraft version string (e.g. "1.21.11", "LATEST"). It
	// decides only whether `tick query` exists on this core (flavorFor /
	// tickCommandAvailable) — it does NOT decide whether a MEASURED TPS is
	// available, which depends solely on having two successive world-tick
	// readings regardless of version.
	Version string
}

type Collector struct {
	running   func() []ServerAddr
	dial      Dialer
	ringSize  int
	staleness time.Duration
	now       func() time.Time
	alerter   *Alerter // optional; Observe is nil-safe
	logf      func(format string, args ...any)

	// dipDetector feeds the SAME state machine that drives Alerter's own
	// private instance, but independently of any configured webhook — see
	// dip.go's DipDetector doc comment. Unlike alerter, DipDetector's
	// Observe/Evict are NOT nil-safe on their own (they lock a map field),
	// so every call site here guards on dipDetector != nil itself.
	dipDetector *DipDetector
	// onDip fires after a DipDown, carrying only the server id (lag-
	// diagnostics Task 10, ruling R3): called synchronously from the scrape
	// goroutine, so a caller that needs to do real work (routed RPC, RCON
	// census) MUST hand off to its own goroutine — this must not block the
	// collector's scrape budget for other servers.
	onDip func(serverID string)

	statsFn StatsFunc
	heapFn  HeapFunc
	prevCPU map[string]cpuReading // last CPU reading per container, for delta

	// rates turns successive world-tick-counter readings into an achieved rate
	// for every core routed to the `tick` flavor (see tickStats/scrapeRCON) —
	// NOT only "cores with no counter of their own", which is what this said
	// until ADR-0060's sweep: Paper and Purpur from 1.20.3 route here too, and
	// they do have a /tps we deliberately no longer ask for.
	rates *rateTracker
	// pollInterval is the configured scrape cadence, needed by rateTracker's
	// wall-gap gate. Run sets it before starting the ticker; tests that call
	// scrape/scrapeRCON directly (bypassing Run) must set it themselves.
	pollInterval time.Duration

	mu sync.RWMutex
	// lastAddrs is the running set the most recent tick resolved, kept so that
	// Contention can price a sample's CPU% in cores without calling running()
	// again (it holds the read lock and must do no I/O). A cache of
	// ServerAddr.CPUQuota, never a second source of it.
	lastAddrs   []ServerAddr
	latest      map[string]Sample
	series      map[string][]Sample
	lastErr     map[string]string // per-server last scrape (RCON/resource) failure, for change-only logging
	lastHeapErr map[string]string // per-server last heap-read failure, own dedup state (see noteHeapErr)
	flavor      map[string]string // per-server tick-stat flavor that worked last, tried first
}

// New builds a collector. staleness bounds how old a sample may be before it is
// no longer reported as live (honesty: a hibernated/failing server must not keep
// showing its last-known TPS).
func New(running func() []ServerAddr, dial Dialer, ringSize int, staleness time.Duration) *Collector {
	return &Collector{
		running: running, dial: dial, ringSize: ringSize, staleness: staleness, now: time.Now,
		logf:    log.Printf,
		prevCPU: map[string]cpuReading{},
		rates:   newRateTracker(),
		latest:  map[string]Sample{}, series: map[string][]Sample{}, lastErr: map[string]string{},
		lastHeapErr: map[string]string{},
		flavor:      map[string]string{},
	}
}

// SetAlerter attaches an optional TPS alerter, fed after every stored sample.
func (c *Collector) SetAlerter(a *Alerter) { c.alerter = a }

// SetDipDetector attaches an optional dip detector, fed under the exact same
// gate as the alerter (sample.TickLive && sample.HasTPSReading(), in
// scrapeAndStore) and evicted alongside it (in tick). This is the second
// consumer dip.go's DipDetector doc comment describes: the alerter drives
// its own private instance behind a configured-webhook gate, so a dip on a
// server with no Discord configured was invisible to everything downstream
// of it. Feeding a second, independent instance here — not the alerter's own
// — means auto-snapshots see every dip regardless of Discord config.
//
// onDip is called synchronously on every DipDown; see its field doc comment
// for why a real caller must hand off to its own goroutine.
func (c *Collector) SetDipDetector(d *DipDetector, onDip func(serverID string)) {
	c.dipDetector = d
	c.onDip = onDip
}

// SetStatsSource attaches an optional Docker stats reader. When set, each tick
// also records CPU%/RAM for running containers (independent of RCON).
func (c *Collector) SetStatsSource(fn StatsFunc) { c.statsFn = fn }

// SetHeapSource attaches an optional JVM heap reader. When set, each tick also
// reads the two heap gauges for servers with a HeapURL (independent of RCON
// and Docker stats — a heap read failure must never affect either of those).
func (c *Collector) SetHeapSource(fn HeapFunc) { c.heapFn = fn }

// scrapeWorkers bounds how many servers are scraped at once.
//
// The cap exists for the shared docker daemon (fillResource calls statsFn per
// server), NOT for RCON: concurrent scrapes address DIFFERENT Minecraft
// servers, so they never contend for one game server's main thread.
const scrapeWorkers = 8

// tick scrapes every running server once, then evicts cached data for any server
// that is no longer running (so a hibernated server stops reporting metrics).
//
// Scrapes run concurrently, up to scrapeWorkers at a time. Serially, a single
// server whose RCON does not answer spent the node's whole tick budget
// (statsInterval, 5s) on its own dial timeout, and every server behind it in the
// slice went unsampled until its sample aged past staleness — so the panel
// reported an honest empty state for healthy servers because of one sick
// neighbour. The tick now costs the slowest single scrape rather than the sum.
func (c *Collector) tick(ctx context.Context) {
	servers := c.running()
	c.rememberAddrs(servers)
	runningIDs := make(map[string]bool, len(servers))
	runningContainers := make(map[string]bool, len(servers))
	for _, s := range servers {
		runningIDs[s.ID] = true
		if s.ContainerName != "" {
			runningContainers[s.ContainerName] = true
		}
	}

	sem := make(chan struct{}, scrapeWorkers)
	var wg sync.WaitGroup
	for _, s := range servers {
		wg.Add(1)
		go func(s ServerAddr) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			c.scrapeAndStore(s)
		}(s)
	}
	wg.Wait()

	// Both evictions run only after every scrape has landed: they decide what to
	// forget from the running set, and doing that while scrapes are still writing
	// would drop a sample that arrived a moment later.
	c.evictNotRunning(runningIDs, runningContainers)
	c.alerter.Evict(runningIDs)
	if c.dipDetector != nil {
		c.dipDetector.Evict(runningIDs)
	}
}

// scrapeAndStore scrapes one server and records whatever it managed to collect.
// Safe to run concurrently for distinct servers: every piece of shared state it
// touches guards itself — Collector.mu covers latest/series/lastErr/flavor/prevCPU,
// and Alerter and rateTracker each hold their own mutex.
func (c *Collector) scrapeAndStore(s ServerAddr) {
	sample, err := c.scrape(s)
	if err != nil {
		c.noteScrapeErr(s.ID, err)
	}
	if sample.At.IsZero() {
		return // nothing collected at all — honest empty
	}
	if err == nil {
		c.noteScrapeOK(s.ID)
	}
	c.store(s.ID, sample)
	// TickLive alone is not "a TPS exists": the `tick` flavor sets it as soon
	// as MSPT/status land, before a rate has been measured (first poll after
	// start/wake, or any other Observe ok=false case — e.g. a paused-empty
	// world). Alerter.Observe compares s.TPS against a threshold with no idea
	// that 0 can mean "no reading" instead of "the server tanked" — without
	// this guard, every such honestly-absent sample reads as "TPS dropped to
	// 0.0" and pages the owner. An alert about a measurement that was never
	// taken is a false alarm, not caution.
	if sample.TickLive && sample.HasTPSReading() {
		c.alerter.Observe(s.ID, s.Hostname, s.AlertWebhookURL, sample)
		if c.dipDetector != nil {
			if c.dipDetector.Observe(s.ID, sample) == DipDown && c.onDip != nil {
				c.onDip(s.ID)
			}
		}
	}
}

// tickFlavors is the probe order used ONLY when a server's core type is unknown
// (empty/unrecognized Type). "tick" goes first: every core we route by type from
// 1.20.3 up answers it, so it is the most likely single command to succeed for
// an unidentified core too. Every recognized core routes straight to its flavor
// via flavorFor instead of hitting this cascade at all.
var tickFlavors = []string{"tick", "paper", "forge", "neoforge"}

// tickCommandAvailable reports whether `tick query` exists on this version.
// Mojang added the command in 1.20.3. An unreadable version string (LATEST,
// a snapshot, a year-style "26.2", or absent) counts as available: being
// unable to read a version is not evidence that a command is missing, and the
// caller falls back to the core's own flavor if the command errors anyway.
func tickCommandAvailable(version string) bool {
	m := semverRe.FindStringSubmatch(version)
	if len(m) < 3 {
		return true
	}
	parts := [3]int{}
	for i := 0; i < 3; i++ {
		if m[i+1] != "" {
			parts[i], _ = strconv.Atoi(m[i+1])
		}
	}
	floor := [3]int{1, 20, 3}
	for i := 0; i < 3; i++ {
		if parts[i] != floor[i] {
			return parts[i] > floor[i]
		}
	}
	return true
}

// errNoTickCommand is the SETTLED answer for a core we recognize that has no
// tick-stat command at its version (Vanilla/Fabric below 1.20.3). It is not the
// same as "we could not get tick stats": there is nothing to try, so the caller
// must not go probing.
var errNoTickCommand = errors.New("no tick-stat command on this core at this version")

// tickFlavorFor maps a core+version to the one command that answers tick stats,
// and — separately — says whether the core was RECOGNIZED at all.
//
// PAPER/PURPUR/VANILLA/FABRIC from 1.20.3 all answer the vanilla `tick query`
// with an identical shape (measured on prod 2026-07-31), so they share it:
// one command, one parser, one meaning for the numbers. Below the floor Paper
// keeps /tps+/mspt, Forge and NeoForge keep their own, and Vanilla/Fabric have
// nothing (honest empty). VELOCITY never reaches here (scrapeRCON short-circuits).
//
// The two return values exist because an empty flavor has two entirely
// different meanings, and tickStats must act differently on each: for a
// recognized core it is a settled "no such command at this version", and for an
// unrecognized one it is "we don't know what this is", which is the only case
// the tickFlavors probe cascade exists for. Returning them from ONE switch is
// deliberate — a second function listing the same core names would drift the
// first time a core is added.
func tickFlavorFor(serverType, version string) (flavor string, known bool) {
	switch strings.ToUpper(serverType) {
	case "PAPER", "PURPUR":
		if tickCommandAvailable(version) {
			return "tick", true
		}
		return "paper", true
	case "VANILLA", "FABRIC":
		if tickCommandAvailable(version) {
			return "tick", true
		}
		return "", true
	case "FORGE":
		return "forge", true
	case "NEOFORGE":
		return "neoforge", true
	case "PUMPKIN":
		return "pumpkin", true
	}
	return "", false
}

// flavorFor is tickFlavorFor's flavor half, for the callers and docs that only
// ask "which command".
func flavorFor(serverType, version string) string {
	f, _ := tickFlavorFor(serverType, version)
	return f
}

// legacyFlavor is the pre-1.20.3 command a PAPER/PURPUR core answers if `tick
// query` turns out not to exist despite flavorFor assuming it did (an
// unreadable version counts as "capable" — see tickCommandAvailable). FORGE/
// NEOFORGE/PUMPKIN never route through "tick" in the first place (flavorFor
// always sends them straight to their own command), and VANILLA/FABRIC have no
// alternate tick-stat command to fall back to at all — for them a `tick`
// failure really is honest-empty.
func legacyFlavor(serverType string) string {
	switch strings.ToUpper(serverType) {
	case "PAPER", "PURPUR":
		return "paper"
	}
	return ""
}

// PaperFamily reports whether serverType is Paper or Purpur — the two cores
// that answer the `paper ...` subcommand family (mobcaps, entity census)
// used by internal/diagnose's content probe, at every Minecraft version.
// This is NOT the same question flavorFor/tickFlavorFor answer: from 1.20.3
// those route Paper/Purpur through the SAME shared "tick" flavor as
// Vanilla/Fabric (ADR-0060), so a returned flavor of "tick" alone can no
// longer tell Paper apart from Vanilla — only the core type can, independent
// of version.
//
// legacyFlavor's own PAPER/PURPUR case already enumerates exactly this set
// (it happens to be the pre-1.20.3 TPS-command fallback for the same two
// cores) — this wraps that switch instead of writing a second one, so a
// third copy of the core table cannot drift from the other two silently
// (the risk the design doc for lag-diagnostics slice 1 names explicitly).
func PaperFamily(serverType string) bool {
	return legacyFlavor(serverType) != ""
}

// scrape pulls one sample from three independent signals: RCON tick stats
// (TPS/MSPT/players), Docker resource stats (CPU/RAM), and the JVM heap
// exporter (used/max bytes). Any one can fail without affecting the others:
// a Fabric/Vanilla server (no `tps` command) still yields CPU/RAM, a server
// with a momentarily-unreachable RCON still yields resource metrics, and a
// dead/slow heap exporter still leaves RCON and resource data intact. The
// sample is valid if at least one of the three succeeds. A non-nil error
// alongside a usable sample means "partial": something was read, something
// wasn't (e.g. a tickless core answers `list` but has no `tps`). tick logs
// that, keeps the sample, and only drops the pass when nothing was collected
// at all.
func (c *Collector) scrape(s ServerAddr) (Sample, error) {
	sample := Sample{At: c.now(), CPUPercent: -1, ThrottlePct: -1}

	rconErr := c.scrapeRCON(s, &sample)
	resErr := c.fillResource(&sample, s)
	c.fillHeap(&sample, s)

	if !sample.PlayersLive && !sample.TickLive && sample.MemLimitMB == 0 && sample.HeapMaxMB == 0 {
		// nothing collected — surface whichever error explains it
		if rconErr != nil {
			return Sample{}, rconErr
		}
		return Sample{}, resErr
	}
	return sample, rconErr
}

// scrapeRCON dials once and fills whatever the core is willing to answer, writing
// straight into sample. The player count and the tick stats are INDEPENDENT: every
// core answers `list`, but only some cores have a tick-stat command. This
// used to return all-or-nothing, so a tickless core (Vanilla/Fabric) threw away an
// already-parsed player count and left a fabricated Players=0 behind — which the
// idle monitor read as "empty" and hibernated servers with players on them
// (ADR-0048). A returned error means some part failed; sample keeps the rest.
//
// The dependency runs one way only: a player count that cannot be read ends
// the scrape before the tick stats. Every surface reads TickLive as "the
// player count is real too" (cluster.proto's ServerMetrics.live, the panel,
// the public page and badge, the assistant's power gate, player_samples), so
// tick stats without a count would publish a count of 0 nobody measured.
func (c *Collector) scrapeRCON(s ServerAddr, sample *Sample) error {
	// scrape() normally stamps sample.At before calling this. A test driving
	// scrapeRCON directly across two passes (to exercise the rate tracker
	// without a full tick()) starts from a zero Sample; stamp it here too
	// rather than feed the rate tracker a zero timestamp.
	if sample.At.IsZero() {
		sample.At = c.now()
	}
	if s.Type == "VELOCITY" {
		// proxy has no RCON at all (ADR-0050 §7); resource stats still collected
		return nil
	}
	conn, err := c.dial(s.RconAddr)
	if err != nil {
		return fmt.Errorf("rcon dial %s: %w", s.RconAddr, err)
	}
	defer conn.Close()

	players, execErr, parseErr := execVanilla(conn, s.Type, "list", parseList)
	if execErr != nil {
		return fmt.Errorf("exec list: %w", execErr)
	}
	if parseErr != nil {
		return fmt.Errorf("parse list: %w", parseErr)
	}
	sample.Players, sample.PlayersLive = players, true

	res, err := c.tickStats(s.ID, s.Type, s.Version, conn)
	if err != nil {
		return err // the count above stands; this core just has no tick stats
	}
	sample.MSPT, sample.MSPTp95 = res.MSPT, res.P95
	sample.TickStatus, sample.TargetTPS, sample.TickLive = res.Status, res.Target, true

	if res.HasTPS {
		sample.TPS, sample.TPSSource = res.TPS, TPSSourceCore
		return nil
	}
	// No core-reported TPS (the `tick` flavor): measure the achieved rate from
	// the world tick counter instead. A failure here is surfaced as an error —
	// same as every other partial failure in this function (noteScrapeErr must
	// log it; a server that can never read gametime deserves more than eternal
	// silence) — but it does NOT roll back what was already collected: sample is
	// a pointer the caller keeps regardless of this return value, so MSPT/status/
	// players stand either way. TPS just stays honestly absent (TPSSource
	// remains Unspecified).
	ticks, execErr, parseErr := execVanilla(conn, s.Type, "time query gametime", parseGameTime)
	if execErr != nil {
		return fmt.Errorf("exec time query gametime: %w", execErr)
	}
	if parseErr != nil {
		return fmt.Errorf("parse gametime: %w", parseErr)
	}
	sample.TickCount, sample.TickCountLive = ticks, true
	if tps, ok := c.rates.Observe(rateInput{
		ServerID: s.ID, Ticks: ticks, At: sample.At,
		Players: sample.Players, PlayersLive: sample.PlayersLive,
		Target: res.Target, Interval: c.pollInterval,
	}); ok {
		sample.TPS, sample.TPSSource = tps, TPSSourceMeasured
	}
	return nil
}

// execVanilla runs a vanilla query command and parses its answer. On a
// Bukkit-family core (PAPER, PURPUR) a plugin can take the command over:
// EssentialsX answers `time query gametime` with its own /time help and
// `list` in its own words (a vanished player left out of the count), and
// custom list plugins restyle `list` altogether. The collector then read no
// TPS or no player count from those servers, every poll: on prod 2026-09-25,
// 5 of 21 running servers had no TPS at all. Bukkit keeps every vanilla
// command as `minecraft:<name>`, answered by the game itself (measured on
// prod the same day: Paper 1.21.11 with EssentialsX and with a list plugin,
// Paper 26.2 and 26.3), so a Bukkit-family core is asked that form first,
// with the plain one as the fallback if it does not parse there. Every other
// core is asked the plain form only: Vanilla, Fabric, Forge and NeoForge have
// no namespaced names (Fabric 26.1.2 and NeoForge 1.21.1 answered "Unknown or
// incomplete command"), and a retry there would be a second command on the
// server thread, every poll, that cannot succeed.
//
// execErr is a failed RCON round trip (the connection is in trouble: the
// caller stops); parseErr is an answer no form could parse — the first form's
// error, which describes what the server said to the command it trusts most.
func execVanilla[T any](conn RCONConn, serverType, cmd string, parse func(string) (T, error)) (v T, execErr, parseErr error) {
	forms := []string{cmd}
	if bukkitFamily(serverType) {
		forms = []string{"minecraft:" + cmd, cmd}
	}
	for i, form := range forms {
		raw, err := conn.Exec(form)
		if err != nil {
			return v, err, nil
		}
		got, err := parse(raw)
		if err == nil {
			return got, nil, nil
		}
		if i == 0 {
			parseErr = err
		}
	}
	return v, nil, parseErr
}

// bukkitFamily reports the cores whose command map keeps vanilla commands
// under the `minecraft:` namespace.
func bukkitFamily(serverType string) bool {
	switch strings.ToUpper(serverType) {
	case "PAPER", "PURPUR":
		return true
	}
	return false
}

// fillResource records CPU%/RAM into sample from the Docker stats source.
// CPU% is the rate between this reading and the previous one over wall time,
// as a fraction of the allocated quota; it stays -1 until a second reading
// exists or when the quota is unknown. Returns an error only when no reading
// was obtained (so scrape can decide whether the whole sample is empty).
func (c *Collector) fillResource(sample *Sample, s ServerAddr) error {
	if c.statsFn == nil || s.ContainerName == "" {
		return fmt.Errorf("no stats source")
	}
	st, err := c.statsFn(context.Background(), s.ContainerName)
	if err != nil {
		return err
	}
	cpuNanos, memBytes := st.CPUUsageNanos, st.MemUsageBytes
	sample.MemLimitMB = s.MemLimitMB
	sample.MemUsedMB = float64(memBytes) / (1024 * 1024)
	sample.ThrottlePct = -1

	c.mu.Lock()
	prev, hadPrev := c.prevCPU[s.ContainerName]
	c.prevCPU[s.ContainerName] = cpuReading{nanos: cpuNanos, at: sample.At, throttle: st.Throttle}
	c.mu.Unlock()

	if hadPrev && s.CPUQuota > 0 && cpuNanos >= prev.nanos {
		wall := sample.At.Sub(prev.at).Nanoseconds()
		if wall > 0 {
			cores := float64(cpuNanos-prev.nanos) / float64(wall)
			pct := cores / s.CPUQuota * 100
			if pct < 0 {
				pct = 0
			}
			sample.CPUPercent = pct
		}
	}
	// Four conditions, each guarding a different lie. Both readings must carry
	// counters (Known), or we would be dividing numbers the runtime never gave
	// us. The period counter must have MOVED: a zero denominator is not 0%, it
	// is a window that held no scheduling period we can speak for. Neither
	// counter may go backwards. And cpuNanos must not have gone backwards
	// either: that is this collector's restart detector (the CPUPercent branch
	// above already relies on it), and it catches the restart the throttle
	// counters alone cannot - a container that comes back and races past its
	// pre-restart totals before the next scrape leaves both throttle counters
	// looking like a plausible forward delta over a window that never
	// happened. Anything else leaves ThrottlePct at -1 (unknown), never 0.
	if hadPrev && st.Throttle.Known && prev.throttle.Known && cpuNanos >= prev.nanos &&
		st.Throttle.Periods > prev.throttle.Periods && st.Throttle.ThrottledPeriods >= prev.throttle.ThrottledPeriods {
		dp := st.Throttle.Periods - prev.throttle.Periods
		sample.ThrottlePct = 100 * float64(st.Throttle.ThrottledPeriods-prev.throttle.ThrottledPeriods) / float64(dp)
	}
	return nil
}

// fillHeap records the JVM heap gauges into sample from the container's
// exporter endpoint. This is independent of RCON and Docker stats — a heap
// read failure (dead exporter, timeout) must never drop or degrade the rest
// of the sample, so it is a separate step, not nested inside fillResource.
// Both gauges must be present to count (ParseHeapMetrics enforces this): a
// partial read staying zero is honest; a fabricated "0 GB cap" is not.
//
// Logging uses its own dedup state (noteHeapErr/noteHeapOK), never
// noteScrapeErr/noteScrapeOK: those are keyed to the RCON/resource error
// tick() reads back via scrape()'s return value, and a server can be
// RCON-healthy while its heap read fails on every tick (HeapURL is set for a
// server as soon as heap metrics are enabled on its node, but the javaagent
// only lands at that server's NEXT restart). Sharing the map made
// noteScrapeOK see the heap error as "previous state" and log a false
// "recovered" right after every failure — forever, for every server still
// waiting on a restart.
func (c *Collector) fillHeap(sample *Sample, s ServerAddr) {
	if c.heapFn == nil || s.HeapURL == "" {
		return // no exporter configured for this server (e.g. a VELOCITY proxy)
	}
	used, max, err := c.heapFn(context.Background(), s.HeapURL)
	if err != nil {
		c.noteHeapErr(s.ID, fmt.Errorf("heap: %w", err))
		return
	}
	c.noteHeapOK(s.ID)
	sample.HeapUsedMB = float64(used) / (1024 * 1024)
	sample.HeapMaxMB = float64(max) / (1024 * 1024)
}

// tickStatsResult is what one flavor's command(s) yielded. TPS is set only by
// cores that report one themselves (Pumpkin, Paper/Purpur below the tick floor,
// Forge/NeoForge); everywhere else it stays 0 and the caller (scrapeRCON)
// measures it from the world tick counter via rateTracker.
type tickStatsResult struct {
	TPS    float64
	HasTPS bool
	MSPT   float64
	P95    float64
	Target float64
	Status string
}

// tickStats reads tick stats for one server. A recognized core goes straight to
// its own command via tickFlavorFor (or, if it has none at this version, to a
// settled errNoTickCommand); only an UNRECOGNIZED core probes tickFlavors, and
// it remembers whichever worked, so even then the steady state is a single
// command per tick rather than a probe cascade.
func (c *Collector) tickStats(id, serverType, version string, conn RCONConn) (tickStatsResult, error) {
	f, recognized := tickFlavorFor(serverType, version)
	if f == "" && recognized {
		// A recognized core with no tick-stat command at this version:
		// Vanilla/Fabric below 1.20.3. Falling through to the probe below
		// would run all four tickFlavors commands on the server's own main
		// thread, EVERY poll, forever — none of them can succeed, so nothing
		// is ever remembered in c.flavor to shorten the next pass. Before this
		// branch, that state cost ONE failing command per poll (flavorForType
		// on develop returned "tick" for Vanilla/Fabric at every version); the
		// empty-flavor case introduced with the version floor turned that into
		// four. No such server is in the fleet today, which is exactly why it
		// would have gone unnoticed.
		return tickStatsResult{}, errNoTickCommand
	}
	if f != "" {
		res, err := execTickStats(f, conn)
		if err == nil {
			return res, nil
		}
		if f == "tick" {
			// flavorFor guessed "tick" because the version was unreadable, not
			// because it confirmed the core was >= 1.20.3. The guess was wrong:
			// fall back to this core's own pre-1.20.3 command, if it has one.
			if legacy := legacyFlavor(serverType); legacy != "" {
				if res2, err2 := execTickStats(legacy, conn); err2 == nil {
					return res2, nil
				}
			}
		}
		return tickStatsResult{}, err
	}
	c.mu.RLock()
	known := c.flavor[id]
	c.mu.RUnlock()
	order := tickFlavors
	if known != "" {
		order = append([]string{known}, order...)
	}
	var firstErr error
	for i, f := range order {
		if i > 0 && f == known { // don't re-try the remembered flavor
			continue
		}
		res, err := execTickStats(f, conn)
		if err == nil {
			if f != known {
				c.mu.Lock()
				c.flavor[id] = f
				c.mu.Unlock()
			}
			return res, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return tickStatsResult{}, fmt.Errorf("no tick stats (tried %s): %w", strings.Join(tickFlavors, ", "), firstErr)
}

// execTickStats runs one flavor's command(s) and returns what it reported.
// HasTPS distinguishes a core that reports its own achieved rate (Pumpkin,
// Paper/Purpur below the tick floor, Forge/NeoForge) from the "tick" flavor,
// which never does — there, TPS is exclusively the caller's job, measured
// from the world tick counter. This function used to compute a derived TPS
// itself (derivedTPS, `min(target, 1000/avgMspt)`); that formula is gone —
// the caller now measures an actual rate instead of computing an estimate.
func execTickStats(flavor string, conn RCONConn) (tickStatsResult, error) {
	switch flavor {
	case "pumpkin":
		raw, err := conn.Exec("tps")
		if err != nil {
			return tickStatsResult{}, fmt.Errorf("exec tps: %w", err)
		}
		tps, mspt, err := parsePumpkinTPS(raw)
		if err != nil {
			return tickStatsResult{}, fmt.Errorf("parse pumpkin tps: %w", err)
		}
		return tickStatsResult{TPS: tps, HasTPS: true, MSPT: mspt}, nil
	case "paper":
		tpsRaw, err := conn.Exec("tps")
		if err != nil {
			return tickStatsResult{}, fmt.Errorf("exec tps: %w", err)
		}
		tps, err := parseTPS(tpsRaw)
		if err != nil {
			return tickStatsResult{}, fmt.Errorf("parse tps: %w", err)
		}
		msptRaw, err := conn.Exec("mspt")
		if err != nil {
			return tickStatsResult{}, fmt.Errorf("exec mspt: %w", err)
		}
		mspt, err := parseMSPT(msptRaw)
		if err != nil {
			return tickStatsResult{}, fmt.Errorf("parse mspt: %w", err)
		}
		return tickStatsResult{TPS: tps, HasTPS: true, MSPT: mspt}, nil
	case "tick":
		raw, err := conn.Exec("tick query")
		if err != nil {
			return tickStatsResult{}, fmt.Errorf("exec tick query: %w", err)
		}
		q, err := parseTickQuery(raw)
		if err != nil {
			return tickStatsResult{}, err
		}
		return tickStatsResult{MSPT: q.AvgMspt, P95: q.P95, Target: q.Target, Status: q.Status}, nil
	default:
		raw, err := conn.Exec(flavor + " tps") // "forge tps" / "neoforge tps"
		if err != nil {
			return tickStatsResult{}, fmt.Errorf("exec %s tps: %w", flavor, err)
		}
		tps, mspt, err := parseForgeTPS(raw)
		if err != nil {
			return tickStatsResult{}, fmt.Errorf("parse %s tps: %w", flavor, err)
		}
		return tickStatsResult{TPS: tps, HasTPS: true, MSPT: mspt}, nil
	}
}

// noteScrapeErr logs a failure only when it differs from the previous tick's,
// so a persistently failing server yields one line, not one per interval.
func (c *Collector) noteScrapeErr(id string, err error) {
	msg := err.Error()
	c.mu.Lock()
	prev := c.lastErr[id]
	c.lastErr[id] = msg
	c.mu.Unlock()
	if prev != msg {
		c.logf("serverstats: %s: scrape failed: %s", id, msg)
	}
}

func (c *Collector) noteScrapeOK(id string) {
	c.mu.Lock()
	prev := c.lastErr[id]
	delete(c.lastErr, id)
	c.mu.Unlock()
	if prev != "" {
		c.logf("serverstats: %s: scrape recovered", id)
	}
}

// noteHeapErr/noteHeapOK are fillHeap's own change-only logging pair, kept
// separate from noteScrapeErr/noteScrapeOK's lastErr map on purpose — see the
// comment on fillHeap for why sharing it produced false "recovered" spam.
func (c *Collector) noteHeapErr(id string, err error) {
	msg := err.Error()
	c.mu.Lock()
	prev := c.lastHeapErr[id]
	c.lastHeapErr[id] = msg
	c.mu.Unlock()
	if prev != msg {
		c.logf("serverstats: %s: scrape failed: %s", id, msg)
	}
}

func (c *Collector) noteHeapOK(id string) {
	c.mu.Lock()
	prev := c.lastHeapErr[id]
	delete(c.lastHeapErr, id)
	c.mu.Unlock()
	if prev != "" {
		c.logf("serverstats: %s: scrape recovered", id)
	}
}

// evictNotRunning drops cached metrics for servers no longer in the running set,
// and evicts stale prevCPU entries for containers no longer in use.
func (c *Collector) evictNotRunning(running map[string]bool, runningContainers map[string]bool) {
	c.mu.Lock()
	var evicted []string
	for id := range c.latest {
		if !running[id] {
			delete(c.latest, id)
			delete(c.series, id)
			evicted = append(evicted, id)
		}
	}
	for id := range c.lastErr {
		if !running[id] {
			delete(c.lastErr, id)
		}
	}
	for id := range c.lastHeapErr {
		if !running[id] {
			delete(c.lastHeapErr, id)
		}
	}
	for id := range c.flavor {
		if !running[id] {
			delete(c.flavor, id)
		}
	}
	for name := range c.prevCPU {
		if !runningContainers[name] {
			delete(c.prevCPU, name)
		}
	}
	c.mu.Unlock()

	// A hibernated server's world stops advancing with it; the gap until it
	// wakes again is not a rate. Forget its previous reading so the next
	// Observe after a wake is treated as a first reading, not a measurement
	// across the sleep (which would read as a near-zero/negative-delta rate).
	// Called outside c.mu — rateTracker guards itself with its own mutex.
	for _, id := range evicted {
		c.rates.Forget(id)
	}
}

func (c *Collector) store(id string, s Sample) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latest[id] = s
	r := append(c.series[id], s)
	if len(r) > c.ringSize {
		r = r[len(r)-c.ringSize:]
	}
	c.series[id] = r
}

// Latest returns the most recent sample only if it is fresh (within staleness).
// A stale sample is reported as absent so a sleeping/failing server never shows
// a fabricated-live TPS.
func (c *Collector) Latest(id string) (Sample, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.latest[id]
	if !ok || c.now().Sub(s.At) > c.staleness {
		return Sample{}, false
	}
	return s, true
}

// rememberAddrs caches the running set a scrape just resolved, for quotaOf.
// It copies: Contention reads this slice under the read lock while the caller
// that produced it is free to reuse its own backing array, and a cached
// snapshot that keeps changing under a reader is the same class of defect as
// the capacity gate that snapshotted the wrong object.
func (c *Collector) rememberAddrs(servers []ServerAddr) {
	snapshot := append([]ServerAddr(nil), servers...)
	c.mu.Lock()
	c.lastAddrs = snapshot
	c.mu.Unlock()
}

// quotaOf returns a server's allocated cores from the last resolved running
// set, or 0 when it is not in it (evicted, or never scraped). Caller holds c.mu.
func (c *Collector) quotaOf(id string) float64 {
	for _, a := range c.lastAddrs {
		if a.ID == id {
			return a.CPUQuota
		}
	}
	return 0
}

// Contention is the node-wide reading the contention detector consumes (spec
// 2026-09-09 3.1.3): busyCores is the sum of every server's actual core usage
// taken from its latest sample (CPUPercent x allocated cores), maxThrottlePct
// the worst per-container throttle in the same set.
//
// Only samples that still pass the SAME staleness gate Latest applies are
// counted. A server can sit in the running set with its scrapes no longer
// landing (dead docker socket, a container the daemon stopped answering for),
// and its last-known load would otherwise be charged to the node forever;
// after the staleness window it drops out of both numbers instead. Servers
// with no CPU reading yet (CPUPercent -1) and servers whose quota is unknown
// are skipped for the same reason - every exclusion makes busyCores an
// under-count, never an invented number.
//
// maxThrottlePct is -1 when no counted sample carried a throttle reading:
// "nobody was throttled" and "nobody could be measured" are opposite claims,
// so a consumer must treat < 0 as unknown and never as a clean node.
//
// at is the newest COUNTED sample time - how recent this reading is, now that
// stale ones cannot enter it. ok=false (with a zero at) means there was
// nothing to read at all: nothing running, no scrape has produced a CPU delta
// yet, or every sample has aged out. It never means the node is idle.
func (c *Collector) Contention() (busyCores, maxThrottlePct float64, at time.Time, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	maxThrottlePct = -1
	now := c.now()
	for id, s := range c.latest {
		if s.CPUPercent < 0 || now.Sub(s.At) > c.staleness {
			continue
		}
		quota := c.quotaOf(id)
		if quota <= 0 {
			continue
		}
		busyCores += s.CPUPercent / 100 * quota
		if s.ThrottlePct >= 0 && s.ThrottlePct > maxThrottlePct {
			maxThrottlePct = s.ThrottlePct
		}
		if s.At.After(at) {
			at = s.At
		}
		ok = true
	}
	return busyCores, maxThrottlePct, at, ok
}

// setLatestForTest seeds the latest map (tests only).
func (c *Collector) setLatestForTest(id string, s Sample) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.latest == nil {
		c.latest = map[string]Sample{}
	}
	c.latest[id] = s
}

func (c *Collector) Series(id string) []Sample {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]Sample(nil), c.series[id]...)
}

// Run scrapes every interval until ctx is cancelled.
func (c *Collector) Run(ctx context.Context, interval time.Duration) {
	// Must be set before the ticker starts: the rate tracker's wall-gap gate
	// (rate.go) needs the configured cadence on the very first tick.
	c.pollInterval = interval
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.tick(ctx)
		}
	}
}
