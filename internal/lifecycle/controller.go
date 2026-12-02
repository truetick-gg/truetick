package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// ErrNodeAtCapacity is returned by EnsureRunning when admitting the server would
// over-commit the node's guaranteed resources (the honesty invariant in code).
var ErrNodeAtCapacity = errors.New("node at capacity")

// ErrNodeLowOnDisk is returned by EnsureRunning when the node's free disk is
// below the configured floor — starting/baking a server would risk filling the
// disk (ADR-0020 §1.3). Same UX pattern as ErrNodeAtCapacity (ResourceExhausted).
var ErrNodeLowOnDisk = errors.New("node is low on disk")

// ErrOverQuota is returned by EnsureRunning when the server's data dir exceeds
// its per-server disk quota (ADR-0020 §3). The quota sweep flags + hibernates
// such servers; the flag is a cheap bool on the cached record, so the start/bake
// hot path needs no du. The owner clears it by deleting files (file API works on
// a hibernated server); the sweep rechecks and lifts the flag.
var ErrOverQuota = errors.New("server over disk quota")

// ErrInsufficientBalance is returned by EnsureRunning when the server's owner has
// a non-positive wallet balance — no wake path (proxy join, RPC, bake) may run an
// unfunded server (ADR-0020). Gated inside admit so every path is covered.
var ErrInsufficientBalance = errors.New("insufficient balance")

// ErrEmailNotVerified is returned by EnsureRunning when the server's owner has not
// verified their email and verification is required (ADR-0020 layer 2). Gated
// inside admit alongside the balance check.
var ErrEmailNotVerified = errors.New("email not verified")

// ErrAuthorizeWakeUnavailable is returned by the agent's PreStart hook when the
// AuthorizeWake RPC to the control node fails (network error, timeout, etc.).
// The agent fails closed: if balance/email/quota verdicts cannot be obtained,
// the wake is denied rather than allowed (fail-closed design).
var ErrAuthorizeWakeUnavailable = errors.New("wake authorization unavailable")

// ErrStartFailedLatched is returned by EnsureRunning (auto wake) when a server is
// latched in start_failed after repeated boot failures. Auto-wake stays off until
// the owner triggers a manual start (which clears the latch).
var ErrStartFailedLatched = errors.New("server start failed; manual retry required")

// ErrStartCoolingDown is returned by EnsureRunning (auto wake) when a server
// failed to start recently and is within the retry cooldown window.
var ErrStartCoolingDown = errors.New("server is cooling down after a failed start")

// ErrFreePoolBusy is returned by EnsureRunning when waking a free-plan server
// would over-commit the node's separate free-pool core budget (Cap.FreePoolCores,
// spec §5a). Distinct from ErrNodeAtCapacity (the paid budget) so the two pools'
// exhaustion is distinguishable — a free wake never contends with, or reports
// as, the paid capacity guarantee.
var ErrFreePoolBusy = errors.New("free pool busy")

// ErrFreeGrantExhausted is returned by EnsureRunning when a free-plan server's
// account has used up its monthly free-tier awake-seconds grant
// (FreeGrantOK, spec §5a). Distinct from ErrFreePoolBusy (a node-capacity
// contention error, transient) and ErrInsufficientBalance (a paid-plan
// error): grant exhaustion is per-account, per-month, and never affects the
// account's OTHER (paid) servers — only this server's plan is "free".
var ErrFreeGrantExhausted = errors.New("free grant exhausted")

// ErrSpendCapReached is returned by EnsureRunning when a metered-plan
// account's monthly spend has reached its configured spend cap (SpendCapOK,
// spec 2026-07-07). Distinct from ErrInsufficientBalance (a wallet-balance
// error): the cap is a user-configured convenience ceiling, not an economic
// necessity, so — unlike the balance and free-grant gates — SpendCapOK is
// fail-OPEN: a read error or an unset cap (0) never blocks the wake.
var ErrSpendCapReached = errors.New("spend cap reached")

// ErrWakeOnJoinDisabled is returned on the edge join path when the server's
// owner turned wake-on-join off: a joining player must not wake it — only a
// manual start (panel/API) may. NOT enforced inside EnsureRunning/AuthorizeWake
// (those also serve manual starts); the gate lives in the edge waker closures.
var ErrWakeOnJoinDisabled = errors.New("wake on join disabled")

// ErrAccountFrozen is returned by EnsureRunning when the server's owning
// account has been frozen by an operator (admin-ops, slice 3). Distinct from
// ErrInsufficientBalance/ErrEmailNotVerified: freeze is an operator action,
// not an economic or verification state, and is checked FIRST among the
// account gates — a frozen account's servers never wake regardless of
// balance/plan. AccountFrozen is fail-OPEN by contract (see ControllerConfig
// doc): a store-read error must never brick starts platform-wide.
var ErrAccountFrozen = errors.New("account frozen")

// ErrServerMoving is returned by EnsureRunning when the server is currently
// being moved to another node (its data being copied source -> destination,
// internal/servermove.Inflight). Waking it on the source mid-copy would make
// the destination's copy stale, so every wake path — proxy join, RPC, bake,
// manual start — refuses while a move is in flight. Not economic: checked
// alongside the other cheap account gates (frozen/balance/email), before
// capacity math.
var ErrServerMoving = errors.New("server is moving to another node")

// ErrServerMovingText is the single honest, API/admin-console-facing message
// for ErrServerMoving — every gRPC-status mapping site (StartServer's and
// RestartServer's errors.Is cascades, the admin power-lifecycle cascade) MUST
// reuse this constant instead of restating the literal (mirrors
// internal/proxy/denytext.go's SlowWakeMsg/WakeDenyMessage: one source, not a
// copy per call site — task 5 review finding 7). Deliberately carries NO
// duration: nothing in this codebase measures transfer progress yet (task 5
// review finding 4 — "a few minutes" was an invented ETA for what can be a
// multi-GB world). Once a future task exposes real measured byte/second
// progress, this can be replaced with a computed estimate.
//
// Generalized to "moved or renamed" (ADR-0083, Task 17, M5): a rename holds
// an id on the SAME shared latch a move does (RenameLatch == moveInflight in
// main.go), so ErrServerMoving fires for a rename exactly as it does for a
// move, and a text naming only "moving to another node" would be false for
// a server stuck mid-rename.
const ErrServerMovingText = "this server is being moved or renamed — starting will be available again once that finishes"

// ErrServerMovingBusyText is the same single-source rule for the NON-wake
// operations a move now refuses (whole-branch review, IMPORTANT 3): file
// writes/deletes/renames/mkdir/copy, world import and reset, mod upload,
// backup create and restore. ErrServerMovingText is deliberately NOT reused
// for those — it promises that *starting* becomes available again, which is
// not what a customer who just tried to save server.properties asked about.
// Carries no duration, for the same reason ErrServerMovingText carries none.
// Generalized to "moved or renamed" for the same reason as ErrServerMovingText
// (ADR-0083, Task 17, M5).
const ErrServerMovingBusyText = "this server is being moved or renamed — changes to its files and backups are paused until that finishes"

// Capacity is the node's guaranteed-resource budget. HeadroomCores is reserved
// (never handed out) so the host stays responsive.
type Capacity struct {
	Cores         float64
	RAMMB         int
	HeadroomCores float64
	// FreePoolCores is this node's separate free-pool core budget (free tier,
	// spec §5a), carved OUT of the paid budget (design resolution, I4): the
	// paid admission ceiling is Cores-HeadroomCores-FreePoolCores, so the
	// combined physical worst case (paid + free, both fully occupied) can
	// never exceed Cores-HeadroomCores — the same guarantee that existed
	// before the free tier. Free-plan wakes are still admitted against
	// FreePoolCores alone (no further headroom subtraction — the pool is
	// already carved out of the paid side), and paid wakes never see free
	// usage or vice versa (the free-tier moat). 0 = free tier disabled on this
	// node — every free wake is refused with ErrFreePoolBusy. Config
	// validation guarantees 0 <= FreePoolCores <= Cores-HeadroomCores, so the
	// paid ceiling never goes negative.
	FreePoolCores float64
}

type ServerStore interface {
	Get(id string) (ServerRecord, bool)
	SetState(id string, s State)
	// RunningAllocation returns the count of active (non-hibernated) servers and
	// their summed RAM (MB), used for capacity admission.
	RunningAllocation() (count int, ramMB int)
	// RunningAllocationForNode is RunningAllocation scoped to one node.
	// nodeID == "" means all nodes (same as RunningAllocation).
	RunningAllocationForNode(nodeID string) (count int, ramMB int)
}

// cpuSummer is the optional capability a ServerStore advertises to support the
// tiered capacity model. The real registry.Cache implements it; test doubles that
// don't fall back to count × CpusPerServer (the pre-tier behavior).
type cpuSummer interface {
	RunningCPUs(cpusForRAM func(ramMB int) float64) float64
	// RunningCPUsForNode is RunningCPUs scoped to one node.
	// nodeID == "" means all nodes (same as RunningCPUs).
	RunningCPUsForNode(nodeID string, cpusForRAM func(ramMB int) float64) float64
	// RunningCPUsForNodePlan is RunningCPUsForNode scoped to a single plan
	// tier: free=true sums only free-plan servers, free=false sums every
	// other plan (paid). Backs the free-pool moat (spec §5a) — the two
	// totals are mutually exclusive so admission can enforce fully separate
	// budgets for the free pool and the paid capacity guarantee.
	RunningCPUsForNodePlan(nodeID string, free bool, cpusForRAM func(ramMB int) float64) float64
}

type ServerRecord struct {
	ID        string
	Container string
	Addr      string
	State     State
	RamMB     int
	Baked     bool // first boot completed (baked_at set) — ADR-0018
	Modded    bool
	// Type is the server's core (PAPER, PURPUR, ..., VELOCITY). Currently only
	// consumed by the agent-node stats wiring (cmd/controlplane/agent.go) to
	// skip RCON for proxy cores; "" in call sites that don't populate it.
	Type string
	// Version is the Minecraft version string, carried alongside Type for the
	// same consumer (agent-node stats wiring) to decide whether `tick query`
	// exists on this core (serverstats.ServerAddr.Version); "" in call sites
	// that don't populate it.
	Version            string
	Plan               string // billing plan: "metered" | "flat"
	AlertWebhookURL    string // Discord webhook for TPS alerts; "" = alerts off
	AccountID          string // owner account; used by the bake balance gate (ADR-0020)
	NodeID             string // data-plane node assignment (ADR-0027)
	QuotaExceeded      bool   // disk quota tripped; gates start/bake until freed (ADR-0020)
	IdleTimeoutMinutes int    // per-server idle timeout; 0 = global default (seed loop)
	DiskQuotaMB        int64  // admin disk-quota override (MB); 0 = per-tier/global default
	DiskUsageMB        *int64 // last measured /data size (MB); nil = never measured
}

type ControllerConfig struct {
	// NodeID identifies which data-plane node this controller governs. Capacity
	// admission counts only servers on this node. "" = all nodes (legacy / tests).
	NodeID        string
	StartTimeout  time.Duration
	PollInterval  time.Duration
	Cap           Capacity
	CpusPerServer float64
	// CPUTiers right-sizes the guaranteed cpus by RAM (revises ADR-0011 §2).
	// nil → every server costs CpusPerServer (backward compatible).
	CPUTiers CPUTiers
	// StartTimeoutModded is the probe window for modded/modpack servers (first boot is minutes).
	StartTimeoutModded time.Duration
	// Contention, when set, is polled by CapacitySnapshot for the node's live
	// CPU contention (serverstats.Collector.Contention): busy cores actually
	// burned, the worst container throttle, and the scrape instant. ok=false
	// means NO READING (the snapshot then carries a zero ContentionAt), and a
	// maxThrottlePct of -1 with ok=true means "CPU measured, no throttle
	// figure" — both travel through untouched. nil = never reported
	// (edge-only processes, tests).
	Contention func() (busyCores, maxThrottlePct float64, at time.Time, ok bool)
	// CurseForgeEnabled mirrors provision.Config.CFAPIKey != "" for THIS node:
	// whether it can provision a CurseForge spec at all. Reported in
	// CapacitySnapshot so a control plane picking a move target can refuse
	// BEFORE the node flip (ADR-0079) instead of failing at Provision, which
	// runs after it. false on a node that simply has no key — and also the
	// proto3 zero an older agent build sends, which callers must read as
	// "not confirmed" and treat as a refusal, never as permission.
	CurseForgeEnabled bool
	// PreStart, when set, runs after admission and before the container start —
	// the desired-state hook (recreate on env drift). An error aborts the wake.
	PreStart func(ctx context.Context, id string) error
	// PreStop, when set, runs at the start of Hibernate BEFORE the container is
	// stopped — the graceful-save hook (RCON `save-all flush`). Best-effort: its
	// error is logged-and-ignored by the caller in main.go and never blocks the
	// stop (SIGTERM remains the safety net). nil = no-op (dev/tests without RCON).
	PreStop func(ctx context.Context, id string) error
	// InstallActive reports whether an install for id is in flight in-process;
	// the reconciler uses it to leave live installs alone.
	InstallActive func(id string) bool
	// AccountFrozen, when set, reports whether an account has been frozen by
	// an operator (admin-ops, slice 3). Checked inside admit FIRST among the
	// account gates — before BalanceOK/EmailVerifiedOK — so a frozen account's
	// servers never wake via any path (proxy join, RPC, bake), regardless of
	// balance or plan. nil = no gate (agents and existing tests unaffected).
	// The closure is expected to fail OPEN: a store-read error must return
	// false (not frozen) — freeze is ops tooling, not a security boundary, and
	// a DB blip must never brick starts platform-wide.
	AccountFrozen func(ctx context.Context, accountID string) bool
	// Moving, when set, reports whether serverID is currently being moved to
	// another node (internal/servermove.Inflight, task 6's move pipeline).
	// Checked inside admit alongside the other cheap account gates
	// (frozen/balance/email), before capacity math — a server mid-copy must
	// not be woken on the source, or the destination's copy goes stale.
	// nil = no gate (agents and pre-existing tests unaffected).
	Moving func(serverID string) bool
	// BalanceOK, when set, reports whether an account may consume resources.
	// Gated inside admit so every wake path (proxy join, RPC, bake) refuses to
	// run a server whose owner has a non-positive balance — unfunded servers
	// never spend jar/world disk or CPU (ADR-0020). nil = no gate.
	BalanceOK func(accountID string) bool
	// EmailVerifiedOK, when set, reports whether an account's email is verified.
	// Gated inside admit so unverified accounts can't spend disk/CPU on any wake
	// path (ADR-0020 layer 2). nil = no gate; set only when email verification is
	// required.
	EmailVerifiedOK func(accountID string) bool
	// FreeGrantOK, when set, reports whether a free-plan account is still under
	// its monthly free-tier awake-seconds grant. Checked inside admit ONLY when
	// the server being woken is on the "free" plan — a paid server of the same
	// account is NEVER grant-blocked (the grant is a free-plan-only ceiling, not
	// an account-wide one). nil = no gate (grant enforcement off).
	FreeGrantOK func(accountID string) bool
	// SpendCapOK, when set, reports whether a metered-plan account is still
	// under its monthly spend cap. Checked inside admit ONLY when the server
	// being woken is on the "metered" plan — flat and free servers are never
	// spend-cap-blocked (the cap covers metered spend only, spec 2026-07-07).
	// Unlike FreeGrantOK (fail-CLOSED), the closure implementation is expected
	// to fail OPEN: a cap is a user convenience, not a security gate, so a
	// transient read error must never sleep a paying user's server. nil = no
	// gate (spend-cap enforcement off).
	SpendCapOK func(accountID string) bool
	// BakeAuthorize, when set, is asked by BakeNext before booting a candidate —
	// the agent's cheap pre-check (AuthorizeWake RPC), so gated accounts
	// (unfunded / unverified / over-quota) are skipped WITHOUT a start attempt:
	// no starting→hibernated state flicker, no wasted ReportState round-trips.
	// An error skips the candidate for this tick only (no backoff). The control
	// node leaves it nil — its BalanceOK/EmailVerifiedOK pre-skips cover this.
	BakeAuthorize func(ctx context.Context, id string) error
	// Disk floor gate (ADR-0020 §1.3): refuse to start/bake a server when the
	// node's free disk is below MinFreeDiskMB. Active only when both are set
	// (MinFreeDiskMB > 0 && FreeDiskMB != nil); fails open on a FreeDiskMB error.
	MinFreeDiskMB int64
	FreeDiskMB    func(path string) (int64, error)
	DataRoot      string
	// ReportStartup, when set, is called each probe tick during a start with the
	// container's recent logs so a parser can surface boot progress. Best-effort:
	// a Logs error skips the call; never aborts the start. nil = no-op.
	ReportStartup func(id, logs string, modded bool)
	// ClearStartup, when set, drops any cached startup progress for id (called once
	// the server is ready and on failed start). nil = no-op.
	ClearStartup func(id string)
	// OnTransition, when set, is called after a server reaches a notable steady
	// state — RUNNING (wake) or HIBERNATED (sleep). Used to emit Discord push
	// notifications. Best-effort: it runs inside the per-server lock, so the impl
	// must be quick (a single store insert) or hand off to a goroutine. nil = no-op.
	OnTransition func(id string, to State)
	// OnCrashDetected, when set, fires when the reconciler finds a server the
	// store believes is RUNNING whose container has stopped — i.e. it died
	// without going through Hibernate. Carries the container exit code and a
	// short log tail so the operator alert can say WHY. Same contract as
	// OnTransition: it runs inside the per-server lock, so the impl must be
	// quick (a single short RPC) or hand off to a goroutine. nil = no-op.
	OnCrashDetected func(id string, exitCode int64, tail string)
	// WantsProxyHeader, when set, reports whether the readiness probe for id must
	// prepend a PROXY v2 header because the backend runs proxy-protocol. nil = never.
	WantsProxyHeader func(id string) bool

	// RecordStartError, when set, persists (or clears, with "") the last
	// start-failure tail for id. Store-direct (not cached); nil = no-op (e.g. the
	// DB-less agent). Mirrors how install_error is recorded.
	RecordStartError func(id, msg string)
	// OnStartFailed fires once when a server latches into start_failed (boot failed
	// StartFailLatchThreshold times in a row). Used for a Discord notification. The
	// impl must be quick or hand off to a goroutine (called under the per-server lock).
	OnStartFailed func(id string)
	// OnStartRecovered fires when a server that had recent start failures reaches
	// RUNNING. Same goroutine caveat as OnStartFailed. nil = no-op.
	OnStartRecovered func(id string)
	// OnLowDisk fires when the disk floor gate refuses a start or bake. Until
	// this existed the refusal was returned to the customer and nowhere else,
	// so a node filling up was first reported as "my server won't start"
	// (audit 2026-08-27). Fires on every refusal — the receiver is expected to
	// throttle (main wires a throttled opsNotify). nil = no-op. Called under
	// the per-server lock, so the impl must hand off to a goroutine.
	OnLowDisk func(freeMB, floorMB int64)
	// StartFailLatchThreshold is the count of consecutive boot failures before a
	// server latches into start_failed (auto-wake off until a manual retry). <=0 → 3.
	StartFailLatchThreshold int
	// StartFailCooldown is the minimum wait between auto-wake retries after a boot
	// failure (transient failures recover; doomed ones stop looping). <=0 → 5m.
	StartFailCooldown time.Duration
}

type Controller interface {
	EnsureRunning(ctx context.Context, id string) (addr string, err error)
	StartAsync(ctx context.Context, id string) error
	Hibernate(ctx context.Context, id string) error
	// HibernateAsync submits a stop and returns immediately; the container
	// stop runs in the background under the per-server lock. Panel-facing:
	// StopServer must not block the HTTP action for the 30s stop grace.
	HibernateAsync(ctx context.Context, id string) error
	// RestartAsync submits a stop-then-start and returns immediately. Start
	// gates run in the background; their failures are persisted via
	// RecordStartError (the panel already renders start_error honestly).
	RestartAsync(ctx context.Context, id string) error
	CapacitySnapshot() CapacitySnapshot
}

// CapacitySnapshot is a node-wide transparency reading (the public /status and
// panel capacity numbers): CoresUsed is the TOTAL guaranteed cpu of every
// active server, free plan and paid alike — the same "how much of this node
// is actually in use" meaning it had before the free tier existed, and
// consistent with RAMUsedMB/ActiveServers which already count everything.
// PaidCoresUsed/FreeCoresUsed/FreePoolCores expose the underlying split for
// callers that need it; admission (admit()) uses that split math internally
// and does NOT derive its checks from this snapshot's total.
type CapacitySnapshot struct {
	CoresUsable, CoresUsed float64
	// PaidCoresUsed and FreeCoresUsed are the two disjoint components that sum
	// to CoresUsed. FreePoolCores mirrors Cap.FreePoolCores (this node's free
	// budget, carved out of the paid ceiling — see Capacity.FreePoolCores).
	PaidCoresUsed, FreeCoresUsed float64
	FreePoolCores                float64
	RAMUsableMB, RAMUsedMB       int
	ActiveServers                int
	CpusPerServer                float64
	// FreeWakeAttempts counts every free-plan admission that reached the
	// capacity gate (successful or refused); FreeWakeBusy counts only the
	// subset refused with ErrFreePoolBusy (the cores-path refusal — a
	// RAM-path refusal is not a "pool busy" event). Both are cumulative
	// since process start and node-local: they reset on restart, so an
	// operator computing collision rate (busy/attempts, the K<->5% rule
	// input, scale-up spec §3.4) diffs successive readings rather than
	// treating the raw values as a rate.
	FreeWakeAttempts, FreeWakeBusy uint64
	// PaidWakeAttempts counts every paid-plan (non-free) admission that
	// reached the capacity gate; PaidWakeBusy counts the subset refused with
	// ErrNodeAtCapacity on EITHER path — cores OR RAM (for paid, both mean
	// "node full"; contrast the free pair above, which deliberately does NOT
	// count a RAM refusal as busy). Cumulative since process start,
	// node-local, reset on restart — the operator's peak-pressure
	// thermometer (spec §2.6). Free wakes never move this pair and vice versa.
	PaidWakeAttempts, PaidWakeBusy uint64
	// RecentPaidRefusals names the servers behind PaidWakeBusy: the last
	// paidRefusalRingSize paid admissions this node refused, oldest first.
	// The counter is a thermometer; this is the patient list. It exists
	// because on an agent node no other surface carries the identity — a
	// player's join reaches lifecycle.admit through the agent's own
	// EdgeService, so the control plane sees no error, no id, nothing but
	// this counter ticking up one minute later.
	RecentPaidRefusals []PaidRefusal
	// BusyCores/MaxThrottlePct/ContentionAt are the node's contention reading
	// (spec 2026-09-09 §3.1.3) — measurements, not reservations: the summed
	// ACTUAL core usage of the running game containers taken at the newest of
	// each server's latest fresh sample (optimistic freshness), the worst
	// per-container cgroup throttle in that set, and when it was taken. Zero
	// ContentionAt = no reading (nil hook, a collector with nothing fresh to
	// report, or an agent predating the wire fields) — never read it as
	// "idle". MaxThrottlePct is -1 when CPU was measured but no container
	// carried a throttle figure; that is a reading too, and is deliberately
	// not clamped to 0 (which would mean "measured, no throttle").
	//
	// Non-additive: never sum these across nodes — a fleet-wide worst throttle
	// or reading timestamp is a number nobody measured (see internal/api/
	// regions.go, which deliberately omits them from the region total).
	BusyCores      float64
	MaxThrottlePct float64
	ContentionAt   time.Time
	// CurseForgeEnabled mirrors ControllerConfig.CurseForgeEnabled. See there.
	CurseForgeEnabled bool
}

// Refusal reasons: which of the two budgets was full when a paid admission
// was refused. Both surface as ErrNodeAtCapacity to the caller (for a paid
// server both mean "node full"), so this is the only place the distinction
// survives — and it is the difference between "add RAM" and "add cores" when
// an operator reads the alert.
const (
	RefusalReasonCores = "cores"
	RefusalReasonRAM   = "ram"
)

// paidRefusalRingSize bounds the per-node refusal tail. Sized for a
// diagnostic read, not a log: the control side polls capacity every minute
// (cmd/controlplane/main.go wires capwatch.Run at time.Minute), so 16 covers
// a burst well past what one alert can usefully name, and a node hammered
// harder than that has already said what it needs to say.
const paidRefusalRingSize = 16

// PaidRefusal is one refused paid admission, kept node-locally so the
// operator alert can name the server that failed to start.
type PaidRefusal struct {
	// Seq is PaidWakeBusy's value at the moment of this refusal. It is
	// monotonic within a node process, which is what lets the control side
	// consume each entry exactly once (it remembers the last Seq it saw per
	// node) rather than re-reporting the whole ring every poll. It resets to
	// 0 with the counter when the agent restarts — the control side treats a
	// Seq that went backwards as a restart, not as new refusals.
	Seq      uint64
	ServerID string
	Plan     string // "metered" | "flat" — never "free" (that pool has its own counters)
	RamMB    int
	CPUs     float64
	Reason   string // RefusalReasonCores | RefusalReasonRAM
	At       time.Time
}

type controller struct {
	store ServerStore
	eng   Engine
	probe Prober
	cfg   ControllerConfig

	mu    sync.Mutex
	locks map[string]*sync.Mutex

	// capMu serializes capacity admission so concurrent EnsureRunning calls
	// can't both pass the check and over-commit the node.
	capMu sync.Mutex
	// freeWakeAttempts/freeWakeBusy are the collision-rate counters (scale-up
	// spec §3.4), guarded by capMu alongside the admission math they observe.
	freeWakeAttempts, freeWakeBusy uint64
	// paidWakeAttempts/paidWakeBusy are the peak-pressure counters (spec
	// §2.6), guarded by capMu alongside the admission math they observe.
	paidWakeAttempts, paidWakeBusy uint64
	// paidRefusals is the bounded identity tail behind paidWakeBusy (oldest
	// first), guarded by capMu like the counters it annotates — every append
	// happens in the same critical section as the increment, so the ring and
	// the counter can never disagree about what Seq means.
	paidRefusals []PaidRefusal

	// bakeMu guards bakeFails — per-server backoff for failing bakes (bake.go).
	bakeMu    sync.Mutex
	bakeFails map[string]*bakeBackoff

	// startMu guards startFails — per-server consecutive boot-failure counts +
	// last attempt time, in-memory (mirrors bakeFails). Drives the cooldown gate
	// and latch threshold; the latch itself is persisted as state==start_failed.
	startMu    sync.Mutex
	startFails map[string]*startFailState
}

// startFailState tracks consecutive boot failures for one server.
type startFailState struct {
	count int
	last  time.Time
}

func NewController(store ServerStore, eng Engine, probe Prober, cfg ControllerConfig) *controller {
	if cfg.StartFailLatchThreshold <= 0 {
		cfg.StartFailLatchThreshold = 3
	}
	if cfg.StartFailCooldown <= 0 {
		cfg.StartFailCooldown = 5 * time.Minute
	}
	return &controller{
		store:      store,
		eng:        eng,
		probe:      probe,
		cfg:        cfg,
		locks:      map[string]*sync.Mutex{},
		bakeFails:  map[string]*bakeBackoff{},
		startFails: map[string]*startFailState{},
	}
}

// lockFor returns the per-server mutex, creating it on first use.
func (c *controller) lockFor(id string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.locks[id]
	if !ok {
		m = &sync.Mutex{}
		c.locks[id] = m
	}
	return m
}

// bumpStartFail increments the consecutive-failure counter for id and records
// the time of last failure. Returns the new count.
func (c *controller) bumpStartFail(id string) int {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	s := c.startFails[id]
	if s == nil {
		s = &startFailState{}
		c.startFails[id] = s
	}
	s.count++
	s.last = time.Now()
	return s.count
}

// resetStartFail clears the consecutive-failure record for id (called on
// successful start so a later crash starts a fresh count).
func (c *controller) resetStartFail(id string) {
	c.startMu.Lock()
	delete(c.startFails, id)
	c.startMu.Unlock()
}

// startFailInfo returns the current failure count and last-failure time for id.
// Returns (0, zero-Time) when no failures have been recorded.
func (c *controller) startFailInfo(id string) (count int, last time.Time) {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if s := c.startFails[id]; s != nil {
		return s.count, s.last
	}
	return 0, time.Time{}
}

// usedCPUs returns the summed guaranteed cpus of active PAID (non-free-plan)
// servers on this controller's node — the sum checked against the paid budget
// (Cap.Cores - Cap.HeadroomCores). Free-plan servers are deliberately excluded:
// they draw from the wholly separate FreePoolCores budget, so free-tier load
// can never erode the paid capacity guarantee (spec §5a, the free-tier moat).
// Falls back to count × CpusPerServer (treating every active server as paid)
// when the store doesn't implement cpuSummer.
func (c *controller) usedCPUs() float64 {
	if s, ok := c.store.(cpuSummer); ok {
		return s.RunningCPUsForNodePlan(c.cfg.NodeID, false, func(ram int) float64 {
			return c.cfg.CPUTiers.CPUsForRAM(ram, c.cfg.CpusPerServer)
		})
	}
	count, _ := c.store.RunningAllocationForNode(c.cfg.NodeID)
	return float64(count) * c.cfg.CpusPerServer
}

// usedFreeCPUs returns the summed guaranteed cpus of active free-plan servers
// on this controller's node — the mirror of usedCPUs for the free pool, checked
// against Cap.FreePoolCores alone. Returns 0 when the store doesn't implement
// cpuSummer (no free-tier accounting without it, so FreePoolCores stays unused
// by a legacy store).
func (c *controller) usedFreeCPUs() float64 {
	if s, ok := c.store.(cpuSummer); ok {
		return s.RunningCPUsForNodePlan(c.cfg.NodeID, true, func(ram int) float64 {
			return c.cfg.CPUTiers.CPUsForRAM(ram, c.cfg.CpusPerServer)
		})
	}
	return 0
}

// EnsureRunning guarantees the server is RUNNING and returns its addr. It blocks
// until the server is ready (or the start fails). The wake-on-join proxy and the
// bake worker use this path — both need the server actually up before they
// proceed. The panel uses StartAsync instead (non-blocking).
func (c *controller) EnsureRunning(ctx context.Context, id string) (string, error) {
	l := c.lockFor(id)
	l.Lock()
	addr, container, started, err := c.admit(ctx, id, l, false)
	if err != nil || !started {
		// admit unlocks on every early return (already-running, gate failure)
		return addr, err
	}
	// admit returned with the lock still held and the container starting.
	return c.readyLoop(ctx, id, container, l)
}

// StartAsync admits the server synchronously (all start gates apply, returning
// their errors to the caller) and then runs the readiness loop in the
// background. It returns as soon as the server is marked Starting, so the panel
// RPC does not block on the full boot — LivePoller surfaces progress. The
// background goroutine owns the per-server lock for the duration of the readiness
// loop (handed off from admit), so a concurrent Hibernate serializes correctly.
func (c *controller) StartAsync(ctx context.Context, id string) error {
	l := c.lockFor(id)
	l.Lock()
	_, container, started, err := c.admit(ctx, id, l, true)
	if err != nil || !started {
		// admit already unlocked (already-running or gate failure).
		return err
	}
	// admit returned with the lock held; hand it to the goroutine, which unlocks
	// it via readyLoop's defer. Use Background: the start must outlive the request.
	go c.readyLoop(context.Background(), id, container, l)
	return nil
}

// admit runs the synchronous start gates under the held lock l. On any path that
// does NOT hand off to a readiness loop (already running, gate failure, engine
// start error) it unlocks l before returning. When it returns started==true the
// lock is STILL HELD and the caller (EnsureRunning or StartAsync) owns it.
func (c *controller) admit(ctx context.Context, id string, l *sync.Mutex, manual bool) (addr, container string, started bool, err error) {
	b, ok := c.store.Get(id)
	if !ok {
		l.Unlock()
		return "", "", false, fmt.Errorf("unknown server %q", id)
	}
	if b.State == StateRunning {
		l.Unlock()
		return b.Addr, "", false, nil
	}
	if !CanTransition(b.State, StateStarting) {
		l.Unlock()
		return "", "", false, fmt.Errorf("cannot start from %v", b.State)
	}
	// Start-failure latch + cooldown. A manual start (panel) always proceeds and
	// clears any latch — the owner is actively retrying. An auto wake (proxy join /
	// bake) is refused while latched, or while still inside the post-failure cooldown.
	if manual {
		c.resetStartFail(id)
		if c.cfg.RecordStartError != nil {
			c.cfg.RecordStartError(id, "")
		}
	} else {
		if b.State == StateStartFailed {
			l.Unlock()
			return "", "", false, ErrStartFailedLatched
		}
		if count, last := c.startFailInfo(id); count > 0 && time.Since(last) < c.cfg.StartFailCooldown {
			l.Unlock()
			return "", "", false, ErrStartCoolingDown
		}
	}
	// Per-server disk-quota gate (ADR-0020 §3): refuse to wake a server flagged
	// over its data-dir cap. Cheap bool from the cached record (no du in the hot
	// path); the sweep clears the flag once the owner frees space.
	if b.QuotaExceeded {
		l.Unlock()
		return "", "", false, ErrOverQuota
	}
	// Disk floor gate (ADR-0020 §1.3): refuse to start/bake when the node is
	// below the free-disk floor. Fail open on a FreeDiskMB error — a transient
	// statfs failure shouldn't block starts (mirrors the CreateServer gate).
	if c.cfg.MinFreeDiskMB > 0 && c.cfg.FreeDiskMB != nil {
		if free, err := c.cfg.FreeDiskMB(c.cfg.DataRoot); err == nil && free < c.cfg.MinFreeDiskMB {
			l.Unlock()
			if c.cfg.OnLowDisk != nil {
				c.cfg.OnLowDisk(free, c.cfg.MinFreeDiskMB)
			}
			return "", "", false, ErrNodeLowOnDisk
		}
	}
	// Frozen-account gate (admin-ops, slice 3): refuse to wake a server whose
	// owner has been frozen by an operator. Checked FIRST among the account
	// gates — before balance/email — so a freeze always wins regardless of
	// funding or verification state.
	if c.cfg.AccountFrozen != nil && c.cfg.AccountFrozen(ctx, b.AccountID) {
		l.Unlock()
		return "", "", false, ErrAccountFrozen
	}
	// Node-transfer gate: while this server's data is being copied to another
	// node, waking it here would make the destination's copy stale. Cheap
	// check before capMu, like the other account gates above; nil = no gate.
	if c.cfg.Moving != nil && c.cfg.Moving(id) {
		l.Unlock()
		return "", "", false, ErrServerMoving
	}
	// Economic + email-verify gates (ADR-0020): refuse to wake a server whose
	// owner has a non-positive balance or unverified email. Cheap checks done
	// before taking the capacity mutex; nil-guarded so they're skipped when unset.
	if c.cfg.BalanceOK != nil && !c.cfg.BalanceOK(b.AccountID) {
		l.Unlock()
		return "", "", false, ErrInsufficientBalance
	}
	if c.cfg.EmailVerifiedOK != nil && !c.cfg.EmailVerifiedOK(b.AccountID) {
		l.Unlock()
		return "", "", false, ErrEmailNotVerified
	}
	// Free-tier grant gate (spec §5a): a free-plan server whose account has used
	// up its monthly awake-seconds grant is refused BEFORE capacity math — same
	// "cheap check before the mutex" placement as balance/email above. Gated on
	// b.Plan == "free" so a paid server of the same account is never affected
	// (the grant ceiling applies only to the free-plan server itself).
	if b.Plan == "free" && c.cfg.FreeGrantOK != nil && !c.cfg.FreeGrantOK(b.AccountID) {
		l.Unlock()
		return "", "", false, ErrFreeGrantExhausted
	}
	// Monthly spend-cap gate (spec 2026-07-07): a metered-plan server whose
	// account has reached its configured monthly spend ceiling is refused
	// BEFORE capacity math — same placement as the free-grant gate above, but
	// keyed on b.Plan == "metered" (flat/free are never spend-cap-blocked) and
	// fail-OPEN by contract (the SpendCapOK closure itself decides to allow on
	// any read error or an unset cap — see main.go's implementation).
	if b.Plan == "metered" && c.cfg.SpendCapOK != nil && !c.cfg.SpendCapOK(b.AccountID) {
		l.Unlock()
		return "", "", false, ErrSpendCapReached
	}
	// Capacity admission (the honesty invariant): refuse to wake a server whose
	// guaranteed cpu/ram would over-commit the node. Two fully separate CPU
	// budgets — paid (Cores-HeadroomCores-FreePoolCores) and free
	// (FreePoolCores) — so a free-plan wake is checked only against the free
	// pool (no headroom subtraction; the pool is already carved out) and never
	// contends with, or counts toward, the paid sum, and vice versa (spec §5a,
	// the free-tier moat). The paid ceiling is SUBTRACTIVE (design resolution,
	// I4): FreePoolCores is carved OUT of the paid budget, not stacked on top,
	// so the physical worst case (paid + free both full) can never exceed
	// Cores-HeadroomCores — the same combined guarantee that existed before
	// the free tier (config validation keeps FreePoolCores <= Cores-Headroom,
	// so this ceiling never goes negative). RAM stays ONE shared check across
	// every plan — total node memory is honestly shared, not partitioned. Run
	// under capMu and mark the server Starting inside the lock so concurrent
	// admissions serialize and the just-admitted server is counted before the
	// next caller checks.
	c.capMu.Lock()
	_, ramMB := c.store.RunningAllocationForNode(c.cfg.NodeID)
	newCPUs := c.cfg.CPUTiers.CPUsForRAM(b.RamMB, c.cfg.CpusPerServer)
	overRAM := ramMB+b.RamMB > c.cfg.Cap.RAMMB
	var overCores bool
	cpuErr := ErrNodeAtCapacity
	if b.Plan == "free" {
		c.freeWakeAttempts++ // collision-rate denominator (scale-up spec §3.4)
		overCores = c.usedFreeCPUs()+newCPUs > c.cfg.Cap.FreePoolCores
		cpuErr = ErrFreePoolBusy
	} else {
		c.paidWakeAttempts++ // peak-pressure denominator (spec §2.6)
		overCores = c.usedCPUs()+newCPUs > c.cfg.Cap.Cores-c.cfg.Cap.HeadroomCores-c.cfg.Cap.FreePoolCores
	}
	if overRAM {
		if b.Plan != "free" {
			c.paidWakeBusy++ // RAM-full refusal is node-full for paid (spec §2.6)
			c.recordPaidRefusalLocked(b, newCPUs, RefusalReasonRAM)
		}
		c.capMu.Unlock()
		l.Unlock()
		return "", "", false, ErrNodeAtCapacity
	}
	if overCores {
		if b.Plan == "free" {
			c.freeWakeBusy++ // honest busy refusal (numerator)
		} else {
			c.paidWakeBusy++ // cores-full refusal is node-full for paid (spec §2.6)
			c.recordPaidRefusalLocked(b, newCPUs, RefusalReasonCores)
		}
		c.capMu.Unlock()
		l.Unlock()
		return "", "", false, cpuErr
	}
	c.store.SetState(id, StateStarting) // count this server as active before releasing
	c.capMu.Unlock()
	if c.cfg.PreStart != nil {
		if err := c.cfg.PreStart(ctx, id); err != nil {
			c.store.SetState(id, StateHibernated)
			l.Unlock()
			return "", "", false, fmt.Errorf("pre-start %q: %w", id, err)
		}
	}
	if err := c.eng.Start(ctx, b.Container); err != nil {
		c.store.SetState(id, StateHibernated)
		l.Unlock()
		return "", "", false, err
	}
	return b.Addr, b.Container, true, nil
}

// readyLoop probes until the server is ready or the start times out, then
// unlocks l. It assumes l is held and the container is already starting.
func (c *controller) readyLoop(ctx context.Context, id, container string, l *sync.Mutex) (string, error) {
	defer l.Unlock()
	b, ok := c.store.Get(id)
	if !ok {
		// The record vanished (deleted/evicted) after admit started the container.
		// Use the container name captured by admit — not b.Container, which is the
		// zero value here — so abortStart actually stops the just-started container
		// instead of no-oping and leaking it against the capacity invariant.
		// This is not the server's fault (record gone), so no failure is recorded.
		c.abortStart(id, container)
		return "", fmt.Errorf("unknown server %q", id)
	}
	timeout := c.cfg.StartTimeout
	if b.Modded && c.cfg.StartTimeoutModded > 0 {
		timeout = c.cfg.StartTimeoutModded
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c.cfg.ReportStartup != nil {
			if logs, err := c.eng.Logs(ctx, b.Container, 200); err == nil {
				c.cfg.ReportStartup(id, logs, b.Modded)
			}
		}
		if c.probe.Ready(ctx, b.Addr, c.cfg.WantsProxyHeader != nil && c.cfg.WantsProxyHeader(id)) {
			if c.cfg.ClearStartup != nil {
				c.cfg.ClearStartup(id)
			}
			c.store.SetState(id, StateRunning)
			recovered := false
			if count, _ := c.startFailInfo(id); count > 0 {
				c.resetStartFail(id)
				recovered = true
			}
			// Clear any persisted start_error unconditionally: the in-memory counter is
			// lost on a control-plane restart, so a count==0 success could otherwise
			// leave a stale failure tail showing in the panel for a server that started fine.
			if c.cfg.RecordStartError != nil {
				c.cfg.RecordStartError(id, "")
			}
			if recovered && c.cfg.OnStartRecovered != nil {
				c.cfg.OnStartRecovered(id)
			}
			if c.cfg.OnTransition != nil {
				c.cfg.OnTransition(id, StateRunning)
			}
			return b.Addr, nil
		}
		// Fail fast if the container exited during startup (crash / bad config)
		// instead of polling a dead container for the whole StartTimeout (up to 10m
		// on modded servers). A Status error means the state is unknown — keep
		// polling rather than killing a healthy start. The exit code and log tail
		// go to RecordStartError; the caller surfaces a neutral "failed to start".
		if st, err := c.eng.Status(ctx, b.Container); err == nil && st != ContainerRunning {
			code, _ := c.eng.Wait(ctx, b.Container) // already exited → returns immediately
			tail, _ := c.eng.Logs(ctx, b.Container, 60)
			log.Printf("start: server %s: container exited during startup (status=%s, exit code %d)", id, st, code)
			c.failStart(id, b.Container, fmt.Sprintf("exited during startup (exit code %d):\n%s", code, tail))
			return "", fmt.Errorf("server %q failed to start", id)
		}
		select {
		case <-ctx.Done():
			// Context cancellation is not the server's fault; don't record a failure.
			c.abortStart(id, b.Container)
			return "", ctx.Err()
		case <-time.After(c.cfg.PollInterval):
		}
	}
	tail, _ := c.eng.Logs(ctx, b.Container, 60)
	c.failStart(id, b.Container, fmt.Sprintf("not ready within %s:\n%s", timeout, tail))
	return "", fmt.Errorf("server %q not ready within %s", id, timeout)
}

// abortStart stops the just-started container and reverts to hibernated WITHOUT
// recording a failure or bumping the counter — for cancellations / vanished
// records where the server itself is not at fault.
func (c *controller) abortStart(id, container string) {
	if c.cfg.ClearStartup != nil {
		c.cfg.ClearStartup(id)
	}
	_ = c.eng.Stop(context.Background(), container)
	c.store.SetState(id, StateHibernated)
}

// failStart records a real boot failure: persists the reason (+log tail), bumps
// the in-memory consecutive-fail counter, stops the container (capacity
// invariant), and either latches into start_failed (>= threshold) or reverts to
// hibernated for a cooled retry.
//
// The raw reason/log tail is stored unmodified — plain-language cause
// translation (e.g. naming a vendor outage that killed the boot before plugins
// even loaded, per the 2026-07-16 fill.papermc.io incident) lives in
// internal/diag, which is the sole source of every customer-facing surface
// (panel summary/suggestion, Discord alerts). Duplicating that logic here would
// only reach the collapsed raw-log view and drift from the diag rule table.
func (c *controller) failStart(id, container, reason string) {
	if c.cfg.ClearStartup != nil {
		c.cfg.ClearStartup(id)
	}
	_ = c.eng.Stop(context.Background(), container)
	if c.cfg.RecordStartError != nil {
		c.cfg.RecordStartError(id, reason)
	}
	if c.bumpStartFail(id) >= c.cfg.StartFailLatchThreshold {
		c.store.SetState(id, StateStartFailed)
		if c.cfg.OnStartFailed != nil {
			c.cfg.OnStartFailed(id)
		}
		return
	}
	c.store.SetState(id, StateHibernated)
}

// stopLocked runs the actual stop sequence for a server whose state has
// already been set to STOPPING. Caller MUST hold the per-server lock.
// Mirrors the historical Hibernate body: best-effort PreStop flush, engine
// stop, then the terminal state transition (or the RUNNING rollback).
func (c *controller) stopLocked(ctx context.Context, id, container string) error {
	if c.cfg.PreStop != nil {
		_ = c.cfg.PreStop(ctx, id) // best-effort save-all flush; never blocks the stop
	}
	if err := c.eng.Stop(ctx, container); err != nil {
		// Stop failed — the container is most likely still running. Reset to
		// RUNNING so the state machine stays consistent and a later Hibernate
		// (or EnsureRunning early-return) behaves correctly, instead of leaving
		// a stuck STOPPING state.
		c.store.SetState(id, StateRunning)
		return err
	}
	c.store.SetState(id, StateHibernated)
	if c.cfg.OnTransition != nil {
		c.cfg.OnTransition(id, StateHibernated)
	}
	return nil
}

// Hibernate stops the server. It takes the same per-server lock, so it cannot
// run concurrently with an in-progress EnsureRunning.
func (c *controller) Hibernate(ctx context.Context, id string) error {
	l := c.lockFor(id)
	l.Lock()
	defer l.Unlock()

	b, ok := c.store.Get(id)
	if !ok {
		return fmt.Errorf("unknown server %q", id)
	}
	if b.State == StateHibernated {
		return nil
	}
	c.store.SetState(id, StateStopping)
	return c.stopLocked(ctx, id, b.Container)
}

// HibernateAsync submits a stop without blocking the caller. Fast path: the
// per-server lock is free — STOPPING is set synchronously (the panel's
// GetServer right after already shows the honest state) and the stop runs in
// a goroutine owning the lock. Slow path: the lock is held (an in-flight
// readyLoop of an unfinished start holds it for up to StartTimeout) — the
// whole job queues in a goroutine so the submit never blocks; state stays
// honestly as-is until the lock frees.
func (c *controller) HibernateAsync(ctx context.Context, id string) error {
	if _, ok := c.store.Get(id); !ok {
		return fmt.Errorf("unknown server %q", id)
	}
	l := c.lockFor(id)
	if l.TryLock() {
		b, ok := c.store.Get(id) // re-read under the lock
		if !ok || b.State == StateHibernated {
			l.Unlock()
			return nil
		}
		c.store.SetState(id, StateStopping)
		go func() {
			defer l.Unlock()
			if err := c.stopLocked(context.Background(), id, b.Container); err != nil {
				log.Printf("lifecycle: async stop %s: %v", id, err)
			}
		}()
		return nil
	}
	go func() {
		l.Lock()
		defer l.Unlock()
		b, ok := c.store.Get(id)
		if !ok || b.State == StateHibernated {
			return
		}
		c.store.SetState(id, StateStopping)
		if err := c.stopLocked(context.Background(), id, b.Container); err != nil {
			log.Printf("lifecycle: async stop %s (queued): %v", id, err)
		}
	}()
	return nil
}

// restartAfterStop is the shared background body for RestartAsync, run under
// the per-server lock l right after the caller has set the record to
// STOPPING: stop the container via stopLocked, release the lock, then reuse
// the self-locking StartAsync so all start gates and the readiness loop
// behave exactly like a manual start. Both RestartAsync submit paths (lock
// free / lock held) fold into this single body so the stop-then-start
// sequence exists exactly once. Unlocks l exactly once on every path.
func (c *controller) restartAfterStop(l *sync.Mutex, id, container string) {
	// context.Background(): the stop-then-start must outlive the original
	// request context (the caller's HTTP request is long gone by the time the
	// background start gates and readiness loop run) — same detach rationale
	// as HibernateAsync's background work above.
	if err := c.stopLocked(context.Background(), id, container); err != nil {
		l.Unlock()
		log.Printf("lifecycle: async restart %s: stop failed: %v", id, err)
		return
	}
	l.Unlock()
	if err := c.StartAsync(context.Background(), id); err != nil {
		log.Printf("lifecycle: async restart %s: start refused: %v", id, err)
		if c.cfg.RecordStartError != nil {
			c.cfg.RecordStartError(id, err.Error())
		}
	}
}

// RestartAsync submits stop-then-start without blocking. Submit-time
// validation only covers what the caller can act on (unknown id, not
// running); everything after runs in the background (restartAfterStop): the
// stop phase reuses stopLocked, the start phase reuses the self-locking
// StartAsync so all start gates and the readiness loop behave exactly like a
// manual start. A start-gate refusal is recorded via RecordStartError — the
// server then honestly rests in HIBERNATED with a visible start_error.
//
// Mirrors HibernateAsync's fast/slow-path split: fast path sets STOPPING
// synchronously (so the panel's immediate GetServer is honest) when the
// per-server lock is free; slow path (an in-flight readyLoop holds the lock)
// queues the whole job in a goroutine so the submit never blocks.
func (c *controller) RestartAsync(ctx context.Context, id string) error {
	b, ok := c.store.Get(id)
	if !ok {
		return fmt.Errorf("unknown server %q", id)
	}
	if b.State != StateRunning {
		return fmt.Errorf("restart needs a running server (state %v)", b.State)
	}
	l := c.lockFor(id)
	if l.TryLock() {
		bb, ok := c.store.Get(id) // re-read under the lock
		if !ok || bb.State != StateRunning {
			l.Unlock()
			return fmt.Errorf("restart needs a running server")
		}
		c.store.SetState(id, StateStopping)
		go c.restartAfterStop(l, id, bb.Container)
		return nil
	}
	go func() {
		l.Lock()
		bb, ok := c.store.Get(id)
		if !ok || bb.State != StateRunning {
			l.Unlock()
			return
		}
		c.store.SetState(id, StateStopping)
		c.restartAfterStop(l, id, bb.Container)
	}()
	return nil
}

// CapacitySnapshot returns a node-wide reading of usable vs. used cores and RAM,
// for transparency in the panel and public /status page, and to gate create/start
// before admission fails. CoresUsed is the TOTAL across paid+free (see the
// CapacitySnapshot doc comment) — the honest transparency number; admission
// itself (admit()) uses the split PaidCoresUsed/FreeCoresUsed math, not this total.
func (c *controller) CapacitySnapshot() CapacitySnapshot {
	count, ramMB := c.store.RunningAllocationForNode(c.cfg.NodeID)
	paid := c.usedCPUs()
	free := c.usedFreeCPUs()
	// freeWakeAttempts/freeWakeBusy and paidWakeAttempts/paidWakeBusy are
	// mutated under capMu in admit(); take the same lock to copy them so this
	// snapshot never observes a torn read.
	c.capMu.Lock()
	attempts, busy := c.freeWakeAttempts, c.freeWakeBusy
	paidAttempts, paidBusy := c.paidWakeAttempts, c.paidWakeBusy
	// Copy, don't alias: the caller reads this snapshot outside capMu (and on
	// the agent it is marshalled onto the wire), while admit() keeps appending
	// to the ring underneath.
	refusals := append([]PaidRefusal(nil), c.paidRefusals...)
	c.capMu.Unlock()
	// Contention is measured, not reserved: it comes from the stats collector,
	// not from capMu's counters, so it is read outside the lock. !ok = no
	// reading at all — leave all three zero rather than reporting a fabricated
	// idle node.
	var busyCores, throttlePct float64
	var contentionAt time.Time
	if c.cfg.Contention != nil {
		if b, t, at, ok := c.cfg.Contention(); ok {
			busyCores, throttlePct, contentionAt = b, t, at
		}
	}
	return CapacitySnapshot{
		CoresUsable:        c.cfg.Cap.Cores - c.cfg.Cap.HeadroomCores,
		CoresUsed:          paid + free,
		PaidCoresUsed:      paid,
		FreeCoresUsed:      free,
		FreePoolCores:      c.cfg.Cap.FreePoolCores,
		RAMUsableMB:        c.cfg.Cap.RAMMB,
		RAMUsedMB:          ramMB,
		ActiveServers:      count,
		CpusPerServer:      c.cfg.CpusPerServer,
		FreeWakeAttempts:   attempts,
		FreeWakeBusy:       busy,
		PaidWakeAttempts:   paidAttempts,
		PaidWakeBusy:       paidBusy,
		RecentPaidRefusals: refusals,
		BusyCores:          busyCores,
		MaxThrottlePct:     throttlePct,
		ContentionAt:       contentionAt,
		CurseForgeEnabled:  c.cfg.CurseForgeEnabled,
	}
}

// recordPaidRefusalLocked appends one refusal to the bounded ring. Must be
// called with capMu held, immediately after the matching paidWakeBusy++, so
// Seq is exactly the counter value this refusal produced.
func (c *controller) recordPaidRefusalLocked(b ServerRecord, cpus float64, reason string) {
	c.paidRefusals = append(c.paidRefusals, PaidRefusal{
		Seq:      c.paidWakeBusy,
		ServerID: b.ID,
		Plan:     b.Plan,
		RamMB:    b.RamMB,
		CPUs:     cpus,
		Reason:   reason,
		At:       time.Now(),
	})
	if n := len(c.paidRefusals); n > paidRefusalRingSize {
		// Drop the oldest. Re-slicing alone would keep the whole backing
		// array alive and grow it forever under sustained pressure.
		c.paidRefusals = append(c.paidRefusals[:0], c.paidRefusals[n-paidRefusalRingSize:]...)
	}
}
