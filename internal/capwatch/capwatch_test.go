package capwatch

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

type env struct {
	nodes   []store.Node
	snaps   map[string]lifecycle.CapacitySnapshot
	servers map[string]store.Server
	sent    []string // "subject|body"
	stock   string
	now     time.Time
	m       *Monitor
}

func newEnv(cfg Config) *env {
	e := &env{now: time.Unix(1_700_000_000, 0), snaps: map[string]lifecycle.CapacitySnapshot{}, servers: map[string]store.Server{}}
	e.m = New(Deps{
		ListNodes: func(context.Context) ([]store.Node, error) { return e.nodes, nil },
		Snapshot: func(id string) (lifecycle.CapacitySnapshot, bool) {
			s, ok := e.snaps[id]
			return s, ok
		},
		LookupServer: func(_ context.Context, id string) (store.Server, bool) {
			s, ok := e.servers[id]
			return s, ok
		},
		Notify:     func(subj, body string) { e.sent = append(e.sent, subj+"|"+body) },
		FetchStock: func(context.Context, string) string { return e.stock },
		Logf:       func(string, ...any) {},
	}, cfg, func() time.Time { return e.now })
	return e
}

// healthySnap is a node with room to spare — the baseline every refusal test
// starts from, so nothing in them can be explained by a buffer breach.
func healthySnap() lifecycle.CapacitySnapshot {
	return lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 1, RAMUsableMB: 59488}
}

func refusal(seq uint64, id, reason string, ram int, cpus float64) lifecycle.PaidRefusal {
	return lifecycle.PaidRefusal{Seq: seq, ServerID: id, Plan: "metered", RamMB: ram, CPUs: cpus,
		Reason: reason, At: time.Unix(1_700_000_060, 0)}
}

func defCfg() Config {
	return Config{MinFreeCores: 2.0, MinFreeRamMB: 8192, SustainedFor: 30 * time.Minute,
		AlertCooldown: 6 * time.Hour, RefusalCooldown: time.Hour}
}

// Здоровый регион не алертит.
func TestNoAlertWhenHealthy(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "na-1", Region: "na", State: "active"}}
	e.snaps["na-1"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 2, RAMUsableMB: 59488, RAMUsedMB: 10000}
	e.m.Tick(context.Background())
	e.now = e.now.Add(time.Hour)
	e.m.Tick(context.Background())
	if len(e.sent) != 0 {
		t.Fatalf("expected no alerts, got %v", e.sent)
	}
}

// Пробитие ядра-таргета алертит только после sustained-окна, один раз, с телом.
func TestCoreBreachSustainedAlertOnce(t *testing.T) {
	e := newEnv(defCfg())
	e.stock = "RISE-S @ bhs: 1H-high"
	e.nodes = []store.Node{{ID: "na-1", Region: "na", State: "active"}}
	// paid ceiling 5.5, used 4.0 -> free 1.5 < 2.0 (RAM здоров)
	e.snaps["na-1"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 4, RAMUsableMB: 59488, RAMUsedMB: 0}
	e.m.Tick(context.Background()) // breach начался — рано
	if len(e.sent) != 0 {
		t.Fatalf("alert before sustained window: %v", e.sent)
	}
	e.now = e.now.Add(31 * time.Minute)
	e.m.Tick(context.Background())
	if len(e.sent) != 1 {
		t.Fatalf("want 1 alert, got %v", e.sent)
	}
	for _, frag := range []string{"na", "1.5", "RISE-S @ bhs"} {
		if !strings.Contains(e.sent[0], frag) {
			t.Fatalf("alert missing %q: %s", frag, e.sent[0])
		}
	}
	e.now = e.now.Add(time.Hour) // всё ещё breach, cooldown 6h не истёк
	e.m.Tick(context.Background())
	if len(e.sent) != 1 {
		t.Fatalf("cooldown violated: %v", e.sent)
	}
}

// RAM-пробитие — тоже breach.
func TestRamBreachAlerts(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "eu-1", Region: "eu", State: "active"}}
	e.snaps["eu-1"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 0.5, PaidCoresUsed: 1, RAMUsableMB: 59488, RAMUsedMB: 55000}
	e.m.Tick(context.Background())
	e.now = e.now.Add(31 * time.Minute)
	e.m.Tick(context.Background())
	if len(e.sent) != 1 {
		t.Fatalf("want 1 alert, got %v", e.sent)
	}
}

// Восстановление после алерта — одно recovered-уведомление.
func TestRecoveryNotice(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "na-1", Region: "na", State: "active"}}
	e.snaps["na-1"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 4.5, RAMUsableMB: 59488}
	e.m.Tick(context.Background())
	e.now = e.now.Add(31 * time.Minute)
	e.m.Tick(context.Background()) // alert
	e.snaps["na-1"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 1, RAMUsableMB: 59488}
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background()) // recovered
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background()) // тишина
	if len(e.sent) != 2 || !strings.Contains(strings.ToLower(e.sent[1]), "recover") {
		t.Fatalf("want alert+recovered, got %v", e.sent)
	}
}

// Не-active ноды не считаются ёмкостью: cordoned нода со свободными ядрами не спасает регион.
func TestNonActiveNodesExcluded(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{
		{ID: "na-1", Region: "na", State: "active"},
		{ID: "na-2", Region: "na", State: "cordoned"},
	}
	e.snaps["na-1"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 5, RAMUsableMB: 59488}
	e.snaps["na-2"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 0, PaidCoresUsed: 0, RAMUsableMB: 59488}
	e.m.Tick(context.Background())
	e.now = e.now.Add(31 * time.Minute)
	e.m.Tick(context.Background())
	if len(e.sent) != 1 {
		t.Fatalf("cordoned capacity must not mask breach: %v", e.sent)
	}
}

// Реальный платный отказ (дельта PaidWakeBusy) алертит немедленно, с RefusalCooldown.
func TestPaidRefusalImmediateAlert(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "na-1", Region: "na", State: "active"}}
	healthy := lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 1, RAMUsableMB: 59488}
	e.snaps["na-1"] = healthy
	e.m.Tick(context.Background()) // база
	s := healthy
	s.PaidWakeBusy = 3
	e.snaps["na-1"] = s
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background())
	if len(e.sent) != 1 || !strings.Contains(strings.ToLower(e.sent[0]), "refus") {
		t.Fatalf("want immediate refusal alert, got %v", e.sent)
	}
	s.PaidWakeBusy = 5
	e.snaps["na-1"] = s
	e.now = e.now.Add(time.Minute) // внутри RefusalCooldown
	e.m.Tick(context.Background())
	if len(e.sent) != 1 {
		t.Fatalf("refusal cooldown violated: %v", e.sent)
	}
}

// Рестарт ноды (счётчик уменьшился) — перебазирование без алерта.
func TestCounterResetNoAlert(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "na-1", Region: "na", State: "active"}}
	s := lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 1, RAMUsableMB: 59488, PaidWakeBusy: 10}
	e.snaps["na-1"] = s
	e.m.Tick(context.Background())
	s.PaidWakeBusy = 0 // рестарт агента
	e.snaps["na-1"] = s
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background())
	if len(e.sent) != 0 {
		t.Fatalf("counter reset must not alert: %v", e.sent)
	}
}

// Новый sustained-breach ПОСЛЕ recovery алертит сразу, не дожидаясь
// AlertCooldown от прошлого инцидента (финал-ревью Important 1: recovery
// обязан сбрасывать lastAlert — иначе многочасовое окно тишины).
func TestReAlertAfterRecovery(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "na-1", Region: "na", State: "active"}}
	breach := lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 4.5, RAMUsableMB: 59488}
	healthy := lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 1, RAMUsableMB: 59488}

	e.snaps["na-1"] = breach
	e.m.Tick(context.Background())
	e.now = e.now.Add(31 * time.Minute)
	e.m.Tick(context.Background()) // alert #1
	e.snaps["na-1"] = healthy
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background()) // recovered
	e.snaps["na-1"] = breach
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background()) // новый breach начался
	e.now = e.now.Add(31 * time.Minute)
	e.m.Tick(context.Background()) // sustained -> должен алертить, cooldown прошлого инцидента не мешает
	if len(e.sent) != 3 {
		t.Fatalf("want alert+recovered+alert (3), got %d: %v", len(e.sent), e.sent)
	}
	if !strings.Contains(e.sent[2], "buffer low") {
		t.Fatalf("third notification must be a new breach alert: %s", e.sent[2])
	}
}

// The whole point of the refusal alert is that a paying customer just failed
// to get a server. "A paying wake was refused somewhere in eu" does not tell
// the operator who to look at, and on an agent node nothing else will: the
// refusal never reaches the control plane. The alert must name the server.
func TestRefusalAlertNamesTheRefusedServer(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "eu-2", Region: "eu", State: "active"}}
	e.servers["srv-abc"] = store.Server{ID: "srv-abc", Hostname: "skyblock.eu.truetick.gg", AccountID: "acc-42", Plan: "metered"}
	e.snaps["eu-2"] = healthySnap()
	e.m.Tick(context.Background()) // baseline

	s := healthySnap()
	s.PaidWakeBusy = 1
	s.RecentPaidRefusals = []lifecycle.PaidRefusal{refusal(1, "srv-abc", lifecycle.RefusalReasonCores, 8192, 2)}
	e.snaps["eu-2"] = s
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background())

	if len(e.sent) != 1 {
		t.Fatalf("want 1 refusal alert, got %v", e.sent)
	}
	got := e.sent[0]
	// Identity in the SUBJECT: Discord shows it first, and an operator reading
	// it on a phone must not have to open the body to learn what broke.
	subject, _, _ := strings.Cut(got, "|")
	if !strings.Contains(subject, "srv-abc") {
		t.Fatalf("subject must name the refused server, got %q", subject)
	}
	for _, frag := range []string{"skyblock.eu.truetick.gg", "acc-42", "8192", "eu-2", "cores"} {
		if !strings.Contains(got, frag) {
			t.Fatalf("alert missing %q: %s", frag, got)
		}
	}
}

// A server refused while the previous alert's cooldown is still running must
// not vanish: the operator would otherwise never learn it happened. Pending
// refusals ride along in the next alert, with their own timestamps.
func TestRefusalsDuringCooldownSurfaceInTheNextAlert(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "eu-2", Region: "eu", State: "active"}}
	e.snaps["eu-2"] = healthySnap()
	e.m.Tick(context.Background()) // baseline

	s := healthySnap()
	s.PaidWakeBusy = 1
	s.RecentPaidRefusals = []lifecycle.PaidRefusal{refusal(1, "srv-first", lifecycle.RefusalReasonCores, 4096, 1)}
	e.snaps["eu-2"] = s
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background()) // alert #1 names srv-first

	s.PaidWakeBusy = 2
	s.RecentPaidRefusals = append(s.RecentPaidRefusals, refusal(2, "srv-hidden", lifecycle.RefusalReasonRAM, 16384, 4))
	e.snaps["eu-2"] = s
	e.now = e.now.Add(2 * time.Minute) // still inside RefusalCooldown
	e.m.Tick(context.Background())
	if len(e.sent) != 1 {
		t.Fatalf("cooldown must hold the second alert: %v", e.sent)
	}

	e.now = e.now.Add(time.Hour) // cooldown expired; nothing new refused since
	e.m.Tick(context.Background())
	if len(e.sent) != 2 {
		t.Fatalf("want the held refusal to surface, got %d alerts: %v", len(e.sent), e.sent)
	}
	if !strings.Contains(e.sent[1], "srv-hidden") {
		t.Fatalf("second alert must name the refusal held during cooldown: %s", e.sent[1])
	}
	if strings.Contains(e.sent[1], "srv-first") {
		t.Fatalf("already-reported refusal must not repeat: %s", e.sent[1])
	}
}

// An agent whose GetCapacity RPC failed used to read back as an all-zero
// snapshot — cluster.remoteNode.CapacitySnapshot had no error channel (the
// router now reports that read as ok=false; the shape stays guarded). Treating
// that zero as a measurement rebases the counter to 0, and the next successful
// poll then reads the node's WHOLE lifetime counter as one tick's delta: a
// "PAID ADMISSION REFUSED" alert for refusals that happened hours ago, or never.
func TestUnreachableNodeDoesNotFabricateRefusals(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "eu-3", Region: "eu", State: "active"}}
	s := healthySnap()
	s.PaidWakeBusy = 7 // counted long ago, already past its alert
	e.snaps["eu-3"] = s
	e.m.Tick(context.Background()) // baseline at 7

	e.snaps["eu-3"] = lifecycle.CapacitySnapshot{} // RPC failed: all zeros
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background())

	e.snaps["eu-3"] = s // node answers again, counter unchanged at 7
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background())

	if len(e.sent) != 0 {
		t.Fatalf("an unreachable node must not produce a refusal alert: %v", e.sent)
	}
}

// TestUnreadableNodeIsNamedInTheBreakdown: the router now reports a node whose
// capacity read failed or timed out, or that the heartbeat liveness calls
// down, as ok=false (cluster.Router.CapacityForNode) — where it used to hand
// over the all-zero snapshot above. The alert's per-node breakdown must still
// name that node: docs/ops/deploy.md tells the operator what the "no capacity
// reading" line means, and a node that silently drops out of the breakdown
// reads as a smaller region, not a broken one.
func TestUnreadableNodeIsNamedInTheBreakdown(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{
		{ID: "eu-1", Region: "eu", State: "active"},
		{ID: "eu-2", Region: "eu", State: "active"}, // no reading: ok=false
	}
	e.snaps["eu-1"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 5, RAMUsableMB: 59488} // 0.5 paid cores free
	e.m.Tick(context.Background())
	e.now = e.now.Add(31 * time.Minute)
	e.m.Tick(context.Background())

	if len(e.sent) != 1 {
		t.Fatalf("want one sustained-breach alert, got %v", e.sent)
	}
	if !strings.Contains(e.sent[0], "eu-2: no capacity reading") {
		t.Fatalf("the alert must name the node that gave no reading: %s", e.sent[0])
	}
}

// A terminated node is not wired at all, so ok=false is its normal answer, not
// an outage — it must not be named as unreadable.
func TestTerminatedNodeIsNotNamedAsUnreadable(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{
		{ID: "eu-1", Region: "eu", State: "active"},
		{ID: "eu-9", Region: "eu", State: "terminated"},
	}
	e.snaps["eu-1"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, FreePoolCores: 1, PaidCoresUsed: 5, RAMUsableMB: 59488}
	e.m.Tick(context.Background())
	e.now = e.now.Add(31 * time.Minute)
	e.m.Tick(context.Background())

	if len(e.sent) != 1 {
		t.Fatalf("want one sustained-breach alert, got %v", e.sent)
	}
	if strings.Contains(e.sent[0], "eu-9") {
		t.Fatalf("a terminated node was named in the breakdown: %s", e.sent[0])
	}
}

// An agent that predates the identity field sends the counter and no entries.
// The alert must still fire — it is the only signal that exists for that node.
func TestOldAgentWithoutIdentityStillAlerts(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "eu-1", Region: "eu", State: "active"}}
	e.snaps["eu-1"] = healthySnap()
	e.m.Tick(context.Background())

	s := healthySnap()
	s.PaidWakeBusy = 2 // counter moved, no RecentPaidRefusals on the wire
	e.snaps["eu-1"] = s
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background())

	if len(e.sent) != 1 || !strings.Contains(strings.ToLower(e.sent[0]), "refus") {
		t.Fatalf("want the counter-only alert to survive, got %v", e.sent)
	}
}

// An agent restart resets both the counter and the ring to zero. The control
// side must not carry its old high-water seq across that boundary, or every
// refusal after a restart is silently swallowed until the node passes its
// pre-restart count.
func TestAgentRestartRebasesRefusalSeq(t *testing.T) {
	e := newEnv(defCfg())
	e.nodes = []store.Node{{ID: "eu-2", Region: "eu", State: "active"}}
	s := healthySnap()
	s.PaidWakeBusy = 9
	s.RecentPaidRefusals = []lifecycle.PaidRefusal{refusal(9, "srv-old", lifecycle.RefusalReasonCores, 4096, 1)}
	e.snaps["eu-2"] = s
	e.m.Tick(context.Background()) // baseline: seq 9 consumed

	restarted := healthySnap()
	restarted.PaidWakeBusy = 1 // fresh process
	restarted.RecentPaidRefusals = []lifecycle.PaidRefusal{refusal(1, "srv-new", lifecycle.RefusalReasonRAM, 8192, 2)}
	e.snaps["eu-2"] = restarted
	e.now = e.now.Add(time.Minute)
	e.m.Tick(context.Background())

	if len(e.sent) != 1 {
		t.Fatalf("want the post-restart refusal alerted, got %v", e.sent)
	}
	if !strings.Contains(e.sent[0], "srv-new") {
		t.Fatalf("alert must name the post-restart refusal: %s", e.sent[0])
	}
}

// ---- contention detector (spec 2026-09-09 §3.1.3) ----

// contentionSent is one captured Notify call. The detector's tests read the
// subject and the body separately (a subject assertion must not accidentally
// pass on text that only appears in the body), so they cannot reuse the
// "subject|body" strings the capacity tests above collect.
type contentionSent struct{ subject, body string }

// newContentionMonitor builds a Monitor over a snapshot map: one ACTIVE node
// per key, region = the prefix before "-", the clock read through the caller's
// pointer so a test can move time between ticks, and Notify captured into the
// returned slice. MinFreeCores/MinFreeRamMB stay zero so the capacity path
// stays silent and every notification captured belongs to the detector.
func newContentionMonitor(t *testing.T, snaps map[string]lifecycle.CapacitySnapshot, now *time.Time, cfg Config) (*Monitor, *[]contentionSent) {
	t.Helper()
	sent := &[]contentionSent{}
	nodes := make([]store.Node, 0, len(snaps))
	for id := range snaps {
		region, _, _ := strings.Cut(id, "-")
		nodes = append(nodes, store.Node{ID: id, Region: region, State: "active"})
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	m := New(Deps{
		ListNodes: func(context.Context) ([]store.Node, error) { return nodes, nil },
		Snapshot: func(id string) (lifecycle.CapacitySnapshot, bool) {
			s, ok := snaps[id]
			return s, ok
		},
		Notify: func(subject, body string) { *sent = append(*sent, contentionSent{subject: subject, body: body}) },
		Logf:   t.Logf,
	}, cfg, func() time.Time { return *now })
	return m, sent
}

func TestContentionAlertsAfterSustainedBusy(t *testing.T) {
	now := time.Unix(1000, 0)
	snaps := map[string]lifecycle.CapacitySnapshot{
		"eu-4": {CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.0, MaxThrottlePct: 1, ContentionAt: now},
	}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: 5 * time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background())
	if len(*sent) != 0 {
		t.Fatal("must not alert before sustainedFor")
	}
	now = now.Add(6 * time.Minute)
	snaps["eu-4"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.0, MaxThrottlePct: 1, ContentionAt: now}
	m.Tick(context.Background())
	if len(*sent) != 1 || !strings.Contains((*sent)[0].subject, "CPU CONTENTION on eu-4") {
		t.Fatalf("sent = %+v", *sent)
	}
	// The busy trigger IS a neighbour-contention claim — the body must say so.
	if !strings.Contains((*sent)[0].body, "contending") {
		t.Fatalf("busy body must claim contention: %s", (*sent)[0].body)
	}
	m.Tick(context.Background()) // cooldown
	if len(*sent) != 1 {
		t.Fatal("re-alerted inside cooldown")
	}
}

func TestContentionThrottleAlertsImmediately(t *testing.T) {
	now := time.Unix(1000, 0)
	snaps := map[string]lifecycle.CapacitySnapshot{
		"eu-4": {CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 0.5, MaxThrottlePct: 12, ContentionAt: now},
	}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: 5 * time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background())
	// "Immediately" is the whole claim: the throttle trigger has no sustain
	// window, so the alert must be out after the FIRST tick — asserting only
	// after the second one would pass just as well for a 5-minute delay.
	if len(*sent) != 1 {
		t.Fatalf("throttle must alert on the first tick, sent = %+v", *sent)
	}
	now = now.Add(6 * time.Minute)
	m.Tick(context.Background())
	if len(*sent) != 1 || !strings.Contains((*sent)[0].body, "throttle 12.0%") {
		t.Fatalf("sent = %+v", *sent)
	}
	if !strings.Contains((*sent)[0].body, "Trigger: throttle") {
		t.Fatalf("body must name the trigger: %s", (*sent)[0].body)
	}
	// A throttle-only trigger is per-container hitting its OWN cgroup cap — it
	// says nothing about neighbours, and the body must not claim otherwise.
	if !strings.Contains((*sent)[0].body, "does NOT by itself mean neighbours") {
		t.Fatalf("throttle-only body must disclaim neighbour contention: %s", (*sent)[0].body)
	}
	if strings.Contains((*sent)[0].body, "neighbours are contending") {
		t.Fatalf("throttle-only body must not claim neighbours are contending: %s", (*sent)[0].body)
	}
}

// NOTE (fix round 1): the plan's version of this test asserted the recovery
// notice on the FIRST clear tick. The flap guard added in the same round makes
// the notice wait out ContentionSustainedFor of held-clear readings, so the
// test grew one more tick — the assertion (alert, then exactly one "cleared")
// is unchanged. Without that extra tick this test would now fail; it is the
// plan that was wrong about the timing, not the guard.
func TestContentionRecoveryNotice(t *testing.T) {
	now := time.Unix(1000, 0)
	snaps := map[string]lifecycle.CapacitySnapshot{"eu-4": {CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.0, ContentionAt: now}}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background())
	now = now.Add(2 * time.Minute)
	snaps["eu-4"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.0, ContentionAt: now}
	m.Tick(context.Background()) // sustained busy -> alert
	now = now.Add(2 * time.Minute)
	snaps["eu-4"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 1.0, ContentionAt: now}
	m.Tick(context.Background()) // first clear reading: the hold starts here
	if len(*sent) != 1 {
		t.Fatalf("recovery must wait out the hold, sent = %+v", *sent)
	}
	now = now.Add(2 * time.Minute)
	snaps["eu-4"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 1.0, ContentionAt: now}
	m.Tick(context.Background()) // clear has held past sustainedFor
	if len(*sent) != 2 || !strings.Contains((*sent)[1].subject, "contention cleared on eu-4") {
		t.Fatalf("sent = %+v", *sent)
	}
}

// A node with no reading must never alert — and the fixture has to be one that
// WOULD alert if the guard were missing, or the test passes on a node that is
// simply idle and proves nothing (fix round 1, finding 1).
func TestContentionIgnoresNodesWithoutReading(t *testing.T) {
	now := time.Unix(1000, 0)
	// Old agent: pinned busy and heavily throttled on the wire, zero ContentionAt.
	snaps := map[string]lifecycle.CapacitySnapshot{"eu-1": {CoresUsable: 6.0, RAMUsableMB: 59488, BusyCores: 6.0, MaxThrottlePct: 90}}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background())
	now = now.Add(2 * time.Minute)
	m.Tick(context.Background())
	if len(*sent) != 0 {
		t.Fatalf("no reading must never alert: %+v", *sent)
	}
}

// MaxThrottlePct = -1 is the wire's "servers were measured for CPU, but no
// container carried a throttle figure" sentinel (task 6). It must not trigger
// the throttle branch, and where an alert fires for the OTHER reason the body
// must render it n/a: printing 0.0% would state a measurement nobody took
// (CLAUDE.md hard rule 5), and -1.0% is nonsense to an operator.
func TestContentionUnknownThrottleIsNeitherZeroNorTrigger(t *testing.T) {
	now := time.Unix(1000, 0)
	unknown := func(busy float64, at time.Time) lifecycle.CapacitySnapshot {
		return lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: busy, MaxThrottlePct: -1, ContentionAt: at}
	}
	snaps := map[string]lifecycle.CapacitySnapshot{"eu-4": unknown(0.5, now)}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background())
	now = now.Add(2 * time.Minute)
	snaps["eu-4"] = unknown(0.5, now)
	m.Tick(context.Background())
	if len(*sent) != 0 {
		t.Fatalf("unknown throttle must not trigger the throttle branch: %+v", *sent)
	}

	snaps["eu-4"] = unknown(6.0, now) // now busy, throttle still unknown
	m.Tick(context.Background())
	now = now.Add(2 * time.Minute)
	snaps["eu-4"] = unknown(6.0, now)
	m.Tick(context.Background())
	if len(*sent) != 1 {
		t.Fatalf("sustained busy must alert regardless of the unknown throttle: %+v", *sent)
	}
	body := (*sent)[0].body
	if !strings.Contains(body, "throttle n/a") {
		t.Fatalf("unknown throttle must read n/a: %s", body)
	}
	for _, bad := range []string{"0.0%", "-1.0%"} {
		if strings.Contains(body, bad) {
			t.Fatalf("body invents a throttle reading %q: %s", bad, body)
		}
	}
}

// Both thresholds unset = detector not configured: a Monitor built by an
// embedder that knows nothing about contention must stay silent even on a
// node whose reading is pinned at 100 % busy and heavily throttled.
func TestContentionInertWhenUnconfigured(t *testing.T) {
	now := time.Unix(1000, 0)
	snaps := map[string]lifecycle.CapacitySnapshot{
		"eu-4": {CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.5, MaxThrottlePct: 90, ContentionAt: now},
	}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionSustainedFor: time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background())
	now = now.Add(2 * time.Minute)
	snaps["eu-4"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.5, MaxThrottlePct: 90, ContentionAt: now}
	m.Tick(context.Background())
	if len(*sent) != 0 {
		t.Fatalf("unconfigured detector must be inert: %+v", *sent)
	}
}

// ---- fix round 1 ----

// The busy window must be five minutes we actually WATCHED. A tick with no
// reading is not observation, so it restarts the timer: two busy samples with
// a blind gap between them must not add up to a sustained breach on a node
// nobody measured in between (fix round 1, finding 2).
func TestContentionBlindGapRestartsTheBusyWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	start := now
	busyAt := func(at time.Time) lifecycle.CapacitySnapshot {
		return lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.0, MaxThrottlePct: 1, ContentionAt: at}
	}
	snaps := map[string]lifecycle.CapacitySnapshot{"eu-4": busyAt(now)}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: 5 * time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background()) // busy window opens at T

	now = start.Add(2 * time.Minute)
	snaps["eu-4"] = lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.0} // no reading
	m.Tick(context.Background())

	now = start.Add(7 * time.Minute)
	snaps["eu-4"] = busyAt(now)
	m.Tick(context.Background())
	if len(*sent) != 0 {
		t.Fatalf("the blind gap must restart the window, not be counted as busy: %+v", *sent)
	}

	now = start.Add(13 * time.Minute) // 6m of continuously observed busy
	snaps["eu-4"] = busyAt(now)
	m.Tick(context.Background())
	if len(*sent) != 1 {
		t.Fatalf("want the alert once the window is genuinely observed: %+v", *sent)
	}
}

// A throttle-raised alert must not be closed by a reading that stopped
// carrying a throttle figure. -1 is "nobody looked", not "it stopped" — and
// closing an incident on that is exactly the "unknown read as healthy" class
// this detector exists to avoid (fix round 1, finding 3).
func TestContentionUnknownThrottleDoesNotClearTheAlert(t *testing.T) {
	now := time.Unix(1000, 0)
	start := now
	snap := func(throttle float64, at time.Time) lifecycle.CapacitySnapshot {
		return lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 0.5, MaxThrottlePct: throttle, ContentionAt: at}
	}
	snaps := map[string]lifecycle.CapacitySnapshot{"eu-4": snap(12, now)}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background()) // throttle alert
	if len(*sent) != 1 {
		t.Fatalf("want the throttle alert: %+v", *sent)
	}

	// Two unknown readings spanning more than the hold window: still no notice.
	for _, d := range []time.Duration{2 * time.Minute, 5 * time.Minute} {
		now = start.Add(d)
		snaps["eu-4"] = snap(-1, now)
		m.Tick(context.Background())
	}
	if len(*sent) != 1 {
		t.Fatalf("an unknown throttle must hold the alert open: %+v", *sent)
	}

	// A KNOWN reading under the threshold closes it, once it has held.
	now = start.Add(6 * time.Minute)
	snaps["eu-4"] = snap(1, now)
	m.Tick(context.Background())
	now = start.Add(8 * time.Minute)
	snaps["eu-4"] = snap(1, now)
	m.Tick(context.Background())
	if len(*sent) != 2 || !strings.Contains((*sent)[1].subject, "contention cleared on eu-4") {
		t.Fatalf("a measured 1%% must clear it: %+v", *sent)
	}
}

// One incident that oscillates around the threshold is ONE alert. Without the
// hold, 6% -> 4% -> 6% inside the same five minutes would page the operator
// three times (alert, cleared, alert) and teach them to ignore the channel.
func TestContentionFlappingThrottleIsOneAlert(t *testing.T) {
	now := time.Unix(1000, 0)
	start := now
	snap := func(throttle float64, at time.Time) lifecycle.CapacitySnapshot {
		return lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 0.5, MaxThrottlePct: throttle, ContentionAt: at}
	}
	snaps := map[string]lifecycle.CapacitySnapshot{"eu-4": snap(6, now)}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: 5 * time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background()) // 6% -> alert
	for i, pct := range []float64{4, 6} {
		now = start.Add(time.Duration(i+1) * time.Minute)
		snaps["eu-4"] = snap(pct, now)
		m.Tick(context.Background())
	}
	if len(*sent) != 1 {
		t.Fatalf("a flapping value must not produce a stream of notices: %+v", *sent)
	}
	for _, s := range *sent {
		if strings.Contains(s.subject, "cleared") {
			t.Fatalf("nothing recovered here: %+v", *sent)
		}
	}
}

// ---- fix round 2 ----

// Tick skips a node BEFORE evalContention on three paths — no snapshot at all,
// an all-zero "unreachable" snapshot, and a non-active node. Each is a blind
// gap exactly like an empty contention reading, so each has to restart the
// sustain window; otherwise an unreachable node comes back and alerts off a
// single busy sample (fix round 2, finding 1).
func TestContentionGapsBeforeEvalRestartTheBusyWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	start := now
	busyAt := func(at time.Time) lifecycle.CapacitySnapshot {
		return lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.0, MaxThrottlePct: 1, ContentionAt: at}
	}
	snaps := map[string]lifecycle.CapacitySnapshot{"eu-4": busyAt(now)}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: 5 * time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background()) // busy window opens at T

	// Path 1: Snapshot() returns !ok — the node is not in the router's map.
	now = start.Add(2 * time.Minute)
	delete(snaps, "eu-4")
	m.Tick(context.Background())

	now = start.Add(7 * time.Minute)
	snaps["eu-4"] = busyAt(now)
	m.Tick(context.Background())
	if len(*sent) != 0 {
		t.Fatalf("a missing snapshot must restart the window: %+v", *sent)
	}

	// Path 2: the all-zero snapshot a failed GetCapacity RPC reads back as.
	now = start.Add(9 * time.Minute)
	snaps["eu-4"] = lifecycle.CapacitySnapshot{}
	m.Tick(context.Background())

	now = start.Add(14 * time.Minute)
	snaps["eu-4"] = busyAt(now)
	m.Tick(context.Background())
	if len(*sent) != 0 {
		t.Fatalf("an unreachable node must restart the window: %+v", *sent)
	}

	now = start.Add(20 * time.Minute) // 6m of continuously observed busy
	snaps["eu-4"] = busyAt(now)
	m.Tick(context.Background())
	if len(*sent) != 1 {
		t.Fatalf("want the alert once the window is genuinely observed: %+v", *sent)
	}
}

// Same class, third path: a cordoned node is not evaluated, so its window must
// not keep accruing while nobody watches it.
func TestContentionNonActiveNodeRestartsTheBusyWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	start := now
	state := "active"
	busyAt := func(at time.Time) lifecycle.CapacitySnapshot {
		return lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 6.0, MaxThrottlePct: 1, ContentionAt: at}
	}
	snap := busyAt(now)
	var sent []contentionSent
	m := New(Deps{
		ListNodes: func(context.Context) ([]store.Node, error) {
			return []store.Node{{ID: "eu-4", Region: "eu", State: state}}, nil
		},
		Snapshot: func(string) (lifecycle.CapacitySnapshot, bool) { return snap, true },
		Notify:   func(subject, body string) { sent = append(sent, contentionSent{subject: subject, body: body}) },
		Logf:     t.Logf,
	}, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: 5 * time.Minute, ContentionAlertCooldown: time.Hour},
		func() time.Time { return now })
	m.Tick(context.Background()) // busy window opens at T

	now = start.Add(2 * time.Minute)
	state = "cordoned"
	snap = busyAt(now)
	m.Tick(context.Background())

	now = start.Add(7 * time.Minute)
	state = "active"
	snap = busyAt(now)
	m.Tick(context.Background())
	if len(sent) != 0 {
		t.Fatalf("time spent cordoned is not observed busy time: %+v", sent)
	}

	now = start.Add(13 * time.Minute)
	snap = busyAt(now)
	m.Tick(context.Background())
	if len(sent) != 1 {
		t.Fatalf("want the alert once the window is observed again: %+v", sent)
	}
}

// The recovery hold has to start over every time the breach comes back:
// otherwise clear ticks from BEFORE a re-breach still count toward the notice,
// and an incident that keeps re-breaching announces itself recovered while it
// is still going (fix round 2, finding 2).
func TestContentionReBreachRestartsTheClearHold(t *testing.T) {
	now := time.Unix(1000, 0)
	start := now
	snap := func(throttle float64, at time.Time) lifecycle.CapacitySnapshot {
		return lifecycle.CapacitySnapshot{CoresUsable: 6.5, RAMUsableMB: 59488, BusyCores: 0.5, MaxThrottlePct: throttle, ContentionAt: at}
	}
	snaps := map[string]lifecycle.CapacitySnapshot{"eu-4": snap(6, now)}
	m, sent := newContentionMonitor(t, snaps, &now, Config{ContentionBusyFraction: 0.8, ContentionThrottlePct: 5, ContentionSustainedFor: 5 * time.Minute, ContentionAlertCooldown: time.Hour})
	m.Tick(context.Background()) // 6% -> alert

	for _, step := range []struct {
		at  time.Duration
		pct float64
	}{
		{1 * time.Minute, 4}, // clear: hold starts
		{2 * time.Minute, 6}, // re-breach: hold must restart
		{3 * time.Minute, 4}, // clear again: hold restarts HERE
		{7 * time.Minute, 4}, // 4m since the last clear started — not enough
	} {
		now = start.Add(step.at)
		snaps["eu-4"] = snap(step.pct, now)
		m.Tick(context.Background())
	}
	if len(*sent) != 1 {
		t.Fatalf("the hold must restart at the re-breach, not run from the first clear: %+v", *sent)
	}

	now = start.Add(9 * time.Minute) // 6m since the last clear started
	snaps["eu-4"] = snap(4, now)
	m.Tick(context.Background())
	if len(*sent) != 2 || !strings.Contains((*sent)[1].subject, "contention cleared on eu-4") {
		t.Fatalf("want exactly one recovery notice once the hold is genuinely served: %+v", *sent)
	}
}
