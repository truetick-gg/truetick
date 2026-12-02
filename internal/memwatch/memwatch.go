// Package memwatch warns the operator BEFORE the kernel OOM-kills a server's
// container. A server's tier is the cgroup memory limit; the JVM heap sits
// below it (ADR-0040) and the difference has to absorb JVM non-heap memory
// plus page cache. When that difference runs out the kernel kills java with no
// JVM-side error (incident 2026-07-27: a 16 GB server died with 12.8 GB heap
// and ~3.4 GB of non-heap in a 3.5 GB reserve).
//
// Xms=Xmx commits the whole heap, but committed is not resident: the OS only
// backs a page with physical memory once the JVM actually touches it. RSS
// (the container's charge) therefore only reaches the committed heap size
// once the heap has filled up — until then RSS < HeapMaxMB is normal, and
// "RSS minus heap" is not yet a measurement of non-heap memory, it is just
// how much of the heap hasn't been touched (incident 2026-07-28: a server
// with rss=9006MB and heapMax=12800MB logged "nativeApprox=-3794MB", a
// negative memory quantity, because the subtraction was treated as always
// meaningful). The derived non-heap figure is only reported once
// MemUsedMB >= HeapMaxMB; below that it is reported as not-available, never
// as a number (hard rule 5).
//
// It only reads samples the control plane already collects (local collector +
// agent push-cache) and alerts through the operator rail. It changes nothing
// about how servers run, and it never invents a number: a server without a
// container reading or without the heap exporter is skipped, not zeroed.
package memwatch

import (
	"context"
	"fmt"
	"time"

	"mchost/internal/serverstats"
)

// Server identifies one running server to evaluate.
type Server struct {
	ID     string
	NodeID string
}

type Deps struct {
	// Running lists the servers currently believed to be running.
	Running func() []Server
	// Latest returns the freshest sample for a server; ok=false = no data.
	Latest func(id string) (serverstats.Sample, bool)
	// Notify delivers an operator alert (subject, body).
	Notify func(subject, body string)
	Logf   func(format string, args ...any)
}

type Config struct {
	// MinHeadroomMB alerts when limit-used stays below this many MB. Expressed
	// in MB rather than percent on purpose: an idle 16 GB server legitimately
	// sits at 83% (Xms=Xmx commits the whole heap), so a percentage cannot tell
	// normal from doomed, while "MB left before the kernel kills it" can.
	//
	// The effective threshold used at runtime is the LARGER of MinHeadroomMB
	// and MinHeadroomPercent% of that server's container limit (see
	// effectiveThreshold below) — both bounds exist because neither alone
	// works across the whole tier range. A fixed MB floor sized for a large
	// server is a few dozen MB on a small one (a 2 GB tier's idle headroom is
	// a few hundred MB; a flat threshold tuned for a 16+ GB server would fire
	// on every small server, always). A percentage sized for a small server is
	// reached on a large server only moments before the kernel kill (10% of a
	// 24 GB limit is still gigabytes of "headroom" the kernel would happily
	// eat through in seconds). MinHeadroomPercent <= 0 disables the percent
	// bound entirely, so an old config with no minHeadroomPercent behaves
	// exactly as before: a pure MB floor.
	MinHeadroomMB float64
	// MinHeadroomPercent is the percent bound described above (10 = 10% of
	// the container's memory limit). <= 0 means "no percent bound" — see
	// MinHeadroomMB.
	MinHeadroomPercent float64
	// Sustain is how long the breach must persist before alerting.
	Sustain time.Duration
	// Cooldown is the minimum gap between alerts for one server. A recovery
	// clears it, so the next genuine breach is never swallowed.
	Cooldown time.Duration
	// LogInterval is how often a per-server measurement line is written for the
	// heap-reserve recalibration harvest (ADR-0040 amend).
	LogInterval time.Duration
}

type serverState struct {
	breachSince time.Time
	// recoverSince tracks a pending recovery: non-zero while headroom has been
	// at or above MinHeadroomMB but hasn't yet held there for Sustain. A dip
	// back below the threshold before that window elapses discards it — the
	// recovery never counted, so it never re-arms the cooldown.
	recoverSince time.Time
	lastAlert    time.Time
	lastLog      time.Time
}

type Monitor struct {
	d   Deps
	cfg Config
	now func() time.Time

	servers map[string]*serverState
}

func New(d Deps, cfg Config, now func() time.Time) *Monitor {
	if now == nil {
		now = time.Now
	}
	return &Monitor{d: d, cfg: cfg, now: now, servers: map[string]*serverState{}}
}

// effectiveThreshold returns the headroom threshold for a server with the
// given container memory limit, plus which bound produced it ("floor" or
// "percent") so the alert body can tell the operator why it fired at that
// number. It is the larger of MinHeadroomMB and MinHeadroomPercent% of
// limitMB; MinHeadroomPercent <= 0 removes the percent bound entirely, so
// the floor always wins (today's behavior, unchanged).
func (m *Monitor) effectiveThreshold(limitMB float64) (threshold float64, bound string) {
	threshold, bound = m.cfg.MinHeadroomMB, "floor"
	if m.cfg.MinHeadroomPercent > 0 {
		if pct := limitMB * m.cfg.MinHeadroomPercent / 100; pct > threshold {
			threshold, bound = pct, "percent"
		}
	}
	return threshold, bound
}

// thresholdDesc renders the bound that produced threshold in operator-facing
// text, e.g. "512 MB floor (minHeadroomMB)" or "10% of 24576 MB limit = 2458
// MB (minHeadroomPercent)".
func (m *Monitor) thresholdDesc(threshold float64, bound string, limitMB float64) string {
	if bound == "percent" {
		return fmt.Sprintf("%.0f%% of %.0f MB limit = %.0f MB (minHeadroomPercent)", m.cfg.MinHeadroomPercent, limitMB, threshold)
	}
	return fmt.Sprintf("%.0f MB floor (minHeadroomMB)", threshold)
}

// Tick evaluates every running server once.
func (m *Monitor) Tick() {
	at := m.now()
	live := map[string]bool{}
	for _, sv := range m.d.Running() {
		live[sv.ID] = true
		smp, ok := m.d.Latest(sv.ID)
		if !ok {
			continue // no fresh sample — nothing honest to say
		}
		// No container reading, or no heap exporter: skip. A zero here is
		// missing data, never a real measurement (hard rule 5).
		if smp.MemLimitMB <= 0 || smp.HeapMaxMB <= 0 {
			continue
		}
		st := m.servers[sv.ID]
		if st == nil {
			st = &serverState{}
			m.servers[sv.ID] = st
		}

		headroom := smp.MemLimitMB - smp.MemUsedMB
		// Xms=Xmx commits the whole heap, but RSS only counts pages the JVM
		// has actually touched, so RSS reaches HeapMaxMB only once the heap
		// is fully resident. Below that, "RSS minus heap" isn't non-heap
		// memory — it's unused (but committed) heap — and the subtraction
		// goes negative, which is impossible for a memory quantity (hard
		// rule 5). Report the derived figure only once resident; otherwise
		// say so explicitly instead of printing a number.
		nativeApproxOK := smp.MemUsedMB >= smp.HeapMaxMB
		nativeApprox := smp.MemUsedMB - smp.HeapMaxMB
		nativeApproxLog := "n/a (heap not fully resident)"
		nativeApproxBody := "n/a (heap not fully resident)"
		if nativeApproxOK {
			nativeApproxLog = fmt.Sprintf("%.0fMB", nativeApprox)
			nativeApproxBody = fmt.Sprintf("%.0f MB", nativeApprox)
		}
		threshold, bound := m.effectiveThreshold(smp.MemLimitMB)

		if m.cfg.LogInterval > 0 && (st.lastLog.IsZero() || at.Sub(st.lastLog) >= m.cfg.LogInterval) {
			st.lastLog = at
			m.d.Logf("memwatch: %s node=%s rss=%.0fMB limit=%.0fMB headroom=%.0fMB heapMax=%.0fMB heapUsed=%.0fMB nativeApprox=%s",
				sv.ID, sv.NodeID, smp.MemUsedMB, smp.MemLimitMB, headroom, smp.HeapMaxMB, smp.HeapUsedMB, nativeApproxLog)
		}

		if headroom >= threshold {
			// Not breaching: clear the breach clock immediately so a later
			// alert's reported breach duration always starts from a real
			// breach, never from one that was actually cleared already.
			st.breachSince = time.Time{}
			// A prior alert's cooldown only re-arms once the recovery has
			// itself persisted for Sustain — symmetric with the breach gate.
			// Without this, a server oscillating right around the threshold
			// (a GC pause freeing enough for one tick, a page-cache eviction)
			// re-pages the operator on every single-tick dip below it.
			if !st.lastAlert.IsZero() {
				if st.recoverSince.IsZero() {
					st.recoverSince = at
				}
				if at.Sub(st.recoverSince) >= m.cfg.Sustain {
					st.lastAlert = time.Time{}
					st.recoverSince = time.Time{}
				}
			}
			continue
		}
		// Breaching again before the pending recovery held for Sustain: it
		// never counted, discard it.
		st.recoverSince = time.Time{}
		if st.breachSince.IsZero() {
			st.breachSince = at
		}
		if at.Sub(st.breachSince) < m.cfg.Sustain {
			continue
		}
		if !st.lastAlert.IsZero() && m.cfg.Cooldown > 0 && at.Sub(st.lastAlert) < m.cfg.Cooldown {
			continue
		}
		st.lastAlert = at
		subject := fmt.Sprintf("Memory headroom low: %s (%.0f MB left)", sv.ID, headroom)
		body := fmt.Sprintf(
			"Server %s on node %s has been within %.0f MB of its container memory limit for %s.\n\n"+
				"threshold: %s\n\n"+
				"container: %.0f MB used of %.0f MB limit\n"+
				"JVM heap max (committed, Xms=Xmx): %.0f MB\n"+
				"non-heap + page cache (approx, rss-heap): %s\n\n"+
				"The kernel OOM-kills the container when this reaches zero; the JVM reports nothing.",
			sv.ID, sv.NodeID, threshold, at.Sub(st.breachSince).Round(time.Minute), m.thresholdDesc(threshold, bound, smp.MemLimitMB),
			smp.MemUsedMB, smp.MemLimitMB, smp.HeapMaxMB, nativeApproxBody)
		m.d.Notify(subject, body)
	}
	// Drop state for servers that are no longer running so the map stays bounded
	// across create/delete churn.
	for id := range m.servers {
		if !live[id] {
			delete(m.servers, id)
		}
	}
}

// Run ticks every `every` until ctx is cancelled.
func (m *Monitor) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Tick()
		}
	}
}
