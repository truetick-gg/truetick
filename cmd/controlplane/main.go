package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"text/template"
	"time"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"mchost/internal/api"
	"mchost/internal/assistant"
	"mchost/internal/backup"
	"mchost/internal/billing"
	"mchost/internal/bootstrap"
	"mchost/internal/capwatch"
	"mchost/internal/catalog"
	"mchost/internal/clouddns"
	"mchost/internal/cluster"
	"mchost/internal/clustersvc"
	"mchost/internal/diag"
	"mchost/internal/diagnose"
	"mchost/internal/edgesvc"
	"mchost/internal/email"
	"mchost/internal/files"
	"mchost/internal/fleet"
	clusterv1pb "mchost/internal/genpb/cluster/v1"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/idle"
	"mchost/internal/install"
	"mchost/internal/lifecycle"
	"mchost/internal/mcbuilds"
	"mchost/internal/mcversions"
	"mchost/internal/memwatch"
	"mchost/internal/modcheck"
	"mchost/internal/nodeca"
	"mchost/internal/nodereg"
	"mchost/internal/obs"
	"mchost/internal/payments"
	"mchost/internal/provision"
	"mchost/internal/quota"
	"mchost/internal/rcon"
	"mchost/internal/rebalance"
	"mchost/internal/registry"
	"mchost/internal/scheduler"
	"mchost/internal/servericon"
	"mchost/internal/servermove"
	"mchost/internal/serverstats"
	"mchost/internal/startup"
	"mchost/internal/store"
)

// backupQuiesceTimeout bounds the RCON connection that flushes and pauses world
// saves before a snapshot (both the control node's quiescer here and the agent's
// in agent.go). It is deliberately far above the 3s the console and the stats
// collector use, because `save-all flush` withholds its RCON reply until the
// save actually finishes, and that time is proportional to the world.
//
// Measured on eu-2, 2026-08-07 (three runs each): ashsmp, 20 GB world —
// 3.4s / 3.8s / 3.4s; firsmp — 0.29s; titanevents — 0.01s. So the old 3s
// budget missed by a hair on exactly one server in the fleet: the largest one,
// whose backups matter most. Every one of its snapshots was silently taken
// against a live, unquiesced world, which is what fed the tar the growing
// file that copyExactly now absorbs (internal/backup, same branch).
//
// 60s is a ceiling, not an expectation — it caps a hung RCON while leaving
// room for a world several times slower than the worst one measured. The
// snapshot it guards already runs under a 30-minute op ceiling.
const backupQuiesceTimeout = 60 * time.Second

// apiKeyOK compares a presented api key against the configured one in constant
// time, mirroring the gRPC interceptor's check so the raw HTTP handlers don't
// leak key bytes via timing.
func apiKeyOK(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// crashAlertDedup suppresses a repeat operator alert only when the FULL
// reason string — "crash: exit N" plus the (capped, end-anchored) log tail
// built by crashReason — repeats byte-for-byte for the same server within
// cooldown. It is keyed on (id, reason), the same shape ControlServer's
// notifyCrash uses for remote-agent crashes (internal/clustersvc/controlserver.go,
// crashMark/crashSeen); that mechanism lives on ControlServer, which is only
// constructed when cluster transport is configured (cfg.Cluster.CACert etc.)
// and isn't reachable from the local reconciler's OnCrashDetected hook, which
// fires on every control node regardless.
//
// Because reason carries the log tail, this does NOT collapse a
// wake→crash→wake loop of an ordinary Minecraft server: Paper/Vanilla
// timestamp every console line, so two crashes almost never produce a
// byte-identical tail even for the same underlying cause — each still
// alerts. What it DOES suppress is an exact repeat whose tail happens to be
// stable or empty — e.g. a broken plugin that exits before the JVM prints
// anything, or two crash-log reads that both timed out and returned "" (see
// reconcile.go's bounded Logs call). It also does NOT collapse a
// multi-server event (e.g. a host reboot flipping every server on the node
// in one reconcile pass) — keyed on id, each server still alerts once, by
// design. Safe for concurrent use.
type crashAlertDedup struct {
	mu       sync.Mutex
	seen     map[string]crashAlertMark
	cooldown time.Duration
	now      func() time.Time
}

type crashAlertMark struct {
	reason string
	at     time.Time
}

func newCrashAlertDedup(cooldown time.Duration, now func() time.Time) *crashAlertDedup {
	if now == nil {
		now = time.Now
	}
	return &crashAlertDedup{seen: map[string]crashAlertMark{}, cooldown: cooldown, now: now}
}

// allow reports whether (id, reason) should alert now, exactly mirroring
// notifyCrash: an identical repeat inside cooldown returns false and leaves
// the recorded mark untouched (the window is anchored to the last ALLOWED
// alert, not extended by every suppressed attempt); anything else — a new
// reason, a different server, or the cooldown elapsed — records the mark and
// returns true.
func (d *crashAlertDedup) allow(id, reason string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if prev, ok := d.seen[id]; ok && prev.reason == reason && d.cooldown > 0 && d.now().Sub(prev.at) < d.cooldown {
		return false
	}
	d.seen[id] = crashAlertMark{reason: reason, at: d.now()}
	return true
}

// randomHex returns n random bytes encoded as a lowercase hex string (2n chars).
// Used by the fleet manager's idgen to produce short, collision-resistant node IDs.

// Falls back to a nanosecond timestamp on crypto/rand failure (uniqueness backstopped
// by the fleet store's upsert-on-conflict semantics).
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "x" + fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// parseUploadSize reads the panel-forwarded x-upload-size header (the browser's
// Content-Length). A missing, zero, negative, or unparseable value returns 0,
// which tells the write layer to skip the exact-size integrity check.
func parseUploadSize(h http.Header) int64 {
	v := h.Get("x-upload-size")
	if v == "" {
		return 0
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// countingResponseWriter wraps http.ResponseWriter and tracks whether any bytes
// have been flushed to the client. This is used by the backup-download handler
// to detect mid-stream errors: once bytes are on the wire we can no longer send
// an HTTP error status, so we panic(http.ErrAbortHandler) to force the net/http
// server to abort the connection — the client sees a truncated/broken transfer
// rather than a clean-but-silent 200.
type countingResponseWriter struct {
	http.ResponseWriter
	wrote bool
}

func (cw *countingResponseWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		cw.wrote = true
	}
	return cw.ResponseWriter.Write(p)
}

// worldImportError maps a failed world import upload (router.StageWorldImport,
// on this node or through the agent that holds the server) to the HTTP answer
// the world-import route sends. The panel shows the text to the owner as-is,
// so a refusal that has a reason answers with it; only a host-side failure is
// an opaque "internal error" (no path or internal detail). Until the final
// review of 2026-09-23 (B09, api-03) every agent refusal but Unavailable was
// "internal error".
func worldImportError(err error) (int, string) {
	// The route's own upload cap (worldImportMaxBytes, http.MaxBytesReader):
	// the refusal an oversized upload actually meets, because the nodes' own
	// spool caps are the same size and never see more. It comes back as the
	// read error itself, raw from a remote node and wrapped by this node's
	// spool; it used to fall through to "internal error" (DELTA review
	// 2026-09-23, world-import-over-cap).
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return http.StatusRequestEntityTooLarge, fmt.Sprintf("invalid archive: archive too large (max %d MB)", tooBig.Limit>>20)
	}
	switch {
	case errors.Is(err, backup.ErrTooLarge) || errors.Is(err, backup.ErrBadArchive):
		// This node's own extraction: the archive is oversized, malformed or
		// jail-violating → 400 with detail.
		return http.StatusBadRequest, "invalid archive: " + err.Error()
	case errors.Is(err, lifecycle.ErrServerMoving):
		// The router refuses a data write while a node move is in flight.
		return http.StatusConflict, lifecycle.ErrServerMovingBusyText
	}
	st, _ := status.FromError(err)
	switch st.Code() {
	case codes.Unavailable:
		return http.StatusServiceUnavailable, "node unavailable"
	case codes.Unimplemented:
		// An agent still on the release before the two-phase import (R-N4
		// B7b) does not know the method: a promote updates every node within
		// about a minute. Any other Unimplemented — "backups not configured
		// on this node" — is not fixed by waiting.
		if strings.HasPrefix(st.Message(), "unknown method") {
			return http.StatusServiceUnavailable, "the server's node is being updated. Try again in a few minutes"
		}
	case codes.InvalidArgument:
		// The agent's verdict on the archive, with the reason this node's
		// own extraction gives above. The agent's other InvalidArgument
		// answers (a malformed stream, a bad id) are this node's fault, not
		// the archive's, and stay "internal error".
		if reason, ok := strings.CutPrefix(st.Message(), clustersvc.ImportArchiveRefusal); ok {
			return http.StatusBadRequest, "invalid archive: " + reason
		}
	case codes.ResourceExhausted:
		// The agent's cap on the spooled upload itself. Not reachable from the
		// world-import route today: it forwards at most worldImportMaxBytes,
		// and the agent refuses only past the same 512 MiB (clustersvc
		// importWorldCap) — an oversized upload meets the route's own cap
		// above. Kept for the day the two caps differ.
		return http.StatusBadRequest, "invalid archive: archive too large"
	}
	return http.StatusInternalServerError, "internal error"
}

// worldImportAnswer maps the api service's answer — the snapshot budget
// before the upload, the import's second phase after it — to HTTP. Those
// answers are gRPC statuses whose messages are written for the owner; anything
// else is a host-side failure.
func worldImportAnswer(err error) (int, string) {
	st, ok := status.FromError(err)
	if !ok {
		return http.StatusInternalServerError, "internal error"
	}
	switch st.Code() {
	case codes.FailedPrecondition:
		return http.StatusConflict, st.Message()
	case codes.NotFound:
		return http.StatusNotFound, "not found"
	case codes.Unavailable:
		return http.StatusServiceUnavailable, st.Message()
	case codes.InvalidArgument:
		return http.StatusBadRequest, st.Message()
	case codes.Internal:
		return http.StatusInternalServerError, st.Message()
	}
	return http.StatusInternalServerError, "internal error"
}

// worldImportMaxBytes caps a world-import upload (the route's
// http.MaxBytesReader). The panel's ImportWorld form mirrors it as "512 MB".
const worldImportMaxBytes = 512 << 20

// worldImportDeps is what the world-import route needs from the control
// plane: the cache (server), the import slots (limiter), the server's guard
// (tryOp), the router (stage, discard) and the api service (preflight,
// commit).
type worldImportDeps struct {
	apiKey  string
	server  func(ctx context.Context, id string) (store.Server, bool)
	limiter *provision.ImportLimiter
	// tryOp claims the server's backup/restore/world-change guard (the api
	// service's BackupOpTryAcquire): an import replaces the whole /data, so a
	// snapshot or restore in flight must not be overwritten under it (R-N4
	// B2). It is held from before the upload until the import ends — past
	// the answer when the import's snapshot outlasts it (B7b).
	tryOp func(id string) (func(), bool)
	// preflight refuses, before the upload is read, an import whose safety
	// snapshot would not fit in the server's backup space (the api service's
	// WorldImportPreflight).
	preflight func(ctx context.Context, srv store.Server) error
	// stage streams the upload to the server's node, which extracts it beside
	// the data dir and leaves the data dir alone (router.StageWorldImport). It
	// answers that node: the rest of the import is addressed to it.
	stage func(ctx context.Context, id string, r io.Reader) (node string, err error)
	// discard drops what a failed stage may have left on the node
	// (router.DiscardWorldImport).
	discard func(ctx context.Context, node, id string) error
	// commit is the import's second phase — the snapshot, the swap, the
	// active world — and takes over the guard and the import slot (the api
	// service's CommitWorldImport).
	commit func(ctx context.Context, release func(), srv store.Server, node string) (api.ImportedWorlds, error)
}

// worldImportDiscardTimeout bounds the best-effort discard after a failed
// stage: the request's own context may be gone by then.
const worldImportDiscardTimeout = time.Minute

// worldImportHandler serves POST /v1/servers/{id}/world-import: a raw archive
// body (zip|tar.gz), outside the gateway because it can't take raw bytes.
// service-auth via x-api-key; the panel proxies with its own ownership check.
// Stopped servers only — the same precondition Restore enforces.
//
// The import runs in two phases (R-N4 B7b, ADR-0102). The upload is staged on
// the server's node — extracted beside its data dir, which the extraction
// validates and which it leaves alone — with no lifecycle lock held: a slow
// upload must not hold the server's start. Then, like a restore, under the
// lock: the server must still be stopped, its current files are snapshotted
// ("Before world import", 72 hours), and only then are the staged files
// swapped in. The snapshot's space is checked before the upload is read; an
// import whose snapshot outlasts the request answers 202 {"pending": true}.
//
// The limiter bounds concurrent imports: the node (local or remote) spools
// the stream and stages it, so unbounded concurrency makes one tenant's
// uploads a disk-full blast radius for ALL tenants. At most one import in
// flight per account (so a single tenant can't fan out concurrent transfers)
// plus a global backstop — the slot, like the guard, is held until the import
// ends, past the answer when it is still running. Acquire is non-blocking —
// we 503 immediately instead of queueing.
func worldImportHandler(d worldImportDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !apiKeyOK(req.Header.Get("x-api-key"), d.apiKey) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := req.PathValue("id")
		// Fast pre-checks before accepting up to 512 MB; the import checks the
		// state again under the lock, which is the authoritative gate. We also
		// learn the owning account here so the import limiter can cap
		// per-account concurrency.
		srv, ok := d.server(req.Context(), id)
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		// The panel names the account it authorized the upload for — the
		// server's owner. A server deleted and made again under the name by
		// another account in between is not that server (B7b delta review 2,
		// minor 4). Optional: a panel from before this release sends none.
		if acct := req.Header.Get("x-account-id"); acct != "" && acct != srv.AccountID {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if srv.State == "running" || srv.State == "starting" || srv.State == "stopping" {
			http.Error(w, api.WorldImportStoppedFirstText, http.StatusConflict)
			return
		}
		if ok, reason := d.limiter.Acquire(srv.AccountID); !ok {
			if reason == "account" {
				// One import per account, held until it is done — including
				// the minute a refused one takes to drop its staged files.
				http.Error(w, "another import for your account is still in progress. Try again when it finishes", http.StatusServiceUnavailable)
			} else {
				http.Error(w, "too many concurrent imports, try again shortly", http.StatusServiceUnavailable)
			}
			return
		}
		// The slot and the guard are let go here only until the commit takes
		// them over.
		handedOff := false
		releaseSlot := sync.OnceFunc(func() { d.limiter.Release(srv.AccountID) })
		defer func() {
			if !handedOff {
				releaseSlot()
			}
		}()
		// The guard before the body is read: a busy server answers at once
		// instead of after an upload of up to 512 MB.
		release, ok := d.tryOp(id)
		if !ok {
			http.Error(w, api.OpBusyText, http.StatusConflict)
			return
		}
		defer func() {
			if !handedOff {
				release()
			}
		}()
		if err := d.preflight(req.Context(), srv); err != nil {
			code, msg := worldImportAnswer(err)
			http.Error(w, msg, code)
			return
		}
		req.Body = http.MaxBytesReader(w, req.Body, worldImportMaxBytes)
		node, err := d.stage(req.Context(), id, req.Body)
		if err != nil {
			log.Printf("world import %s: stage on %q: %v", id, node, err)
			// Best effort: a stage that failed after its extraction finished —
			// the connection dropped at the very end — leaves the staged files
			// on the node. Still under the guard, so no other import's.
			if node != "" {
				dctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), worldImportDiscardTimeout)
				if derr := d.discard(dctx, node, id); derr != nil {
					log.Printf("world import %s: discard after a failed stage: %v", id, derr)
				}
				cancel()
			}
			code, msg := worldImportError(err)
			http.Error(w, msg, code)
			return
		}
		handedOff = true
		imported, err := d.commit(req.Context(), func() { release(); releaseSlot() }, srv, node)
		if status.Code(err) == codes.DeadlineExceeded {
			// Still running: its snapshot of a large server outlasted the
			// handoff wait. The panel says it started; the activity log will
			// say how it ended. Only "pending": a panel tab loaded before this
			// release reads found/active and would print a world report.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			if err := json.NewEncoder(w).Encode(struct {
				Pending bool `json:"pending"`
			}{true}); err != nil {
				log.Printf("world import %s: encode response: %v", id, err)
			}
			return
		}
		if err != nil {
			code, msg := worldImportAnswer(err)
			http.Error(w, msg, code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(imported); err != nil {
			log.Printf("world import %s: encode response: %v", id, err)
		}
	}
}

// rcon-backed console: dial the server's RCON port and run one command.
type rconConsole struct {
	creds   rcon.Credentials
	offset  int
	timeout time.Duration
}

func (c rconConsole) Run(_ context.Context, gameAddr, command string) (string, error) {
	ra, err := provision.RconAddr(gameAddr, c.offset)
	if err != nil {
		return "", err
	}
	conn, err := rcon.DialServer(ra, c.creds, c.timeout)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return conn.Exec(command)
}

// quotaStoreAdapter satisfies quota.Store over the registry cache. ListServers
// projects store rows to the minimal view the sweep needs; SetQuotaExceeded and
// SetServerDiskUsage go through the cache (write-through) so the start/bake gate
// and the panel display see updates without a staleness window.
type quotaStoreAdapter struct{ cache *registry.Cache }

func (a quotaStoreAdapter) ListServers(ctx context.Context) ([]quota.ServerView, error) {
	rows, err := a.cache.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]quota.ServerView, 0, len(rows))
	for _, r := range rows {
		out = append(out, quota.ServerView{ID: r.ID, AccountID: r.AccountID, State: r.State, QuotaExceeded: r.QuotaExceeded, RamMB: r.RamMB, OverrideMB: r.DiskQuotaMB})
	}
	return out, nil
}

func (a quotaStoreAdapter) SetQuotaExceeded(ctx context.Context, id string, exceeded bool) error {
	return a.cache.SetQuotaExceeded(ctx, id, exceeded)
}

func (a quotaStoreAdapter) SetServerDiskUsage(ctx context.Context, id string, mb int64) error {
	return a.cache.SetServerDiskUsage(ctx, id, mb)
}

// fleetStoreAdapter satisfies fleet.FleetStore over *store.Store, embedding it
// for every method except SetServerNode, which it routes through the registry
// cache instead (write-through). fleet.Manager.Drain used to call the raw
// store.SetServerNode directly, which bypassed the cache that both RPC
// routing (Router.clientFor) and per-node spec fan-out (WatchServers) read
// NodeID from — the control plane kept talking to the old node and the new
// node never learned the server existed (Task 1, node-rebalance).
type fleetStoreAdapter struct {
	*store.Store
	cache *registry.Cache
}

func (a fleetStoreAdapter) SetServerNode(ctx context.Context, serverID, nodeID string) error {
	_, err := a.cache.SetServerNode(ctx, serverID, nodeID)
	return err
}

// DetachNetworkMember satisfies fleet.FleetStore.DetachNetworkMember
// (task 14, autoscaler node-drain path). Delegates to the shared
// detachNetworkMember (networkdetach.go) — see its doc comment for why this
// is no longer inlined here: task-14 review fix-round 1 found this exact
// binding treating registry.ErrNetworkFlipUnverified as "nothing happened"
// and skipping the audit write on a detach that had, in fact, already
// committed.
func (a fleetStoreAdapter) DetachNetworkMember(ctx context.Context, serverID, accountID, networkID, toNode string) error {
	return detachNetworkMember(ctx, a.cache, a.Store, serverID, accountID, networkID, toNode)
}

// preStartHook builds lifecycle.ControllerConfig.PreStart: the step that
// re-renders this node's on-disk config immediately before a container starts,
// on every wake.
//
// GetServerForSpec, never GetServer: EnsureCurrent renders the network config,
// and the plain store row carries none of the facts that render needs — no
// auth mode, no proxy id, no member list (see GetServerForSpec's doc —
// whole-branch review C3). A plain read makes every render a silent no-op:
// nothing errors, last_active_at still moves, and the panel then reports the
// wiring as applied.
//
// Named rather than inlined into main() so a test can hold it (go-fix round 2,
// N4). This used to be one of four identical anonymous closures in main(),
// reachable from no test at all: a reviewer swapped all four back to GetServer
// — i.e. restored whole-branch review C3 and half of C2 — and
// `go test ./cmd/controlplane/` stayed green. The tests that looked like they
// covered it called cache.GetServerForSpec themselves, so they proved the
// composition worked and never that production used it.
func preStartHook(cache *registry.Cache, prov *provision.Provisioner) func(context.Context, string) error {
	return func(ctx context.Context, id string) error {
		srv, ok := cache.GetServerForSpec(ctx, id)
		if !ok {
			return fmt.Errorf("unknown server %q", id)
		}
		return prov.EnsureCurrent(ctx, srv)
	}
}

// routerSpecOf builds cluster.NewRouter's spec lookup: the spec
// cluster/remote.go serialises onto the wire for StartAsync / Restart /
// RestartAsync / Provision, and which clustersvc.AgentStore.Put then makes the
// agent's WHOLE copy of the spec.
//
// GetServerForSpec, never GetServer, for a reason specific to this seam: an
// unenriched spec here does not merely fail to carry the network fields, it
// OVERWRITES the enriched copy WatchServers already pushed to that agent
// (whole-branch review C2). Every panel-driven start and restart goes through
// here.
//
// Takes the process context rather than deriving one per call: this is main's
// own long-lived ctx, and the closure's signature (fixed by cluster.NewRouter)
// has nowhere to thread a request context through. Named for the same reason
// preStartHook is — see its doc for what went green when all four seams were
// reverted at once.
func routerSpecOf(ctx context.Context, cache *registry.Cache) func(string) (store.Server, bool) {
	return func(serverID string) (store.Server, bool) {
		return cache.GetServerForSpec(ctx, serverID)
	}
}

// reprovisioner recreates a missing container for an existing server record
// (lifecycle.Reprovisioner). Data survives in the bind-mounted data dir; the
// server's own stale port is excluded from the used set so the addr normally
// stays stable (it is still rewritten in case the port did change).
//
// Per the Reprovisioner contract it runs under the server's lifecycle lock and
// must not call back into the lifecycle controller.
type reprovisioner struct {
	cache *registry.Cache
	prov  *provision.Provisioner
}

func (r reprovisioner) Reprovision(ctx context.Context, id string) error {
	// GetServerForSpec, never GetServer: Provision renders the network
	// config, and this is the path a network proxy whose container vanished
	// comes back through (see GetServerForSpec's doc).
	srv, ok := r.cache.GetServerForSpec(ctx, id)
	if !ok {
		return fmt.Errorf("unknown server %q", id)
	}
	servers, err := r.cache.ListServers(ctx)
	if err != nil {
		return err
	}
	addr, err := r.prov.Provision(ctx, srv, provision.UsedPortsExcept(servers, id))
	if err != nil {
		return err
	}
	// Provision reserved the chosen port; once the addr is persisted it is
	// covered by future `used` snapshots, so release the in-flight reservation
	// (success or SetAddr failure alike).
	if port, perr := provision.HostPort(addr); perr == nil {
		defer r.prov.ReleasePort(port)
	}
	return r.cache.SetAddr(ctx, id, addr)
}

// serverEventRecorder is the store surface the idle forensics write through
// (store.Store in production).
type serverEventRecorder interface {
	RecordServerEvent(ctx context.Context, e store.ServerEvent) error
}

// hibernateRecorder wraps the lifecycle controller's Hibernate so an
// idle-initiated stop gets its own forensic event (idle.stop) recorded before
// delegating. The resulting state.hibernated transition is recorded
// separately by the OnTransition hook — this only marks WHY the stop
// happened. Control-node only (idle.New's monitor only ever runs there).
type hibernateRecorder struct {
	inner  idle.Hibernator
	events serverEventRecorder
	cache  *registry.Cache
	nodeID string          // this node (cfg.NodeID); "" = single-node, every server is local
	forget func(id string) // the monitor's Forget; newIdleMonitor wires it
}

// newIdleMonitor builds the control node's idle monitor: it stops through ctl,
// this node's lifecycle controller, behind hibernateRecorder.
func newIdleMonitor(ctl idle.Hibernator, events serverEventRecorder, cache *registry.Cache, nodeID string, timeout time.Duration) *idle.Monitor {
	rec := &hibernateRecorder{inner: ctl, events: events, cache: cache, nodeID: nodeID}
	mon := idle.New(rec, timeout)
	rec.forget = mon.Forget
	return mon
}

// Hibernate stops id through this node's controller — only if this node runs
// it. For another node's server (or an id the cache no longer knows) it drops
// the monitor's entry and returns nil: the controller only reaches this node's
// Docker. It used to write "stopping" into the shared state (which reaches the
// owning agent), fail the docker stop, write "running" back and return the
// error, and the monitor retried on every tick, a false idle.stop each time;
// an agent reconcile landing in a "stopping" window stopped the live server
// (wake-edge F1, final review 2026-09-23). The owning node's monitor idles it.
// localIdleWake and seedIdleMonitor keep such entries out; this is the
// backstop for one that gets in some other way.
func (h *hibernateRecorder) Hibernate(ctx context.Context, id string) error {
	if b, ok := h.cache.ResolveByID(id); !ok || (h.nodeID != "" && b.NodeID != h.nodeID) {
		if ok {
			log.Printf("idle: %s runs on node %q, not %q: dropped from this node's idle monitor, not stopped", id, b.NodeID, h.nodeID)
		} else {
			log.Printf("idle: %s is not a known server: dropped from the idle monitor", id)
		}
		if h.forget != nil {
			h.forget(id)
		}
		return nil
	}
	if srv, ok := h.cache.GetServer(ctx, id); ok {
		to := time.Duration(srv.IdleTimeoutMinutes) * time.Minute
		detail := ""
		if to > 0 {
			detail = to.String()
		}
		go func() {
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := h.events.RecordServerEvent(cctx, store.ServerEvent{ServerID: id, AccountID: srv.AccountID, Kind: "idle.stop", Detail: detail}); err != nil {
				log.Printf("forensic event idle.stop %s: %v", id, err)
			}
		}()
	}
	return h.inner.Hibernate(ctx, id)
}

// localIdleWake is the control node's EdgeService Wake: the idle monitor's wake
// grace, for a server this node runs. A join for another node's server can
// reach this node's edge (stale DNS in the minutes after a move, a client
// aimed at this node's IP); the router then refuses to start it
// (cluster.ErrRemoteEnsureUnsupported), but EdgeService.EnsureRunning grants
// the grace first, and that grace created an idle entry here which nothing
// removed. About nine minutes later this node "hibernated" the server through
// its own controller — which cannot reach the agent's Docker, so it flipped
// the state to stopping and back every 10 s, and the agent's reconciler could
// stop the live server in one of those windows (wake-edge F1, final review
// 2026-09-23). The owning node's monitor idles that server. An id the cache
// does not know still gets the grace: the edge fails toward it (edgesvc), and
// hibernateRecorder drops the entry if it ever comes due. nodeID "" is a
// single-node install: every server is local.
func localIdleWake(resolve func(id string) (registry.Backend, bool), nodeID string, wake func(id string)) func(id string) {
	return func(id string) {
		if b, ok := resolve(id); ok && nodeID != "" && b.NodeID != nodeID {
			return
		}
		wake(id)
	}
}

// installStates adapts registry.Cache + store.Store to install.States.
type installStates struct {
	cache *registry.Cache
	st    *store.Store
}

func (s installStates) SetState(id string, st lifecycle.State) { s.cache.SetState(id, st) }
func (s installStates) SetServerInstallError(ctx context.Context, id, msg string) error {
	return s.st.SetServerInstallError(ctx, id, msg)
}

// controlGates implements clustersvc.Gates using the control node's cache and store.
type controlGates struct {
	cache            *registry.Cache
	st               *store.Store
	emailRequired    bool
	freeGrantSeconds int64 // cfg.FreeGrantHours*3600; <=0 disables the grant gate (defensive only — validateLoaded keeps it positive)
	// moving is the SAME *servermove.Inflight instance wired into this node's
	// own lifecycle.ControllerConfig.Moving (main.go) — a remote agent's
	// AuthorizeWake call and this node's own admit() must agree on which
	// servers are mid-move (task 5 brief resolution #2).
	moving *servermove.Inflight
}

// Moving reports whether serverID has a node-move in flight — see the moving
// field doc above. No nil-guard needed here: *servermove.Inflight's methods
// are nil-receiver-safe (fail open — task 5 review finding 9), so an unwired
// g.moving (shouldn't happen in production; main.go always sets it) degrades
// to "no gate" instead of panicking.
func (g *controlGates) Moving(serverID string) bool {
	return g.moving.Moving(serverID)
}

func (g *controlGates) AccountAndFlags(ctx context.Context, serverID string) (string, bool, string, bool) {
	srv, ok := g.cache.GetServer(ctx, serverID)
	if !ok {
		return "", false, "", false
	}
	return srv.AccountID, srv.QuotaExceeded, srv.Plan, true
}

// FrozenOK reports whether account is NOT frozen (admin-ops, slice 3) — true
// means clear to wake. Fail-OPEN on a store error: freeze is ops tooling, not
// a security boundary, so a DB blip must never brick starts platform-wide.
func (g *controlGates) FrozenOK(ctx context.Context, account string) bool {
	frozen, _, err := g.st.AccountFrozen(ctx, account)
	if err != nil {
		return true
	}
	return !frozen
}

func (g *controlGates) BalanceOK(ctx context.Context, account string) bool {
	ok, err := g.st.AccountFunded(ctx, account) // positive wallet or an active comp
	return err == nil && ok
}

func (g *controlGates) EmailOK(ctx context.Context, account string) bool {
	if !g.emailRequired {
		return true
	}
	ok, err := g.st.EmailVerified(ctx, account)
	return err == nil && ok
}

// GrantOK reports whether account is still under its monthly free-tier
// awake-seconds grant. Mirrors BalanceOK's error handling exactly: a store
// error fails CLOSED (returns false, i.e. "treat as exhausted") rather than
// letting a transient read failure smuggle wake time past an exhausted grant.
func (g *controlGates) GrantOK(ctx context.Context, account string) bool {
	if g.freeGrantSeconds <= 0 {
		// Defensive guard only (mirrors MeterConfig.FreeGrantSeconds) — NOT the
		// feature kill switch; validateLoaded keeps FreeGrantHours positive.
		return true
	}
	total, err := g.st.FreeAwakeSeconds(ctx, account, time.Now().UTC().Format("2006-01"))
	if err != nil {
		return false
	}
	return total < g.freeGrantSeconds
}

// SpendCapOK reports whether account is still under its monthly metered
// spend cap (spec 2026-07-07). UNLIKE GrantOK/BalanceOK (fail-CLOSED), this
// is the deliberate INVERSE: a spend cap is a user-configured convenience
// ceiling, not a security/economic necessity, so a transient store-read
// failure or an unset cap (0 = disabled) must never sleep a paying user's
// server — it fails OPEN (returns true, i.e. "allow the wake").
func (g *controlGates) SpendCapOK(ctx context.Context, account string) bool {
	// A comped account is not charged, so a cap reached earlier in the month
	// must not keep it asleep.
	if comped, err := g.st.AccountComped(ctx, account); err == nil && comped {
		return true
	}
	cap, err := g.st.SpendCap(ctx, account)
	if err != nil || cap == 0 {
		return true
	}
	spent, err := g.st.MonthSpend(ctx, account)
	if err != nil {
		return true
	}
	return spent < cap
}

// clusterFileStore adapts *files.FileStore to cluster.LocalFileStore by mapping
// files.FileEntry → cluster.FileEntry at the boundary so the cluster package
// stays free of the files import (cycle prevention).
type clusterFileStore struct{ fs *files.FileStore }

func (a clusterFileStore) List(serverID, path string) ([]cluster.FileEntry, error) {
	entries, err := a.fs.List(serverID, path)
	if err != nil {
		return nil, err
	}
	out := make([]cluster.FileEntry, len(entries))
	for i, e := range entries {
		out[i] = cluster.FileEntry{Name: e.Name, IsDir: e.IsDir, Size: e.Size, ModTime: e.ModTime}
	}
	return out, nil
}

func (a clusterFileStore) Stat(serverID, path string) (cluster.StatResult, error) {
	r, err := a.fs.Stat(serverID, path, files.DefaultStatMaxEntries)
	if err != nil {
		return cluster.StatResult{}, err
	}
	return cluster.StatResult{Files: r.Files, Dirs: r.Dirs, Bytes: r.Bytes, Truncated: r.Truncated}, nil
}
func (a clusterFileStore) Read(serverID, path string) ([]byte, bool, error) {
	return a.fs.Read(serverID, path)
}
func (a clusterFileStore) Write(serverID, path string, content []byte) error {
	return a.fs.Write(serverID, path, content)
}
func (a clusterFileStore) Create(serverID, path string, content []byte) error {
	return a.fs.Create(serverID, path, content)
}
func (a clusterFileStore) Delete(serverID, path string) error {
	return a.fs.Delete(serverID, path)
}
func (a clusterFileStore) WriteStream(serverID, path string, r io.Reader, capBytes, expectedSize int64) (int64, error) {
	return a.fs.WriteStream(serverID, path, r, capBytes, expectedSize)
}
func (a clusterFileStore) Open(serverID, path string) (io.ReadCloser, int64, error) {
	return a.fs.Open(serverID, path)
}
func (a clusterFileStore) Rename(serverID, from, to string) error {
	return a.fs.Rename(serverID, from, to)
}
func (a clusterFileStore) Mkdir(serverID, path string) error {
	return a.fs.Mkdir(serverID, path)
}
func (a clusterFileStore) Copy(serverID, from, to string, maxBytes int64) (int64, error) {
	return a.fs.Copy(serverID, from, to, maxBytes)
}

// clusterBackupManager adapts *backup.Manager to cluster.LocalBackupManager by
// mapping backup.Backup → cluster.BackupMeta at the boundary.
//
// backupRoot duplicates the path already held inside bm (unexported there) so
// ListBackups can run its own filesystem-scan fallback — see ListBackups'
// doc comment for why that fallback has to live here and not in bm.List.
type clusterBackupManager struct {
	bm         *backup.Manager
	backupRoot string
}

func (a clusterBackupManager) CreateBackup(ctx context.Context, serverID, kind string) (cluster.BackupMeta, error) {
	// CreateFile snapshots without a DB insert — the api layer owns the single
	// authoritative InsertBackup call (prevents double-write on the local-node path).
	b, err := a.bm.CreateFileOfKind(ctx, serverID, kind)
	if err != nil {
		return cluster.BackupMeta{}, err
	}
	// Path must travel with the meta: this is the local-node leg of C1
	// (2026-07-26 review) — without it, api.CreateAndRecordBackup's
	// InsertBackup call had nothing to persist, and every na-1 backup row
	// came out path-less.
	return cluster.BackupMeta{ID: b.ID, ServerID: b.ServerID, CreatedAtUnix: b.CreatedAt.Unix(), SizeBytes: b.SizeBytes, Path: b.Path}, nil
}

// ListBackups reports what bm.List already knows (the central-DB rows) PLUS a
// filesystem-scan fallback of backupRoot/<serverID>/*.tar.gz for archives the
// DB has no row for — mirroring agentBackupStore.ListBackups
// (internal/clustersvc/agentbackup.go), which remote agent nodes already do.
//
// Without this, AdoptOrphanBackups (the orphan-adoption sweep, 2026-08-04/05)
// is a structural no-op for every server on the control node's own local leg:
// a.bm.List reads via a.bm's store, which main.go wires to the SAME central
// Postgres `st` that AdoptOrphanBackups' `bs BackupStore` argument also is —
// so the "on-disk" side and the "known" side of the diff would be two calls
// to the identical query against the identical table, and `have` would
// always contain every ID `onNode` could return. Only remote/agent-node
// servers benefited before this fix.
//
// The scan has to live HERE, in the router-local adapter, and not in
// bm.List/backup.Manager: api.Service.ListBackups (the panel-facing RPC,
// internal/api/backups.go) reads s.backupStore.ListBackups directly — it
// never calls through s.router — so a change to bm.List would leak scanned
// filesystem entries into what customers see as their backup list, without
// ever going through the deliberate age-gated, opGuard-checked adoption
// sweep. Scoping the scan to this RouterPort-only adapter means the ONLY
// caller that ever sees these entries is AdoptOrphanBackups itself.
func (a clusterBackupManager) ListBackups(ctx context.Context, serverID string) ([]cluster.BackupMeta, error) {
	bs, err := a.bm.List(ctx, serverID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(bs))
	out := make([]cluster.BackupMeta, len(bs))
	for i, b := range bs {
		out[i] = cluster.BackupMeta{ID: b.ID, ServerID: b.ServerID, CreatedAtUnix: b.CreatedAt.Unix(), SizeBytes: b.SizeBytes, Path: b.Path}
		seen[b.ID] = struct{}{}
	}

	// Reject unsafe serverID before any filesystem access (same guard
	// agentBackupStore.safeComponent applies).
	if !safeBackupPathComponent(serverID) {
		return out, nil
	}
	serverDir := filepath.Join(a.backupRoot, serverID)
	entries, err := os.ReadDir(serverDir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil // no backups ever created for this server
		}
		return out, err
	}
	var diskExtras []cluster.BackupMeta
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tar.gz") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".tar.gz")
		if !safeBackupPathComponent(id) {
			continue
		}
		if _, ok := seen[id]; ok {
			continue // already covered by the DB row
		}
		info, statErr := e.Info()
		if statErr != nil {
			continue
		}
		extra := cluster.BackupMeta{
			ID:            id,
			ServerID:      serverID,
			CreatedAtUnix: info.ModTime().UTC().Unix(),
			SizeBytes:     info.Size(),
			Path:          filepath.Join(serverDir, e.Name()),
		}
		if backup.IsSnapshotLabel(info.ModTime()) {
			extra.Kind = backup.KindPreop // the label says so; its time is lost
		}
		diskExtras = append(diskExtras, extra)
	}
	if len(diskExtras) == 0 {
		return out, nil
	}
	sort.Slice(diskExtras, func(i, j int) bool { return diskExtras[i].CreatedAtUnix > diskExtras[j].CreatedAtUnix })
	return append(out, diskExtras...), nil
}

// safeBackupPathComponent reports whether s is safe to use as a single
// filesystem path component (a serverID or backup-file stem): non-empty, not
// "." or "..", and free of path separators or ".." sequences. Duplicates
// backup.validPathComponent (unexported in internal/backup) rather than
// exporting it, so this filesystem-scan fallback stays entirely local to the
// clusterBackupManager adapter (see ListBackups' doc comment for why it must
// not reach into backup.Manager).
func safeBackupPathComponent(s string) bool {
	return s != "" && s != "." && s != ".." &&
		!strings.ContainsAny(s, `/\`) && !strings.Contains(s, "..")
}
func (a clusterBackupManager) RestoreBackup(ctx context.Context, serverID, backupID string) error {
	return a.bm.Restore(ctx, serverID, backupID)
}
func (a clusterBackupManager) DeleteBackup(ctx context.Context, serverID, backupID string) error {
	return a.bm.Delete(ctx, serverID, backupID)
}

// DeleteFile satisfies cluster.LocalBackupManager's DeleteFile — CreateFile's
// delete-side counterpart, backing localNode.DeleteTransferSnapshot. MUST
// call bm.DeleteFile, never bm.Delete: Delete requires a successful
// store.GetBackup first, which a node-move transfer snapshot (created via
// CreateFile above, never inserted into the store) can never satisfy against
// this adapter's central-Postgres-backed Manager (task-7 review IMPORTANT
// finding 1) — DeleteFile removes the archive by its known canonical path
// with no store round-trip at all.
func (a clusterBackupManager) DeleteFile(ctx context.Context, serverID, backupID string) error {
	return a.bm.DeleteFile(ctx, serverID, backupID)
}

// OpenFile satisfies cluster.LocalBackupManager's OpenFile — CreateFile's
// READ-side counterpart, backing localNode.DownloadTransferSnapshot. MUST
// call bm.OpenFile, never bm.Open, for the same reason DeleteFile above must
// not call bm.Delete: Open resolves the archive through store.GetBackup
// first, and a transfer snapshot has no row in this adapter's central
// Postgres store. That mistake is not theoretical — it shipped, and the first
// real production migration (2026-07-30, a11 na-1 -> na-2) died on it with
// "download: backup not found".
func (a clusterBackupManager) OpenFile(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	return a.bm.OpenFile(ctx, serverID, backupID)
}
func (a clusterBackupManager) Open(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	return a.bm.Open(ctx, serverID, backupID)
}
func (a clusterBackupManager) ImportArchive(ctx context.Context, serverID, archivePath string) error {
	return a.bm.ImportArchive(ctx, serverID, archivePath)
}
func (a clusterBackupManager) ImportNodeArchive(ctx context.Context, serverID, archivePath string) error {
	return a.bm.ImportNodeArchive(ctx, serverID, archivePath)
}
func (a clusterBackupManager) StageArchive(ctx context.Context, serverID, archivePath string) error {
	return a.bm.StageArchive(ctx, serverID, archivePath)
}
func (a clusterBackupManager) CommitStaged(ctx context.Context, serverID string) error {
	return a.bm.CommitStaged(ctx, serverID)
}
func (a clusterBackupManager) DiscardStaged(ctx context.Context, serverID string) error {
	return a.bm.DiscardStaged(ctx, serverID)
}
func (a clusterBackupManager) ImportBackupArchive(ctx context.Context, serverID, backupID, archivePath string) error {
	return a.bm.ImportBackupArchive(ctx, serverID, backupID, archivePath)
}

// ExtractArchive satisfies cluster.LocalBackupManager's ExtractArchive by
// delegating straight to bm — unlike CreateBackup/ListBackups above, there is
// no BackupMeta mapping or store-safety split to apply here: backup.Extracted
// is already the exact type cluster.LocalBackupManager's signature promises.
func (a clusterBackupManager) ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	return a.bm.ExtractArchive(ctx, serverID, archiveRel, destRel, capBytes, maxEntries)
}

// newMoverDeps builds the node-move pipeline's dependency surface from the
// real router/cache/store.
//
// Extracted from main() so the bindings are reachable from a test
// (movewiring_test.go). That is not cosmetic: every servermove test binds
// fakes to these fields, so a wrong binding here — a step pointed at a
// superficially similar but semantically different Router method — is
// invisible to the entire test suite and shows up as an HTTP 500 on a real
// customer's migration. That is precisely what happened with
// DownloadSnapshot in v2026.07.30-4.
func newMoverDeps(router *cluster.Router, cache *registry.Cache, st *store.Store, repointDNS func(ctx context.Context, serverID, nodeID string) error) servermove.Deps {
	return servermove.Deps{
		// Fresh state read for Move's post-Begin "is it still asleep"
		// re-check. cache.GetServer is the same source lifecycle.admit and
		// every other wake path read from, so this sees a join-triggered wake
		// that landed after the caller's own (older) snapshot. An unknown
		// server is an error, not a shrug: "we could not check" must never
		// read as "it is asleep" — see servermove.Deps.State.
		State: func(ctx context.Context, serverID string) (string, error) {
			srv, ok := cache.GetServer(ctx, serverID)
			if !ok {
				return "", fmt.Errorf("unknown server %q", serverID)
			}
			return srv.State, nil
		},
		// Stops the server on its CURRENT (source) node: router.Hibernate
		// resolves the owning node via the registry cache, which hasn't
		// flipped yet at this point in the pipeline.
		Hibernate: router.Hibernate,
		// MUST be CreateTransferSnapshot, never CreateBackup (task-6-brief
		// review IMPORTANT finding 4 — see servermove.Deps.CreateBackup's doc
		// comment): CreateTransferSnapshot is the primitive proven not to
		// persist a central row or prune retention on either leg, local or
		// remote. Router.CreateBackup would, on a server already at its
		// retention limit, delete the customer's oldest real backup to make
		// room for this throwaway transfer snapshot.
		CreateBackup: func(ctx context.Context, serverID string) (string, error) {
			meta, err := router.CreateTransferSnapshot(ctx, serverID)
			if err != nil {
				return "", err
			}
			return meta.ID, nil
		},
		// MUST be DownloadTransferSnapshot, never plain DownloadBackup —
		// exactly the same asymmetry that already forced CreateTransferSnapshot
		// above and DeleteTransferSnapshotOnNode below into existence, now closed on
		// the third and last leg. Router.DownloadBackup's local/control-node
		// leg (backup.Manager.Open) resolves the archive through
		// store.GetBackup BEFORE opening any file, and the snapshot
		// CreateBackup above just produced has no store row by construction.
		// Against central Postgres (no filesystem-scan fallback, unlike the
		// agent leg — which is why this looked fine in staging on an
		// agent-sourced move) the lookup returns ErrNotFound and the move dies
		// at its first stream: v2026.07.30-4 shipped this binding and the
		// first real migration, a11 na-1 -> na-2, returned HTTP 500 with
		// "stream data a11 -> na-2: download: backup not found".
		DownloadSnapshot: router.DownloadTransferSnapshot,
		// Customer archives, in contrast, DO have central rows — this one is
		// correctly the store-backed download, and its ownership check is
		// worth keeping. See servermove.Deps.DownloadBackup.
		DownloadBackup: router.DownloadBackup,
		ImportData:     router.ImportServerDataToNode,
		// MUST be the CENTRAL (Postgres) backup store, never Router.ListBackups
		// (task-7-brief pitfall #1): the router lists via the owning node's
		// filesystem scan, which would also surface the ephemeral transfer
		// snapshot CreateBackup above just created seconds earlier — that
		// throwaway file would then be copied onto the target as if it were a
		// real customer backup, and nothing on the target would ever prune it.
		// The customer-visible backup history lives in Postgres; list THAT.
		ListBackups: func(ctx context.Context, serverID string) ([]servermove.BackupRef, error) {
			bs, err := st.ListBackups(ctx, serverID)
			if err != nil {
				return nil, err
			}
			refs := make([]servermove.BackupRef, len(bs))
			for i, b := range bs {
				refs[i] = servermove.BackupRef{ID: b.ID, Kind: b.Kind, CreatedAt: b.CreatedAt}
			}
			return refs, nil
		},
		ImportBackup: router.ImportBackupToNode,
		// DetachNetworkMember (task 14, admin MigrateServer path): re-reads
		// the server fresh off the cache — same reasoning as State above, and
		// the same reasoning Provision below re-reads for its own fresh
		// lookup — rather than trust anything cached earlier in this
		// pipeline run. A server with no NetworkID is a no-op. VELOCITY is
		// excluded on purpose — see fleetStoreAdapter.DetachNetworkMember's
		// identical guard: a proxy's own network_id IS the network's
		// per-node anchor, and clearing it would strand every backend still
		// routed through it. In practice this branch is unreachable today:
		// MigrateServer, the reactive rescue, and the rebalance loop all
		// refuse ANY network member — proxy or backend — via
		// moveBlockerRefusal/MoveBlockers before Move is ever called.
		// Guarded here anyway as defense in depth, the same reasoning that
		// makes this whole hook required rather than caller-trusted. The
		// actual detach+audit is the shared detachNetworkMember
		// (networkdetach.go) — see its doc comment for why this isn't
		// inlined: task-14 review fix-round 1 found this exact binding
		// swallowing an audit on a detach that had already committed.
		DetachNetworkMember: func(ctx context.Context, serverID, toNode string) error {
			srv, ok := cache.GetServer(ctx, serverID)
			if !ok {
				return fmt.Errorf("servermove: detach network member: unknown server %q", serverID)
			}
			if srv.NetworkID == "" || srv.Type == "VELOCITY" {
				return nil
			}
			return detachNetworkMember(ctx, cache, st, serverID, srv.AccountID, srv.NetworkID, toNode)
		},
		// registry.Cache.SetServerNode is the write-through node reassignment
		// (task-brief: never the raw store method) — the flip. ctx here is
		// NOT the request's: servermove.Mover.flip detaches it from the
		// caller's cancellation and bounds it (flipTimeout), and refuses the
		// move before the flip when the caller is already gone — a write
		// cancelled mid-statement could commit while reporting an error.
		SetServerNode: func(ctx context.Context, serverID, nodeID string) error {
			_, err := cache.SetServerNode(ctx, serverID, nodeID)
			return err
		},
		// Provisions on the server's NOW-current (post-flip) node: re-reads the
		// server row — SetServerNode above already flipped NodeID by the time
		// this runs — and routes router.Provision by srv.NodeID directly.
		// Deliberately NOT router.EnsureRunning: EnsureRunning resolves via
		// clientFor(serverID) and is unsupported on a remote agent node
		// (ErrRemoteEnsureUnsupported) — it only works when the target happens
		// to be this control process's own local node. router.Provision routes
		// by srv.NodeID unconditionally, so it works whether the target is
		// local or a remote agent, exactly like the initial CreateServer
		// provision (service.go) this mirrors.
		Provision: func(ctx context.Context, serverID string) (string, error) {
			// GetServerForSpec, never GetServer: this is a Provision, so it
			// renders the network config on the DESTINATION node (see
			// GetServerForSpec's doc).
			srv, ok := cache.GetServerForSpec(ctx, serverID)
			if !ok {
				return "", fmt.Errorf("servermove: provision: unknown server %q", serverID)
			}
			servers, err := cache.ListServers(ctx)
			if err != nil {
				return "", fmt.Errorf("servermove: provision: list servers: %w", err)
			}
			return router.Provision(ctx, srv, provision.UsedPortsExcept(servers, serverID))
		},
		SetAddr: cache.SetAddr,
		// Passed in rather than built here: the DNS client and the domain are
		// config, not router/cache/store, and this binding is the one step of
		// the pipeline that talks to something outside the fleet. Built by
		// newMoveDNSRepointer (movedns.go), which owns the "explicit record vs
		// wildcard" asymmetry.
		RepointDNS:    repointDNS,
		DeprovisionOn: router.DeprovisionOnNode,
		// The move's "is it still on fromNode" check after Begin
		// (servermove.Deps.NodeOf) reads BOTH places the answer lives and
		// refuses unless they agree:
		//   - cache.ResolveByID, the in-memory routing entry: what
		//     router.clientFor resolves every id-routed step through
		//     (Hibernate, the transfer snapshot, its download) — the node the
		//     move will actually act on;
		//   - cache.GetServer, the store row (a DB read, not the cache): what
		//     every caller planned fromNode from.
		// They drift apart when a node flip's write reports an error but
		// commits (a context cancelled mid-statement) while the cache stays
		// behind — registry.Cache.SetServerNode now re-reads the row to close
		// that, but a commit landing after the re-read is still invisible to
		// it. Checked against the store alone, a move planned from the store
		// passes and then clears the node the server really runs on
		// (orphan-guard review, I-1); against the cache alone, it acts on a
		// node the database no longer names. An unknown server is an error,
		// never an empty node id.
		NodeOf: func(ctx context.Context, serverID string) (string, error) {
			routed, ok := cache.ResolveByID(serverID)
			if !ok {
				return "", fmt.Errorf("unknown server %q (no routing entry)", serverID)
			}
			srv, ok := cache.GetServer(ctx, serverID)
			if !ok {
				return "", fmt.Errorf("server %q: its row could not be read", serverID)
			}
			if routed.NodeID != srv.NodeID {
				return "", fmt.Errorf("server %q: routing says node %q but its row says %q — the two disagree (a node flip may have committed without reaching the cache); find where its data really is before moving it", serverID, routed.NodeID, srv.NodeID)
			}
			return routed.NodeID, nil
		},
		// Clears the TARGET of a previous attempt's leftovers before the move
		// and takes back this move's copy after a pre-flip failure
		// (servermove.Deps.ClearTarget). MUST be node-addressed, exactly like
		// DeprovisionOn above and for the same reason: Move calls it with
		// toNode while the registry still resolves the server to fromNode, so
		// the id-routed router.Deprovision would wipe the only copy of the
		// world. And MUST be the fail-closed ClearOnNode, not DeprovisionOnNode:
		// Deprovision reports success over a directory it could not remove
		// (and on an agent over any error at all), and the move would then copy
		// next to a leftover whose archives the backup sweep adopts
		// (orphan-guard review, M-3). ClearOnNode returns the removal errors on
		// the control node's own leg, verifies the disk on an agent, and
		// refuses a running mc_<id> on the control node's own leg.
		ClearTarget: router.ClearOnNode,
		MarkMoved:   st.MarkServerNodeMoved,
		// Best-effort cleanup of the ephemeral transfer snapshot on a
		// pre-flip failure or a failed flip (task-7-brief pitfall #3). MUST
		// be router.DeleteTransferSnapshotOnNode, NEVER plain
		// router.DeleteBackup (task-7 review IMPORTANT finding 1):
		// DeleteBackup's local/control-node leg requires a successful
		// store.GetBackup before it will touch the filesystem, and this
		// snapshot has no store row — against central Postgres (no
		// filesystem-scan fallback, unlike the agent leg) that is a
		// GUARANTEED no-op, leaking the archive forever while the log claims
		// it was cleaned up. And MUST be node-addressed, like DeprovisionOn:
		// Move names fromNode, where CreateBackup/DownloadSnapshot took it.
		// The id-routed router.DeleteTransferSnapshot this used to be went
		// wherever the routing pointed, and after a flip that reported an
		// error with the routing already on the target that was the target —
		// whose control-node DeleteFile took the missing file as success,
		// leaving the snapshot on the source unlogged (orphan-guard review 2).
		DeleteBackup: router.DeleteTransferSnapshotOnNode,
		Logf:         log.Printf,
	}
}

// clusterConsole adapts rconConsole (gameAddr-based) and the Docker engine
// (container-name-based) to cluster.LocalConsole (server-id-based) by resolving
// both from the registry cache.
type clusterConsole struct {
	console rconConsole
	eng     lifecycle.Engine
	cache   *registry.Cache
}

func (a clusterConsole) Run(ctx context.Context, id, cmd string) (string, error) {
	rec, ok := a.cache.Get(id)
	if !ok || rec.Addr == "" {
		return "", fmt.Errorf("server %q has no addr", id)
	}
	return a.console.Run(ctx, rec.Addr, cmd)
}

// SendToConsole writes cmd to the server's console-in pipe. Resolves the
// container name the same way localLogs.TailLogs does (cache lookup,
// mc_<id> fallback), since the pipe is opened by container name, not addr.
func (a clusterConsole) SendToConsole(ctx context.Context, id, cmd string) error {
	if a.eng == nil {
		return lifecycle.ErrConsoleUnsupported
	}
	name := "mc_" + id
	if rec, ok := a.cache.Get(id); ok && rec.Container != "" {
		name = rec.Container
	}
	return a.eng.SendToConsole(ctx, name, cmd)
}

// localLogs adapts the local Docker engine + registry cache to cluster.LocalLogs,
// resolving a serverID to its container name (mirrors clusterConsole's id→addr).
type localLogs struct {
	eng   lifecycle.Engine
	cache *registry.Cache
}

func (l localLogs) TailLogs(ctx context.Context, serverID, since string, tail int) ([]string, string, bool, error) {
	name := "mc_" + serverID
	if rec, ok := l.cache.Get(serverID); ok && rec.Container != "" {
		name = rec.Container
	}
	return l.eng.TailLogs(ctx, name, since, tail)
}

// regionRouterImpl builds hostname→node-addr routes by joining the registry
// cache's server list with the node table. It implements clustersvc.RegionRouter.
type regionRouterImpl struct {
	cache interface {
		ListServers(context.Context) ([]store.Server, error)
	}
	st interface {
		ListNodes(context.Context) ([]store.Node, error)
	}
}

func (r regionRouterImpl) RegionRoutes(ctx context.Context, region string, nodeEdgePort int) ([]clustersvc.RegionRoute, error) {
	nodes, err := r.st.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	ipByNode := map[string]store.Node{}
	for _, n := range nodes {
		ipByNode[n.ID] = n
	}
	servers, err := r.cache.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	var out []clustersvc.RegionRoute
	for _, srv := range servers {
		n, ok := ipByNode[srv.NodeID]
		if !ok || n.Region != region || n.PublicIP == "" || n.State == "terminated" {
			continue
		}
		out = append(out, clustersvc.RegionRoute{
			Hostname: srv.Hostname,
			NodeAddr: net.JoinHostPort(n.PublicIP, strconv.Itoa(nodeEdgePort)),
		})
	}
	return out, nil
}

// modCheckInterval defaults a zero/negative configured interval to 1h —
// upstream release channels change slowly, and a version change gets its one
// server revalidated immediately regardless
// (api.Service.SetOnModVerdictsInvalidated), so this cadence only needs to be
// safe, not tight.
func modCheckInterval(configured time.Duration) time.Duration {
	if configured <= 0 {
		return time.Hour
	}
	return configured
}

// modVerdictRouting decides what a verdict transition produces: an audit
// action ("" = none) and whether it reaches the owner's Discord webhook.
//
// This replaces the original design's rule (alert only on From ==
// store.ModStateOK), found wrong after that draft was written: on a Minecraft
// version change, applyServerVersion clears a server's verdicts to ""
// rather than re-checking them synchronously (see that method's doc), and the
// revalidator re-earns them from there. A plugin that becomes incompatible on
// the new version therefore transitions from empty to fatal, not from ok —
// exactly the transition the original rule stayed silent on, despite it being
// the single most important thing this feature has to tell an owner.
//
// In a running fleet, "" is overwhelmingly a version-change artifact, not a
// first-ever check: the one-time post-migration backfill happens once, but
// every owner version change re-clears that server's rows for the rest of
// this feature's life (review round 1, M1 — an earlier comment near the call
// site framed "" as "first-ever check", which is true only once per row and
// teaches the wrong mental model for everything after).
//
//	From    To      audit action      webhook alert
//	''      ok      none              no
//	''      fatal   mods.unavailable  yes
//	ok      fatal   mods.unavailable  yes
//	fatal   ok      mods.available    no
//	fatal A fatal B mods.unavailable  no
//	any     pin_mismatch  mods.pin_mismatch  no
//	pin_mismatch  ok      mods.pin_fits      no
//
// pin_mismatch is advisory (the entry still installs — see
// store.ModStatePinMismatch), so it never alerts; it is audited from ANY
// prior state, "" included, because its usual cause is exactly a version
// change, which clears every row to "" first. Calling its way back to ok
// "available" would be false — the plugin never stopped installing.
//
// The empty-to-ok transition is not recorded at all: after the migration
// backing this feature, every row in the fleet starts at "" and the first
// sweep transitions almost all of them to ok. Recording that would put
// hundreds of rows on customers' Audit tabs describing nothing that happened
// to their server — a first measurement is not a change.
//
// fatal -> a different fatal is audited (the reason changed) but not alerted:
// the plugin was already known broken, and re-alerting on every reason change
// would train owners to ignore the alert.
//
// "Fatal" is decided by store.IsFatalModState's allowlist for BOTH From and
// To (review round 1, I2) — not by negating against "" and ok — so a new
// non-fatal advisory code added to that allowlist later can never make this
// function disagree with it and alert about a plugin that is actually fine.
func modVerdictRouting(ev modcheck.Change) (auditAction string, alert bool) {
	switch {
	case ev.To == store.ModStatePinMismatch:
		return "mods.pin_mismatch", false
	case ev.From == store.ModStatePinMismatch && ev.To == store.ModStateOK:
		return "mods.pin_fits", false
	}
	if !store.IsFatalModState(ev.To) {
		if ev.From == "" {
			return "", false
		}
		return "mods.available", false
	}
	return "mods.unavailable", !store.IsFatalModState(ev.From)
}

// modVerdictAuditDetail builds the audit-log detail string for one verdict
// change. Always states what the verdict was earned against (type +
// version): a bare "unchecked -> no_build" would hide that the owner's own
// version change is what produced this row (review round 1, reviewer's
// audit-detail note on top of C4).
func modVerdictAuditDetail(ev modcheck.Change) string {
	detail := ev.Source + " " + ev.ProjectID
	if ev.Name != "" {
		detail += " (" + ev.Name + ")"
	}
	// ev.From == "" most often means a version change just cleared this row
	// (see modVerdictRouting's doc, M1) — rendering the bare empty string
	// here ("":  -> no_build") reads as a typo, not as "not checked against
	// the server's current type/version yet".
	from := ev.From
	if from == "" {
		from = "unchecked"
	}
	detail += ": " + from + " -> " + ev.To + " on " + ev.Type + " " + ev.Version
	return detail
}

// modVerdictAuditRow is one audit-log write modVerdictAuditRows decided to
// make.
type modVerdictAuditRow struct {
	ServerID string
	// AccountID rides along from the same server snapshot Change carries it
	// from (review round 2, Min-2), so the caller can write with
	// Service.RecordSystemAuditForAccount instead of paying for one
	// cache.GetServer per plugin to resolve the SAME account every time.
	AccountID string
	Action    string
	Detail    string
}

// modVerdictAuditRows returns one row per change that modVerdictRouting says
// should be recorded, skipping the rest (currently only the empty-to-ok
// transition — see its doc). Extracted so the flood-prevention guard (a
// fleet-wide post-migration sweep must not write hundreds of no-op audit
// rows) has a direct test instead of living only as an inline
// `if action != ""` in the sweep callback (review round 1, I3).
func modVerdictAuditRows(changes []modcheck.Change) []modVerdictAuditRow {
	var rows []modVerdictAuditRow
	for _, ev := range changes {
		action, _ := modVerdictRouting(ev)
		if action == "" {
			continue
		}
		rows = append(rows, modVerdictAuditRow{ServerID: ev.ServerID, AccountID: ev.AccountID, Action: action, Detail: modVerdictAuditDetail(ev)})
	}
	return rows
}

// modVerdictProblemClause states, for one verdict, exactly why a plugin
// cannot run — reusing AddServerMod's own refusal vocabulary (mods.go) so
// the two surfaces never describe the same verdict two different ways.
//
// A flat "X has no build for {type} {version}" is FALSE for two of the four
// fatal states (review round 2, Imp-2): ModStateWrongKind means the project
// HAS builds, it is the wrong KIND of thing for this server
// (internal/catalog/catalog.go:27-34's own distinction between
// ErrIncompatible and ErrWrongProjectKind); ModStateNotFound means the
// project could not be resolved at all, which has nothing to do with
// version compatibility. not_found is also exactly what a 404-shaped
// upstream outage produces (modrinth.go maps 404 to ErrNotFound), so it is
// the string a false-positive customer is most likely to read.
func modVerdictProblemClause(ev modcheck.Change, name, kind string) string {
	switch ev.To {
	case store.ModStateNoBuild:
		return fmt.Sprintf("%s has no build for %s %s", name, ev.Type, ev.Version)
	case store.ModStatePrereleaseOnly:
		return fmt.Sprintf("%s has no stable build for %s %s — only pre-releases", name, ev.Type, ev.Version)
	case store.ModStateWrongKind:
		return fmt.Sprintf("%s is not a %s on %s", name, kind, ev.Source)
	case store.ModStateNotFound:
		return fmt.Sprintf("%s was not found on %s", name, ev.Source)
	default:
		// Defensive: modcheck only ever writes one of the four states above
		// (stateFor) into a Change with a fatal To — modVerdictRouting only
		// alerts when To is fatal. Should a future advisory code somehow
		// reach here, say the literal verdict rather than guess a sentence
		// that would be false about it.
		return fmt.Sprintf("%s has verdict %q on %s %s", name, ev.To, ev.Type, ev.Version)
	}
}

// modVerdictVersionAdviceHelps reports whether "switch to a version that
// supports it" is TRUE advice for this verdict. Only no_build and
// prerelease_only are actually about version compatibility; wrong_kind and
// not_found are not fixed by picking a different Minecraft version, so
// offering that advice for them is false (review round 2, Imp-2).
func modVerdictVersionAdviceHelps(to string) bool {
	return to == store.ModStateNoBuild || to == store.ModStatePrereleaseOnly
}

// modVerdictAlertMaxNamed caps how many plugin clauses modVerdictAlertText
// names individually (review round 2, Imp-4): Discord's embed description
// limit is 4096 bytes and alerter.Send only logs a non-2xx response, so an
// unbounded join (a modded server with ~140 mods going fatal on one version
// bump) would make Discord silently reject the whole message — the customer
// receives NOTHING. The true total always stays in the subject's leading
// count; only the named list is capped, with ", and N more" for the rest.
const modVerdictAlertMaxNamed = 10

// modVerdictAlertText builds the single Discord alert for one server's sweep
// (review round 1, C1: at most one message per server per Sweep/SweepServer
// run, however many plugins changed) — or ("", 0) if changes is empty or
// none of its entries should alert (modVerdictRouting's second result).
// hostname and the server's type are read from changes[0] — every entry in
// one OnSweepComplete batch is the same server, so there is nothing to pass
// separately.
//
// The tail states one of two outcomes, gated by cluster.SkipFatalModsEnabled()
// — the SAME package state cluster.SpecFromStore and provision.Provisioner.Spec
// filter by (Task 7, spec 2026-08-23-plugin-install-validity), so this text can
// never say something the container behavior does not back up. Before Task 7,
// store.InstallableMods had zero non-test callers and provision/env.go put
// every mod into MODRINTH_PROJECTS regardless of verdict, so the switch was
// rejected outright (config.go's validateLoaded, review round 2 Crit-1) and
// this function stated only the fail-to-start outcome, unconditionally.
//
// "can no longer be installed" is dropped entirely: on the version-change
// path nothing about the plugin changed (only the server's version did), and
// a plugin surfaced by the one-time post-migration backfill may have been
// broken for months before this feature could see it. Both would assert a
// regression that did not just happen — this only ever reports a fact newly
// LEARNED, never a change newly caused.
func modVerdictAlertText(changes []modcheck.Change) (message string, color int) {
	if len(changes) == 0 {
		return "", 0
	}
	var alerting []modcheck.Change
	for _, ev := range changes {
		if _, alert := modVerdictRouting(ev); alert {
			alerting = append(alerting, ev)
		}
	}
	if len(alerting) == 0 {
		return "", 0
	}

	hostname := changes[0].Hostname
	kind := catalog.InstallKind(changes[0].Type)
	if kind == "" {
		// Defensive default: every Change reaching here was earned against a
		// catalog.Checkable server type (PAPER/PURPUR/FABRIC/FORGE/NEOFORGE),
		// all of which InstallKind maps to a real noun — this never fires in
		// practice.
		kind = "plugin"
	}
	tab := diag.TabName(changes[0].Type)

	versionAdviceHelps := true
	allSameState := true
	for _, ev := range alerting {
		if !modVerdictVersionAdviceHelps(ev.To) {
			versionAdviceHelps = false
		}
		if ev.To != alerting[0].To {
			allSameState = false
		}
	}

	var subject string
	if len(alerting) == 1 {
		subject = modVerdictProblemClause(alerting[0], nameOf(alerting[0]), kind)
	} else if allSameState {
		// The dominant real case (review round 3 minor): an entire modded
		// server going the same kind of fatal at once. Ten-plus repetitions
		// of the same ~30-char boilerplate ("X has no build for PAPER
		// 1.22.0") is worse for the reader than stating it once and just
		// listing names.
		names := make([]string, len(alerting))
		for i, ev := range alerting {
			names[i] = nameOf(ev)
		}
		subject = fmt.Sprintf("%s: %s", modVerdictCollapsedClause(alerting[0], len(alerting), kind+"s"), joinCapped(names, ", "))
	} else {
		clauses := make([]string, len(alerting))
		for i, ev := range alerting {
			clauses[i] = modVerdictProblemClause(ev, nameOf(ev), kind)
		}
		// Imp-1: the noun must match the server's own loader family — a
		// FABRIC server's fatal mods are "mods", not "plugins", the same
		// defect class internal/diag fixed 2026-08-23 (see TabName's doc)
		// and this branch already reintroduced once in the tab name before
		// TabName closed that. The subject line is the third place it can
		// recur, and it did: the noun here was hardcoded "plugins" until
		// this fix.
		subject = fmt.Sprintf("%d %ss can't run on this server: %s", len(alerting), kind, joinCapped(clauses, "; "))
	}

	pronoun, supportsClause := "it", " or switch to a version it supports"
	if len(alerting) > 1 {
		pronoun, supportsClause = "them", " or switch to a version that supports them"
	}
	if !versionAdviceHelps {
		supportsClause = ""
	}

	var tail, emoji string
	var alertColor int
	switch {
	case cluster.SkipFatalModsEnabled() && len(alerting) == 1:
		tail = fmt.Sprintf("It will be skipped on the next start, so this no longer blocks the boot — remove it in the %s tab to stop seeing this.", tab)
		emoji, alertColor = "🟠", 0xddaa33
	case cluster.SkipFatalModsEnabled():
		tail = fmt.Sprintf("They will be skipped on the next start, so this no longer blocks the boot — remove them in the %s tab to stop seeing this.", tab)
		emoji, alertColor = "🟠", 0xddaa33
	default:
		// Matches OnStartFailed's severity color/emoji above: with the switch
		// off (or not applicable) a fatal verdict really does mean the server
		// won't boot, same as a crash.
		tail = fmt.Sprintf("Your server will fail to start until you remove %s in the %s tab%s.", pronoun, tab, supportsClause)
		emoji, alertColor = "🔴", 0xcc3333
	}

	return fmt.Sprintf("%s **%s**: %s. %s", emoji, hostname, subject, tail), alertColor
}

// nameOf returns a Change's display name, falling back to its bare project
// id when no catalog display name was ever recorded.
func nameOf(ev modcheck.Change) string {
	if ev.Name != "" {
		return ev.Name
	}
	return ev.ProjectID
}

// modVerdictCollapsedClause is modVerdictProblemClause's plural form, used
// when every alerting change in a batch shares the same To state (review
// round 3 minor). wrong_kind's collapsed form deliberately avoids calling
// the items "plugins"/"mods" — that verdict means they are NOT correctly one
// of those, so labeling a list of them with kindPlural would contradict the
// sentence itself.
func modVerdictCollapsedClause(ev modcheck.Change, count int, kindPlural string) string {
	switch ev.To {
	case store.ModStateNoBuild:
		return fmt.Sprintf("%d %s have no build for %s %s", count, kindPlural, ev.Type, ev.Version)
	case store.ModStatePrereleaseOnly:
		return fmt.Sprintf("%d %s have no stable build for %s %s — only pre-releases", count, kindPlural, ev.Type, ev.Version)
	case store.ModStateWrongKind:
		return fmt.Sprintf("%d items are filed under the wrong category on %s", count, ev.Source)
	case store.ModStateNotFound:
		return fmt.Sprintf("%d %s were not found on %s", count, kindPlural, ev.Source)
	default:
		return fmt.Sprintf("%d %s have verdict %q on %s %s", count, kindPlural, ev.To, ev.Type, ev.Version)
	}
}

// joinCapped joins items with sep, capping at modVerdictAlertMaxNamed and
// appending "<sep>and N more" for the rest — using the SAME separator
// throughout (review round 3 minor: a prior version always appended
// ", and N more" regardless of the join separator, so a semicolon-joined
// clause list read as "A; B; C, and 37 more" — semicolons between items but
// a comma before the overflow).
func joinCapped(items []string, sep string) string {
	shown := items
	var more int
	if len(shown) > modVerdictAlertMaxNamed {
		more = len(shown) - modVerdictAlertMaxNamed
		shown = shown[:modVerdictAlertMaxNamed]
	}
	joined := strings.Join(shown, sep)
	if more > 0 {
		joined = fmt.Sprintf("%s%sand %d more", joined, sep, more)
	}
	return joined
}

func main() {
	// TrueTick stays open for another month (founder, 2026-11-05) on paid plans
	// only: the shutdown gate (api.ServiceClosing) is off again, the free plan
	// is closed and no credit comes from anything but a payment
	// (internal/api/shutdown.go).
	api.FreePlanEnded = true
	api.UnpaidCreditEnded = true
	// Free for everyone until the service closes (founder, 2026-11-09): every
	// account created from now on is comped (100 %) through December 1, the
	// same comp existing accounts got by hand (internal/api/shutdown.go).
	api.SignupCompUntil = time.Date(2026, 12, 1, 23, 59, 59, 0, time.UTC)
	// One-off: the "TrueTick is staying open" email (announcereopen.go).
	if len(os.Args) > 1 && os.Args[1] == "announce-reopen" {
		if err := announceReopenMain(os.Args[2:], os.Stdout); err != nil {
			log.Fatalf("announce-reopen: %v", err)
		}
		return
	}
	// One-off: the "TrueTick is shutting down" email (announceshutdown.go).
	if len(os.Args) > 1 && os.Args[1] == "announce-shutdown" {
		if err := announceShutdownMain(os.Args[2:], os.Stdout); err != nil {
			log.Fatalf("announce-shutdown: %v", err)
		}
		return
	}
	// One-off: the Terms §8 email notice (announceterms.go), run by hand on
	// the control node; it queues outbox rows and exits.
	if len(os.Args) > 1 && os.Args[1] == "announce-terms" {
		if err := announceTermsMain(os.Args[2:], os.Stdout); err != nil {
			log.Fatalf("announce-terms: %v", err)
		}
		return
	}
	cfgPath := "config.yaml"
	if len(os.Args) > 1 {
		cfgPath = os.Args[1]
	}
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	ctx := context.Background()

	// Error tracking (ADR-0030): inert without SENTRY_DSN. Component sets the
	// Sentry ServerName so control, agent and edge processes are distinguishable.
	// Placed before the edge/agent early-returns so all three modes are covered;
	// the deferred flush covers every path out of main.
	component := "controlplane"
	switch cfg.Mode {
	case "agent":
		component = "agent"
	case "edge":
		component = "edge"
	}
	flush := obs.Init(component, os.Getenv("SENTRY_RELEASE"))
	defer flush()

	// Edge mode: standalone player-traffic proxy. No DB/API key/cluster certs —
	// it's a thin EdgeService client. Branch before the agent/DB guards.
	if cfg.Mode == "edge" {
		if err := runEdge(ctx, cfg); err != nil {
			log.Fatalf("edge: %v", err)
		}
		return
	}

	// Front-proxy mode: per-region L4 router that fetches the region route map
	// from control over mTLS and splices players to the correct node-edge.
	// No DB or API key needed. Branch before the RCON key load: like edge, it
	// never touches a game container.
	if cfg.Mode == "frontproxy" {
		if err := runFrontProxy(ctx, cfg); err != nil {
			log.Fatalf("frontproxy: %v", err)
		}
		return
	}

	// api-01: every game container gets its own RCON password, derived from a
	// node key no container ever sees. Loaded here, once, for the two modes left,
	// which provision and dial containers (agent below, control after it); edge
	// and frontproxy returned above — an edge box does not even mount the data
	// root the key lives in.
	if err := loadRconKey(&cfg); err != nil {
		log.Fatalf("rcon key: %v", err)
	}

	// Agent mode: DB-less data-plane agent that takes orders from a remote
	// control node. Branch before the DATABASE_URL/MCHOST_API_KEY guard —
	// agent mode needs neither a DB connection nor the API key.
	if cfg.Mode == "agent" {
		if err := runAgent(ctx, cfg); err != nil {
			log.Fatalf("agent: %v", err)
		}
		return
	}

	dsn := os.Getenv("DATABASE_URL")
	apiKey := os.Getenv("MCHOST_API_KEY")
	if dsn == "" || apiKey == "" {
		log.Fatal("DATABASE_URL and MCHOST_API_KEY must be set")
	}

	if err := store.RunMigrations(ctx, dsn); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	st, err := store.New(ctx, dsn)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	// Upsert this box's node row so the FK (servers.node_id) and the registry
	// are consistent with the deploy config (ADR-0027 Phase A). Idempotent.
	if err := st.UpsertNode(ctx, store.Node{
		ID:         cfg.NodeID,
		Region:     cfg.Region,
		Label:      "", // empty → regionDefaultLabel fallback (NA/EU), not the raw region code
		Kind:       "local",
		PublicHost: cfg.PublicHost,
		PublicIP:   cfg.PublicIP,
		State:      "active",
		Provider:   "manual",
		Role:       "baseline",
	}); err != nil {
		log.Fatalf("upsert node: %v", err)
	}
	log.Printf("node registered: id=%s region=%s", cfg.NodeID, cfg.Region)
	cache, err := registry.New(ctx, st)
	if err != nil {
		log.Fatalf("cache: %v", err)
	}
	eng, err := lifecycle.NewDockerEngine()
	if err != nil {
		log.Fatalf("docker: %v", err)
	}
	// newProvisionConfig also arms cluster's kill-switch flag as a side
	// effect (review round 2, I4) — see its doc for why that side effect
	// lives inside this call rather than a separate, silently-deletable
	// statement here.
	cpuTiers := cfg.cpuTiers()
	provCfg := newProvisionConfig(cfg)
	provr := provision.New(eng, provision.NewPortAllocator(cfg.DataPlane.PortFrom, cfg.DataPlane.PortTo),
		provCfg, st)

	cat := catalog.New(os.Getenv("CF_API_KEY"), os.Getenv("CF_API_BASE_URL"))
	if cat.CFEnabled() {
		log.Printf("catalog: CurseForge enabled")
	} else {
		log.Printf("catalog: CurseForge disabled (CF_API_KEY not set)")
	}
	installer := install.New(eng, provr, installStates{cache: cache, st: st}, cfg.DataPlane.MaxConcurrentInstalls, 30*time.Minute)

	startupCache := startup.NewCache()

	console := rconConsole{creds: cfg.rconCredentials(), offset: cfg.DataPlane.RconPortOffset, timeout: 3 * time.Second}

	// Shared Alerter for TPS-drop notifications (collector) and start-failure /
	// recovery notifications (OnStartFailed/OnStartRecovered hooks below). One
	// instance reuses the same SSRF-safe HTTP client across both code paths.
	alerter := serverstats.NewAlerter()

	// Email mailer (ADR-0020 layer 2): config-gated SMTP, same pattern as the
	// Paddle rail — env-set => active, else nil (verification links aren't
	// sent). SMTP creds live in env (not the yaml): SMTP_HOST/PORT/USER/PASS/FROM.
	// Declared this early (before ctlCfg) so opsNotify below — and, through it,
	// ctlCfg.OnCrashDetected — can already see it; the goroutines/services that
	// used to sit next to this block (notify-email worker, capacityBuffer) read
	// the `mailer` variable further down and are unaffected by the move.
	var mailer email.Mailer
	smtpHost, smtpFrom := os.Getenv("SMTP_HOST"), os.Getenv("SMTP_FROM")
	if smtpHost != "" && smtpFrom != "" {
		smtpPort := 587
		if p := os.Getenv("SMTP_PORT"); p != "" {
			if n, err := strconv.Atoi(p); err == nil {
				smtpPort = n
			} else {
				log.Printf("SMTP_PORT %q invalid, defaulting to 587", p)
			}
		}
		mailer = email.NewSMTPMailer(smtpHost, smtpPort, os.Getenv("SMTP_USER"), os.Getenv("SMTP_PASS"), smtpFrom)
		log.Printf("mailer configured (SMTP %s:%d)", smtpHost, smtpPort)
	} else {
		log.Printf("SMTP_* unset -- email sending disabled")
	}
	if cfg.EmailVerificationRequired && mailer == nil {
		log.Printf("WARNING: emailVerificationRequired is true but SMTP is not configured — users cannot verify their email")
	}

	// Operator alert rail shared by the crash notifier (this node's own
	// reconciler below, and remote agents via ctrlSrv.SetCrashNotifier further
	// down) and the memory watch. Both are operator-facing only — nothing here
	// reaches customers (ALERT_DISCORD_WEBHOOK, same channel capacityBuffer
	// already uses; Discord is the only operator channel — ADR-0058, the SMTP
	// rail above stays reserved for customer mail and its Resend free quota).
	opsWebhook := os.Getenv("ALERT_DISCORD_WEBHOOK")
	opsNotify := capwatch.NewNotifier(opsWebhook, nil, log.Printf)
	// Warn now, at startup, rather than let an operator discover it via a
	// missing alert: memWatch/capacityBuffer.enabled=true only arms the
	// MONITOR — the channel is a separate env-gated dependency read at
	// container creation (see docs/ops/deploy.md §4j), so `docker restart`
	// after editing memWatch/capacityBuffer in the YAML config brings the
	// monitor up (its "running" log line is real) while leaving opsNotify a
	// silent no-op if ALERT_* was never baked into this container. Same shape
	// as capacityBuffer's own pre-existing check below; this one is early and
	// covers memWatch too since memWatch has no check of its own.
	if (cfg.MemWatch.Enabled || cfg.CapacityBuffer.Enabled) && opsWebhook == "" {
		log.Printf("warning: memWatch/capacityBuffer enabled but no alert channel (ALERT_DISCORD_WEBHOOK unset) — alerts go to log only")
	}
	// Cooldown shared by both crash-alert paths (this node's own reconciler via
	// crashAlertDedup below, and remote agents via ctrlSrv.SetCrashNotifier
	// further down) so an operator sees the same suppression window regardless
	// of which node a crash happened on.
	const crashAlertCooldown = 10 * time.Minute
	// Local counterpart to ControlServer's crashMark/notifyCrash dedup
	// (internal/clustersvc/controlserver.go) — that mechanism only exists on
	// ControlServer (built inside the cluster-transport block further down,
	// conditional on cluster certs being configured), so it can't cover this
	// node's own reconciler, which runs unconditionally.
	localCrashAlerts := newCrashAlertDedup(crashAlertCooldown, time.Now)

	// Single process-wide tracker of servers with a node-move in flight (task
	// 5 brief resolution #2). Wired into BOTH gates that must refuse a wake
	// during a move: this node's own lifecycle.Controller (ctlCfg.Moving,
	// below) AND the remote-agent path (controlGates.Moving, used by
	// AuthorizeWake, further down) — two separate instances would each see
	// only half the picture and defeat the gate.
	moveInflight := servermove.NewInflight()

	// Held renames (ADR-0083, Task 16b): a rename whose node and database may
	// disagree keeps BOTH ids latched on moveInflight, and that latch must
	// survive this restart. Every unsettled intent is latched HERE — before the
	// local controller exists, before the first ReconcileAll, before any
	// goroutine and before any listener accepts a join, a wake or an API call
	// (TestBootLatchesHeldRenamesBeforeAnythingCanReconcileOrWake). Nothing
	// above this line reconciles or wakes: migrations, the store, this node's
	// row, the registry load, the Docker client, the provisioner and the
	// installer (whose workers start only on Begin) are all inert. The records
	// half (svc.RestoreHeldRenames) runs once svc exists.
	heldRenames, err := restoreRenameLatches(ctx, st, moveInflight)
	if err != nil {
		log.Fatalf("FATAL: cannot read server_rename_intents at boot (%v) — refusing to start: a held rename would be left unlatched, and the first reconcile or join could reprovision its old id into an empty world on a fresh port", err)
	}

	// statsCollector holds the stats collector for ctlCfg.Contention below.
	// It is an atomic pointer rather than a plain variable because the
	// collector is built much later in start-up (serverstats.New, further
	// down) while the reconcile/bake goroutine started in between already
	// calls CapacitySnapshot -> Contention: a plain var would be a genuine
	// data race, however wide the timing margin looks.
	var statsCollector atomic.Pointer[serverstats.Collector]

	// billStops marks the servers the meter / flat biller are stopping, for
	// OnTransition below (billingnotify.go). Declared before ctlCfg, whose
	// OnTransition reads it; the billers get it wrapped around the router.
	billStops := &billingStops{}
	transitions := transitionNotices{st: st, server: cache.GetServer, stops: billStops, now: time.Now, spawn: goNotice}

	ctlCfg := lifecycle.ControllerConfig{
		NodeID:             cfg.NodeID,
		StartTimeout:       cfg.StartTimeout.Duration,
		StartTimeoutModded: cfg.StartTimeoutModded.Duration,
		PollInterval:       cfg.PollInterval.Duration,
		Cap: lifecycle.Capacity{
			Cores:         cfg.DataPlane.Cores,
			RAMMB:         cfg.DataPlane.RAMMB,
			HeadroomCores: cfg.DataPlane.HeadroomCores,
			FreePoolCores: cfg.DataPlane.FreePoolCores,
		},
		CpusPerServer: cfg.DataPlane.CpusPerServer,
		CPUTiers:      cpuTiers,
		// CurseForgeEnabled (ADR-0079) mirrors the SAME provision config the
		// provisioner itself was built from (provCfg above) — not a second
		// os.Getenv("CF_API_KEY") read, which would silently drift the day
		// that config gains a fallback or derivation the env var lacks.
		CurseForgeEnabled: provCfg.CFAPIKey != "",
		// Contention feeds the node's MEASURED cpu usage into the capacity
		// snapshot (spec 2026-09-09 §3.1.3), alongside the reserved figures.
		// The collector does not exist yet at this point in start-up, so the
		// hook reads it through statsCollector above; a nil collector reports
		// ok=false — NO READING, never a fabricated idle node.
		Contention: func() (float64, float64, time.Time, bool) {
			sc := statsCollector.Load()
			if sc == nil {
				return 0, 0, time.Time{}, false
			}
			return sc.Contention()
		},
		PreStart: preStartHook(cache, provr),
		// WantsProxyHeader tells the readiness prober to connect with a PROXY protocol
		// header so Paper-family servers see the real player IP instead of the proxy's
		// loopback address. Dormant when toBackend is false (the default); enabled at
		// rollout by flipping dataPlane.proxyProtocol.toBackend in config.
		WantsProxyHeader: func(id string) bool {
			srv, ok := cache.GetServer(ctx, id)
			return ok && proxyHeaderWanted(cfg.DataPlane.ProxyProtocol.ToBackend, srv, cfg.DataPlane.DefaultVersion)
		},
		// Graceful world-save before stop (F1): flush chunks via RCON so docker's
		// SIGTERM/stop-grace doesn't SIGKILL mid-save. Best-effort — a hibernated or
		// unreachable server just no-ops; the error is logged, never blocks the stop.
		PreStop: func(ctx context.Context, id string) error {
			srv, ok := cache.GetServer(ctx, id)
			if !ok || srv.Addr == "" {
				return nil
			}
			_, flush, _ := saveCommands(srv.Type, srv.Version)
			if _, err := console.Run(ctx, srv.Addr, flush); err != nil {
				log.Printf("PreStop %s %s: %v", flush, id, err)
			}
			return nil
		},
		InstallActive: installer.Active,
		// Frozen-account gate enforced inside admit, checked FIRST among the
		// account gates (admin-ops, slice 3): an operator freeze refuses every
		// wake path regardless of balance/plan. Fail-OPEN on a store error —
		// freeze is ops tooling, not a security boundary, so a DB blip must
		// never brick starts platform-wide.
		AccountFrozen: func(ctx context.Context, acc string) bool {
			frozen, _, err := st.AccountFrozen(ctx, acc)
			if err != nil {
				log.Printf("frozen gate %s: %v (fail-open)", acc, err)
				return false
			}
			return frozen
		},
		// Node-transfer gate enforced inside admit (task 5): refuses to wake a
		// server whose data is mid-copy to another node — see moveInflight above.
		Moving: moveInflight.Moving,
		// Balance gate enforced inside admit, so every wake path (proxy join, RPC,
		// bake) refuses to run a server whose owner has a non-positive balance —
		// unfunded servers never spend jar/world disk or CPU (ADR-0020). One wallet
		// read per wake; cheap.
		BalanceOK: func(acc string) bool {
			ok, err := st.AccountFunded(ctx, acc) // positive wallet or an active comp
			return err == nil && ok
		},
		// Free-tier grant gate enforced inside admit (spec §5a): refuses a
		// free-plan wake once the account's monthly awake-seconds total reaches
		// cfg.FreeGrantHours*3600 — checked only for b.Plan=="free" (admit's
		// gate), so a paid server of the same account is never affected. Mirrors
		// BalanceOK's error handling exactly: a store error fails CLOSED (false)
		// rather than letting a transient read failure smuggle wake time past an
		// exhausted grant.
		FreeGrantOK: func(acc string) bool {
			total, err := st.FreeAwakeSeconds(ctx, acc, time.Now().UTC().Format("2006-01"))
			if err != nil {
				return false
			}
			return total < int64(cfg.FreeGrantHours)*3600
		},
		// Monthly spend-cap gate enforced inside admit (spec 2026-07-07): refuses
		// a metered-plan wake once the account's spend since the start of the UTC
		// calendar month reaches its configured cap — checked only for
		// b.Plan=="metered" (admit's gate), so a flat/free server of the same
		// account is never affected. UNLIKE FreeGrantOK/BalanceOK above (fail
		// CLOSED on a store error), this is the deliberate INVERSE: a spend cap
		// is a user convenience, not a security gate, so a transient read
		// failure or an unset cap (0 = disabled) must never sleep a paying
		// user's server — it fails OPEN (returns true = allow the wake).
		SpendCapOK: func(acc string) bool {
			// A comped account is not charged: an earlier cap must not keep it asleep.
			if comped, err := st.AccountComped(ctx, acc); err == nil && comped {
				return true
			}
			cap, err := st.SpendCap(ctx, acc)
			if err != nil || cap == 0 {
				return true
			}
			spent, err := st.MonthSpend(ctx, acc)
			if err != nil {
				return true
			}
			return spent < cap
		},
		// Disk floor gate on start/bake (ADR-0020 §1.3) — the single chokepoint
		// both StartServer and the bake worker pass through.
		MinFreeDiskMB: cfg.DataPlane.MinFreeDiskMB,
		FreeDiskMB:    provision.FreeDiskMB,
		DataRoot:      cfg.DataPlane.DataRoot,
		ReportStartup: func(id, logs string, modded bool) { startupCache.Set(id, startup.Parse(logs, modded)) },
		ClearStartup:  startupCache.Clear,
		RecordStartError: func(id, msg string) {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := st.SetServerStartError(rctx, id, msg); err != nil {
				log.Printf("start-error persist %s: %v", id, err)
			}
		},
		StartFailLatchThreshold: 3,
		StartFailCooldown:       5 * time.Minute,
		// Emit a Discord push notification when a server wakes (RUNNING) or sleeps
		// (HIBERNATED), and the matching admin-timeline event — except no sleep
		// DM for a biller's stop (transitionNotices, billingnotify.go).
		// Best-effort: a failed insert only drops a notification.
		OnTransition: transitions.hook,
		// Post a Discord embed when a server latches into start_failed. Runs in a
		// goroutine so a slow Discord POST never blocks the controller's per-server
		// lock (mirrors the OnTransition goroutine precedent). Best-effort: if the
		// POST fails or the server has no webhook set, the failure is only logged.
		// Also called for agent-node servers, via ctrlSrv.SetStartHooks below.
		OnStartFailed: func(id string) {
			go func() {
				rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				srv, ok := cache.GetServer(rctx, id)
				if !ok || srv.AlertWebhookURL == "" {
					return
				}
				d := diag.Diagnose(srv.StartError, diag.Context{
					ServerType: srv.Type,
					Loader:     diag.LoaderFromType(srv.Type),
					MCVersion:  srv.Version,
					RamMb:      srv.RamMB,
				})
				reason := d.Summary()
				if reason == "" {
					reason = "crashed on startup"
				}
				alerter.Send(srv.AlertWebhookURL, srv.Hostname,
					fmt.Sprintf("🔴 **%s**: failed to start — %s", srv.Hostname, reason), 0xcc3333)
			}()
		},
		// Page the operator when the disk floor starts refusing work. Throttled:
		// the gate refuses on EVERY wake attempt (one incident logged 344 in
		// under three hours), so an unthrottled hook would bury the channel.
		OnLowDisk: newLowDiskAlerter(lowDiskCooldown, time.Now, func(subject, body string) {
			go opsNotify(subject, body)
		}),
		// Post a Discord embed when a server with recent start failures later
		// starts successfully — this node's controller decides that from its
		// failure counter, which a manual retry resets before the attempt, so a
		// latch cleared by the owner's own Start posts nothing here.
		// Also called for agent-node servers, via ctrlSrv.SetStartHooks below.
		OnStartRecovered: func(id string) {
			go func() {
				rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				srv, ok := cache.GetServer(rctx, id)
				if !ok || srv.AlertWebhookURL == "" {
					return
				}
				alerter.Send(srv.AlertWebhookURL, srv.Hostname,
					fmt.Sprintf("🟢 **%s**: started successfully.", srv.Hostname), 0x33aa55)
			}()
		},
		// OnCrashDetected fires for this node's OWN locally-reconciled servers
		// (a remote agent's crashes are shipped over ReportState and alerted via
		// ctrlSrv.SetCrashNotifier instead — see the cluster-transport block
		// below). Dispatched on a goroutine: this hook runs inside the
		// reconciler's non-reentrant per-server lock (internal/lifecycle/reconcile.go),
		// and opsNotify performs a synchronous Discord POST + SMTP send —
		// blocking here would wedge reconciliation for every server on the node.
		// The log line is unconditional (cheap, local, useful audit trail even
		// when suppressed), but the actual send is gated on localCrashAlerts —
		// which suppresses an exact repeat (byte-identical reason, including
		// the log tail) for the same server within cooldown; see
		// crashAlertDedup's doc comment above for why that catches a
		// stable/empty-tail repeat but usually does NOT catch a real
		// wake→crash→wake loop (Paper/Vanilla timestamp every log line, so
		// successive tails differ). It also does NOT collapse a multi-server
		// event like a host reboot flipping every server on the node at once
		// — keyed on id, each server still alerts once, by design.
		OnCrashDetected: func(id string, code int64, tail string) {
			subject := fmt.Sprintf("Server crashed: %s (%s)", id, cfg.NodeID)
			// crashReason (cmd/controlplane/agent.go) is the same helper the
			// agent path uses for ReportState's Reason: it keeps the END of an
			// over-cap tail (the death, not the boot banter) and forces valid
			// UTF-8. Without it this control-node-local path built body from
			// the FULL log tail and handed it to opsNotify, which
			// head-truncates at 1900 chars (capwatch/notify.go) — discarding
			// the final lines on every crash, the exact defect fixed on the
			// agent path.
			body := crashReason(code, tail)
			log.Printf("crash ALERT: %s\n%s", subject, body)
			if localCrashAlerts.allow(id, body) {
				go opsNotify(subject, body)
			}
		},
	}
	// Email-verification bake gate (ADR-0020 layer 2): skip baking servers whose
	// owner is unverified, but ONLY when verification is required — otherwise the
	// gate stays nil (inert) so dev behaves as before.
	if cfg.EmailVerificationRequired {
		ctlCfg.EmailVerifiedOK = func(acc string) bool {
			ok, err := st.EmailVerified(ctx, acc)
			return err == nil && ok
		}
	}
	// Install admission (M-3): a SETUP_ONLY modpack install consumes pack-download
	// disk/network/CPU, so gate it on the same economic + disk checks as a wake.
	// Reuses the controller-config gate closures verbatim for parity with admit.
	installer.SetAdmit(func(srv store.Server) error {
		if ctlCfg.AccountFrozen != nil && ctlCfg.AccountFrozen(ctx, srv.AccountID) {
			return lifecycle.ErrAccountFrozen
		}
		// Node-transfer gate (task 6 review finding 3): a SETUP_ONLY install
		// writes into the server's data dir exactly like a live server would —
		// running one mid-move would write to the SOURCE node's copy after
		// streamData has already snapshotted it for the target, which the
		// target never sees (data loss, not just staleness). Same moveInflight
		// instance as ctlCfg.Moving above.
		if moveInflight.Moving(srv.ID) {
			return lifecycle.ErrServerMoving
		}
		if ctlCfg.MinFreeDiskMB > 0 && ctlCfg.FreeDiskMB != nil {
			if free, derr := ctlCfg.FreeDiskMB(ctlCfg.DataRoot); derr == nil && free < ctlCfg.MinFreeDiskMB {
				return lifecycle.ErrNodeLowOnDisk
			}
		}
		if ctlCfg.BalanceOK != nil && !ctlCfg.BalanceOK(srv.AccountID) {
			return lifecycle.ErrInsufficientBalance
		}
		if ctlCfg.EmailVerifiedOK != nil && !ctlCfg.EmailVerifiedOK(srv.AccountID) {
			return lifecycle.ErrEmailNotVerified
		}
		return nil
	})
	ctl := lifecycle.NewController(cache, eng, lifecycle.NewMCStatusProber(2*time.Second), ctlCfg)

	// Build the cluster Router (ADR-0027 Phase A). A single localNode wraps the
	// in-process controller; nodeOf resolves a serverID → nodeID via the registry
	// cache. The proxy wake path goes through the router instead of ctl directly,
	// installing the seam for Phase B remote nodes.
	//
	// fileStore and backups are created early (deps: cfg+st only) so localNode
	// can receive them. backups.SetQuiescer is called below after ctl is fully wired.
	fileStore := files.NewWithReadCap(cfg.DataPlane.DataRoot, cfg.DataPlane.FileReadCapMB<<20)
	backups := backup.New(cfg.DataPlane.DataRoot, cfg.DataPlane.BackupRoot, st, cfg.DataPlane.BackupRetention)
	backups.SetDiskGuard(backup.DiskGuard{MinFreeMB: cfg.DataPlane.MinFreeDiskMB, FreeMB: provision.FreeDiskMB})
	localNode := cluster.NewLocalNode(
		ctl,
		provr,
		clusterFileStore{fileStore},
		clusterBackupManager{backups, cfg.DataPlane.BackupRoot},
		clusterConsole{console: console, eng: eng, cache: cache},
		localLogs{eng: eng, cache: cache},
		installer,
		filepath.Join(cfg.DataPlane.DataRoot, ".tmp"),
	)
	// Databases: optional MariaDB provisioner (Ф4). Wire into localNode when
	// enabled so the co-located control node can provision databases without a
	// round-trip to a remote agent. Inert when Enabled=false.
	{
		dbOps, dbErr := buildDatabaseOps(cfg.DataPlane.Database)
		if dbErr != nil {
			log.Fatalf("dataPlane.database: %v", dbErr)
		}
		if dbOps != nil {
			localNode.SetDatabaseOps(dbOps)
		}
	}
	// Disk measurement for the quota sweep. Wired on the local node (not called
	// directly by the sweep) so that every server is measured on the node that
	// actually holds its bytes, via the router — see the quota worker below.
	localNode.SetDirSize(func(id string) (int64, bool, error) {
		return provision.DirSizeMB(filepath.Join(cfg.DataPlane.DataRoot, id))
	})
	// Lag-diagnosis probe for this node's own co-located servers (Task 8b —
	// closes the routing gap Task 8 left: SetDiagnoseProbe was never called
	// anywhere, so Diagnose always errored "no diagnose prober wired" even
	// for servers running right here). Same production sources the stats
	// collector above already uses (eng.Stats, HTTPGCSource/HTTPHeapSource,
	// rcon.DialServer), composed once and shared by both the control node's own
	// server and (via agent.go's mirror wiring) every agent node.
	localNode.SetDiagnoseProbe(newDiagnoseProbe(diagnoseProbeDeps{
		nodeID: cfg.NodeID,
		specOf: func(id string) (store.Server, bool) { return cache.GetServer(ctx, id) },
		stats:  eng.Stats,
		gc:     diagnose.GCFunc(serverstats.HTTPGCSource(diagnoseGCTimeout)),
		heap:   diagnose.HeapFunc(serverstats.HTTPHeapSource(diagnoseHeapTimeout)),
		window: diagnoseProbeWindow,
		heapURLFor: func(serverType, addr string) string {
			return heapURLFor(cfg, serverType, addr)
		},
		quotaCoresFor: func(ramMB int) float64 {
			return cpuTiers.CPUsForRAM(ramMB, cfg.DataPlane.CpusPerServer)
		},
		rconAddrFor: func(gameAddr string) (string, error) {
			return provision.RconAddr(gameAddr, cfg.DataPlane.RconPortOffset)
		},
		rconDial: func(addr string) (serverstats.RCONConn, error) {
			return rcon.DialServer(addr, cfg.rconCredentials(), diagnoseRCONTimeout)
		},
		levelNameFor: func(id string) (string, error) {
			return provision.ReadLevelName(filepath.Join(cfg.DataPlane.DataRoot, id))
		},
	}))
	router := cluster.NewRouter(
		func(serverID string) (string, bool) {
			b, ok := cache.ResolveByID(serverID)
			if !ok {
				return "", false
			}
			return b.NodeID, true
		},
		routerSpecOf(ctx, cache),
		map[string]cluster.NodeClient{cfg.NodeID: localNode},
	)
	// Node-transfer gate for BeginInstall (task 6 review CRITICAL finding 1):
	// installer.SetAdmit above only covers servers on THIS process's own local
	// node — a server on a remote agent node never reaches it, since
	// Router.BeginInstall dials straight through to the agent's own installer.
	// SetMovingCheck closes that path too, with the SAME moveInflight instance,
	// before either NodeClient (local or remote) is ever reached.
	router.SetMovingCheck(moveInflight.Moving)

	// Cloudflare DNS client for region-less per-server A-records (ADR-0046).
	// Built HERE rather than next to svc.SetCloudDNS below because the move
	// pipeline (right after this) needs the very same client: one instance,
	// one ownership marker, so a record a move writes is a record ReconcileDNS
	// recognises as its own. Empty zone/token → Noop (no record management).
	var dnsClient clouddns.Client = clouddns.Noop{}
	if cfg.CloudflareZoneID != "" && cfg.CloudflareAPIToken != "" {
		dnsClient = clouddns.NewCloudflare(cfg.CloudflareZoneID, cfg.CloudflareAPIToken, "", clouddns.MarkerFor(cfg.Domain))
	}

	// Node-move pipeline (task 7): assembled from the real router/cache/store
	// and bound to the SAME moveInflight instance the gates above already
	// consult (router.SetMovingCheck, ctlCfg.Moving, controlGates.Moving
	// further down) — Move is the only writer of that instance (Begin/End);
	// every other consumer only reads it via Moving. Wired into api.Service
	// via svc.SetMover below, once svc exists.
	mover := servermove.New(newMoverDeps(router, cache, st,
		// The move repoints the server's public address itself instead of
		// waiting for the 15-minute ReconcileDNS tick to notice (see
		// newMoveDNSRepointer, and servermove.Deps.RepointDNS for why the
		// pipeline treats a failure here as fatal). st, not the api.Service
		// node registry: this must read nodes.public_ip live.
		newMoveDNSRepointer(dnsClient, st, st, cfg.Domain, cfg.RegionlessHostnames(), log.Printf),
	), moveInflight)

	// State reconciliation (ADR-0016): force DB states back into agreement with
	// Docker -- once synchronously before any traffic/billing, then periodically.
	reprov := reprovisioner{cache: cache, prov: provr}
	ctl.ReconcileAll(ctx, cache.List(), reprov)

	// Forensics: wrap the hibernator so an idle-initiated stop gets its own
	// idle.stop event (detail = the per-server idle timeout, when set).
	mon := newIdleMonitor(ctl, st, cache, cfg.NodeID, cfg.IdleTimeout.Duration)
	// Edge-split: connection counts now arrive from the edge via EdgeService
	// snapshots, not in-process Track. Grace bridges a cold wake→first-snapshot; a
	// silent edge pauses hibernation only where the RCON player count is unknown.
	mon.UseSnapshots(60*time.Second, 3*cfg.SessionReportInterval.Duration)
	// Seed the monitor with every running server after each reconcile pass: a
	// server can reach RUNNING without a proxy join (panel StartServer, restart
	// survivor) and would otherwise never idle out, billing until the wallet
	// drains. Seed is a no-op for entries mid-countdown or with players.
	// serversOnNode returns the subset of records whose NodeID matches nodeID.
	// When nodeID is "" all records are returned (single-node / legacy behaviour).
	serversOnNode := func(all []lifecycle.ServerRecord, nodeID string) []lifecycle.ServerRecord {
		if nodeID == "" {
			return all
		}
		out := all[:0:0]
		for _, s := range all {
			if s.NodeID == nodeID {
				out = append(out, s)
			}
		}
		return out
	}

	seedRunning := func() { seedIdleMonitor(mon, cache.List(), cfg.NodeID) }
	seedRunning()
	go func() {
		defer obs.Recover("reconcile")
		t := time.NewTicker(cfg.ReconcileInterval.Duration)
		defer t.Stop()
		for range t.C {
			ctl.ReconcileAll(ctx, cache.List(), reprov)
			seedRunning()
			// Model B (spec 2026-09-09 §3.1.2): keep the CPU caps of RUNNING
			// servers on the current tier table without a restart — this is
			// what makes reverting the table a rollback and not a redeploy.
			// Compares every pass and writes only on drift, so a node whose
			// config carries no burst issues zero updates, and a node being
			// disarmed rolls its containers back within one tick.
			//
			// st.GetServer, not cache.GetServerForSpec (the opposite of
			// preStartHook, whose doc above explains why THAT path must not
			// use the plain row): the CPU plan needs only Type/RamMB/Container,
			// and the network enrichment GetServerForSpec adds exists for
			// rendering config, which this path never does. Skipping it saves
			// up to three queries plus one per member, per networked server,
			// per tick.
			var running []store.Server
			for _, rec := range serversOnNode(cache.List(), cfg.NodeID) {
				if rec.State != lifecycle.StateRunning {
					continue
				}
				if srv, err := st.GetServer(ctx, rec.ID); err == nil {
					running = append(running, srv)
				} else {
					log.Printf("cpu-reconcile %s: skipped (%v)", rec.ID, err)
				}
			}
			if n := provr.ReconcileCPUAll(ctx, running); n > 0 {
				log.Printf("cpu-reconcile: %d running server(s) updated in place", n)
			}
			// BakeNext is NOT self-serializing — it must stay inline in this
			// single goroutine. Running it concurrently (go ctl.BakeNext...)
			// would allow parallel world-gens and degrade active servers.
			ctl.BakeNext(ctx, serversOnNode(cache.List(), cfg.NodeID), mon)
		}
	}()
	go func() { defer obs.Recover("idle-monitor"); mon.Run(ctx, 10*time.Second) }()

	// Prune delivered/aged notifications, expired link codes, stale server
	// events and stale lag diagnoses daily so none of those tables can grow
	// without bound. Migration 0018 promises age-based pruning for the
	// outbox; server_diagnostics (0071) gets the same treatment via
	// diagnosticRetentionDays. The pass itself lives in prune.go as
	// dailyPrune so it is reachable from a test — an uncalled Prune* is
	// invisible to every store-level test, which is exactly how
	// store.PruneDiagnostics shipped with no caller. Best-effort; a failure
	// just retries next tick.
	go func() {
		defer obs.Recover("prune")
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		dailyPrune(ctx, st, log.Printf) // once at startup
		for range t.C {
			dailyPrune(ctx, st, log.Printf)
		}
	}()
	// Sweep expired device-code grants every 15 minutes so the table stays
	// bounded. TTL is enforced in SQL (expires_at), this just keeps the rows tidy.
	go func() {
		t := time.NewTicker(15 * time.Minute)
		defer t.Stop()
		for range t.C {
			if err := st.DeleteExpiredDeviceCodes(ctx); err != nil {
				log.Printf("prune device codes: %v", err)
			}
		}
	}()

	// billing meter loop. Carry the rate at u$/GB-hour (12000 for $0.012) and let
	// the meter do the single division -- converting to u$/GB-sec here would
	// truncate 3.333->3 and under-charge ~10%.
	rateMicrosPerGBHour := int64(math.Round(cfg.RatePerGBHourUSD * 1_000_000))
	// nodeDownLiveness is populated by the cluster block below when the cluster
	// transport is active. It stays nil for single-node deployments.
	// The NodeDown closure captures the variable (not its value), so the closure
	// reads the correct pointer at call time — safe because the meter goroutine
	// starts after the cluster block has potentially assigned nodeDownLiveness.
	var nodeDownLiveness *clustersvc.Liveness
	meter := billing.New(st, billStops.hibernator(router), billing.MeterConfig{
		Interval:            cfg.MeterInterval.Duration,
		RateMicrosPerGBHour: rateMicrosPerGBHour,
		LowBalanceMicros:    cfg.LowBalanceMicros,
		// NodeDown: skip debit+enforce for servers on unreachable nodes.
		// Returns false (never skip) when nodeDownLiveness is nil — zero-regression
		// for single-node deployments where the cluster transport is disabled.
		NodeDown: func(nodeID string) bool {
			if nodeDownLiveness == nil {
				return false
			}
			// The local node's servers are always reachable — the control-plane IS
			// that node; there is no remote agent to time out.
			if nodeID == cfg.NodeID {
				return false
			}
			return !nodeDownLiveness.Alive(nodeID, cluster.NodeDownTimeout)
		},
		// FreeGrantSeconds: the monthly free-tier awake-hour grant, converted to
		// the meter's seconds granularity. cfg.FreeGrantHours defaults 0->20 in
		// validateLoaded; this is NOT the free-tier kill switch (see
		// MeterConfig.FreeGrantSeconds doc) — that's dataPlane.freePoolCores=0.
		FreeGrantSeconds: int64(cfg.FreeGrantHours) * 3600,
	})
	// Owner notices from both billers (billingnotify.go): the low-balance
	// warning by runway (once per tier per run-out day) and the "stopped on zero
	// balance" notice (once per server per UTC hour) — distinct from routine
	// idle sleep, which is not money-related. The flat biller below gets the
	// same two hooks. Off the billing goroutine: a slow lookup/INSERT must not
	// serialize a sweep.
	notices := billingNotices{st: st, server: cache.GetServer, now: time.Now}
	lowBalanceHook := func(_ context.Context, n billing.LowBalanceNotice) {
		goNotice(func(ctx context.Context) { notices.lowBalance(ctx, n) })
	}
	enforceStopHook := func(_ context.Context, accountID, serverID string) {
		goNotice(func(ctx context.Context) { notices.stoppedNoBalance(ctx, accountID, serverID) })
	}
	meter.SetNotify(lowBalanceHook)
	meter.SetOnEnforceStop(enforceStopHook)
	// A biller's stop whose call returned an error can still land — an agent
	// finishes a stop the call gave up on — and then the server leaves the
	// running list, so its notice (the one above, the grant's, the spend
	// cap's) would never fire. Both billers follow such a stop up with the
	// server's state as this node records it (billing stopFollowUp): the
	// in-memory projection, which misses only a server that is gone, where a
	// DB read would read a blip as "deleted".
	billServerState := func(_ context.Context, id string) (string, bool) {
		rec, ok := cache.Get(id)
		return rec.State.DBString(), ok
	}
	meter.SetServerState(billServerState)
	// Emit the free-tier monthly-grant-exhausted notification exactly when the
	// meter hibernates a free-plan server for reaching its monthly awake-hour
	// grant (distinct from SetOnEnforceStop above, which is wallet exhaustion —
	// free-plan servers never touch the wallet, see tick's free branch).
	// Dedup'd once/account/UTC-month: the grant itself resets on calendar-month
	// boundaries (billing.monthKeyUTC), so a second exhaustion in the same
	// month would be noise, not a new event. monthKey is the value the hook
	// receives from the meter (the SAME monthKeyUTC(m.now()) already used for
	// this sweep iteration's IncrFreeAwakeAndGet call) — used directly here
	// instead of recomputed via time.Now(), so the dedup key can never
	// disagree with the counter it's reporting on (e.g. a tick that straddles
	// midnight UTC). Resolves the server's hostname once here (mirroring
	// SetNotify's low_balance closure above) so both the email and Discord
	// renderers have a real name to show without either one needing its own
	// live lookup — Discord's renderer in particular has none, it only ever
	// sees the stored Payload. Off the meter loop's goroutine for the same
	// reason as the hooks above: a slow GetServer/INSERT must not serialize
	// the billing sweep.
	meter.SetOnGrantExhausted(func(_ context.Context, accountID, serverID, monthKey string) {
		go func() {
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			srv, _ := cache.GetServer(cctx, serverID)
			if err := st.InsertNotification(cctx, store.Notification{
				AccountID: accountID,
				Kind:      "free_hours_exhausted",
				ServerID:  serverID,
				Payload:   map[string]string{"hostname": srv.Hostname, "grantHours": strconv.Itoa(cfg.FreeGrantHours)},
				DedupKey:  "free-exhausted:" + accountID + ":" + monthKey,
			}); err != nil {
				log.Printf("notify free_hours_exhausted %s: %v", accountID, err)
			}
		}()
	})
	// Monthly spend cap (spec 2026-07-07): the "reached" notice when the meter
	// stops an account's metered servers at its cap, and a warning at 80% of
	// it — both account-level, deduped per account, month and cap
	// (billingnotify.go), off the meter goroutine like the hooks above.
	meter.SetOnSpendCapReached(func(_ context.Context, accountID, serverID, monthKey string) {
		goNotice(func(ctx context.Context) { notices.spendCapReached(ctx, accountID, serverID, monthKey) })
	})
	meter.SetOnSpendCapWarning(func(_ context.Context, w billing.SpendCapWarning) {
		goNotice(func(ctx context.Context) { notices.spendCapWarning(ctx, w) })
	})
	// Dead-man-switch (ADR-0030): ping a Healthchecks check after each successful
	// sweep so a silently-stalled billing loop is detected. Inert without env.
	// Same predicate the flat biller uses (below): a frozen account gets no
	// service, so it gets no charge. The meter did not have this, so the two
	// billers answered the same honesty question differently — and since
	// freezing only hibernates best-effort, a metered server whose stop did not
	// land kept running AND kept being billed (audit 2026-08-27).
	meter.SetFrozen(func(ctx context.Context, accountID string) bool {
		frozen, _, err := st.AccountFrozen(ctx, accountID)
		if err != nil {
			log.Printf("meter: frozen check %s: %v (fail-open)", accountID, err)
			return false
		}
		return frozen
	})
	meter.SetOnTick(obs.Pinger(os.Getenv("HC_PING_METER")))
	go func() { defer obs.Recover("meter"); meter.Run(ctx) }()

	// flat-plan biller: once per UTC day debits running flat servers
	// (idempotent via webhook_events dedup) and hibernates at balance <= 0.
	// Rate carried at u$/GB-month (3_000_000 for $3) — single division inside.
	flatRateMicrosPerGBMonth := int64(math.Round(cfg.FlatRatePerGBMonthUSD * 1_000_000))
	flat := billing.NewFlatBiller(st, billStops.hibernator(router), flatRateMicrosPerGBMonth)
	// Mirror the meter's NodeDown predicate so flat-plan servers on unreachable
	// nodes are also skipped — no charge AND no enforce — for the same honesty
	// invariant (unverifiable uptime must not be billed). The closure captures
	// nodeDownLiveness by pointer so it reads the correct value at call time
	// (populated by the cluster block below when the transport is active).
	flat.SetNodeDown(func(nodeID string) bool {
		if nodeDownLiveness == nil {
			return false
		}
		if nodeID == cfg.NodeID {
			return false
		}
		return !nodeDownLiveness.Alive(nodeID, cluster.NodeDownTimeout)
	})
	// Frozen-account skip (admin-ops, slice 3): a suspended account is not
	// billed for a day it can't run (honesty) — mirrors the AccountFrozen gate
	// wired into ctlCfg above. Fail-OPEN on a store error: a missed skip-day is
	// better than silently never billing an account again.
	flat.SetFrozen(func(ctx context.Context, accountID string) bool {
		frozen, _, err := st.AccountFrozen(ctx, accountID)
		if err != nil {
			log.Printf("flat biller: frozen check %s: %v (fail-open)", accountID, err)
			return false
		}
		return frozen
	})
	// Owner notices, same hooks as the meter's above: a flat server used to be
	// stopped at $0 with no warning and no notice (review bill-02). The metered
	// rate lets the runway count the account's running metered servers too.
	flat.SetMeteredRate(rateMicrosPerGBHour)
	if cfg.LowBalanceMicros > 0 { // lowBalanceMicros: -1 switches the warning off, as for the meter
		flat.SetNotify(lowBalanceHook)
	}
	flat.SetOnEnforceStop(enforceStopHook)
	flat.SetServerState(billServerState)
	flat.SetOnTick(obs.Pinger(os.Getenv("HC_PING_FLAT")))
	go func() { defer obs.Recover("flat"); flat.Run(ctx) }()

	// Partner-discount expiry sweep (ADR-0076 §4.7): 14-day owner warning +
	// operator check-in alert, and the "ended" notice once discount_until
	// passes. Own hourly goroutine, NOT a step inside FlatBiller.Run. The
	// owner notices are idempotent through notifications.dedup_key; the
	// webhook_events claim gates only the one-shot operator alert.
	discountExpiry := billing.NewDiscountExpiry(st, func(subject, body string) { go opsNotify(subject, body) })
	go func() { defer obs.Recover("discount-expiry"); discountExpiry.Run(ctx) }()

	// per-server disk-quota sweep (ADR-0020 §3): du each running/flagged server's
	// data dir; over cap -> flag + hibernate; flagged-and-still-running -> stop
	// again; flagged-and-now-under -> clear flag. SetQuotaExceeded goes through
	// the cache (write-through) so the start/bake gate sees the flag immediately.
	// -1/<=0 maxMB disables (worker no-ops).
	// Measure AND stop through the ROUTER, on the node that runs the server —
	// see newQuotaWorker. Measuring locally recorded a fabricated 0 MB for the 17
	// of 23 prod servers on agent nodes (2026-07-26); stopping locally left an
	// over-cap agent-node server running (moss-smp, eu-4, 2026-09-13).
	// billStops: a quota stop is an enforcement stop, like a biller's — no
	// "wakes on the next join" sleep DM (see newQuotaWorker).
	qw := newQuotaWorker(cache, router, billStops, cfg)
	qw.Events = st // forensic quota.stop event on each trip (Task 3, admin forensics)
	qw.SetOnTick(obs.Pinger(os.Getenv("HC_PING_QUOTA")))
	go func() { defer obs.Recover("quota"); qw.Run(ctx) }()

	// auto top-up worker, rail 1 (email-link, 2026-07-03-auto-topup-design.md):
	// sweeps accounts whose balance crossed their threshold and fires a
	// dedup'd outbox row; mode=off (or an unrecognized mode already rejected
	// at config-load) disables the goroutine entirely.
	if cfg.AutoTopUp.Mode != "off" {
		atExec := &billing.EmailLinkExecutor{St: st}
		at := billing.NewAutoTopUp(st, atExec, time.Duration(cfg.AutoTopUp.IntervalSeconds)*time.Second)
		at.SetOnTick(obs.Pinger(os.Getenv("HC_PING_AUTOTOPUP")))
		go func() { defer obs.Recover("autotopup"); at.Run(ctx) }()
		log.Printf("auto top-up worker: mode=%s interval=%ds", cfg.AutoTopUp.Mode, cfg.AutoTopUp.IntervalSeconds)
	}

	// daily backup scheduler: snapshot every server's world, prune to retention.
	// A single server's failure logs and continues -- it must not stall the loop.
	// backups was already created above (before localNode) and is wired here with
	// the Quiescer that needs ctl to be running.
	// Quiescer: for a RUNNING server, flush + pause world saves over RCON before
	// the snapshot so /data isn't tarred mid-write (torn region files). Reuses the
	// same RCON path as the console/stats collector (provision.RconAddr + rcon.DialServer),
	// but NOT its 3s timeout -- see backupQuiesceTimeout.
	// Best-effort: not running, no addr, or RCON failure => (nil, err) so Create
	// proceeds with a live snapshot rather than skipping the backup.
	backups.SetQuiescer(func(serverID string) (func(), error) {
		rec, ok := cache.Get(serverID)
		if !ok || rec.State != lifecycle.StateRunning || rec.Addr == "" {
			return nil, fmt.Errorf("server not running")
		}
		ra, err := provision.RconAddr(rec.Addr, cfg.DataPlane.RconPortOffset)
		if err != nil {
			return nil, err
		}
		conn, err := rcon.DialServer(ra, cfg.rconCredentials(), backupQuiesceTimeout)
		if err != nil {
			return nil, err
		}
		// rec.Type is never populated here -- registry.Backend (the source of
		// rec) carries no Type field at all -- so the save-command spelling
		// must be resolved through the store-backed lookup instead.
		off, flush, on := quiesceSaveCommands(ctx, cache, serverID)
		// Pause autosave, then force a flush of pending chunks to disk.
		if _, err := conn.Exec(off); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if _, err := conn.Exec(flush); err != nil {
			// save-off succeeded; make sure we re-enable saves before bailing.
			_, _ = conn.Exec(on)
			_ = conn.Close()
			return nil, err
		}
		return func() {
			_, _ = conn.Exec(on)
			_ = conn.Close()
		}, nil
	})
	backupPing := obs.Pinger(os.Getenv("HC_PING_BACKUP"))

	// EdgeService for the local edge proxy (replaces the in-process proxy). The
	// edge resolves/wakes through these RPCs and reports sessions back to `mon`.
	// enrichBackend fills in the live addr/running/ppc/lc/favicon fields for a Backend
	// already found by hostname or by id — the enrichment step is identical
	// for both lookup paths, only how the Backend was found differs. wireSecret
	// gates ForwardingSecret onto the ResolveID (port-routed) caller only —
	// server-networks phase 1c, see networkMemberForwardingSecret's doc comment.
	icons := servericon.NewLoader()
	enrichBackend := func(b registry.Backend, wireSecret bool) edgesvc.Resolved {
		var addr string
		running := false
		ppc := false
		lc := false
		var secret []byte
		var favicon []byte
		if srv, ok := cache.GetServer(ctx, b.ID); ok {
			addr, running = srv.Addr, srv.State == "running"
			// Node decides whether the edge emits a PROXY header (toBackend &&
			// Paper-family). Delivered via Resolve so the edge config can't diverge.
			ppc = proxyHeaderWanted(cfg.DataPlane.ProxyProtocol.ToBackend, srv, cfg.DataPlane.DefaultVersion)
			lc = limboCapable(srv.Type, srv.Version)
			favicon = sleepFavicon(icons, cfg.DataPlane.DataRoot, cfg.NodeID, srv.NodeID, b.ID, running)
			if srv.NetworkID != "" {
				// Control has direct Postgres access, so it resolves the
				// proxy id itself (unlike agent.go, which is DB-less and
				// reads it off the already-synced ServerSpec). Scoped to
				// srv's OWN node (multi-region networks, Task 5): with one
				// proxy per node, using the network id alone would risk
				// handing this backend another region's forwarding.secret,
				// same class of bug specForWatch guards against on the
				// WatchServers push path (clustersvc/controlserver.go).
				proxyID, _ := cache.NetworkProxyForNode(ctx, srv.NetworkID, srv.NodeID)
				secret = networkMemberForwardingSecret(wireSecret, cfg.DataPlane.DataRoot, proxyID)
			}
		}
		return edgesvc.Resolved{
			ID: b.ID, MOTD: b.MOTD, MaxPlayers: b.MaxPlayers,
			Addr: addr, Running: running, ProxyProtoCapable: ppc,
			WakeBlocked:      wakeJoinBlocked(b.WakeOnJoin, b.State),
			LimboCapable:     lc,
			ForwardingSecret: secret,
			FaviconPNG:       favicon,
		}
	}
	edgeResolver := edgeResolverFuncs{
		resolveHost: func(host string) (edgesvc.Resolved, bool) {
			b, ok := cache.Resolve(host)
			if !ok {
				return edgesvc.Resolved{}, false
			}
			return enrichBackend(b, false), true
		},
		resolveID: func(id string) (edgesvc.Resolved, bool) {
			// cache.ResolveByID does NOT gate on PublicJoinDisabled (unlike
			// cache.Resolve) — required here: this is the port-routed lookup
			// path (server-networks phase 1b) and a private network member
			// must still resolve by id (see edgesvc.Resolver.ResolveID).
			b, ok := cache.ResolveByID(id)
			if !ok {
				return edgesvc.Resolved{}, false
			}
			return enrichBackend(b, true), true
		},
		networkPortBindings: func() []edgesvc.PortBinding {
			servers, _ := cache.ListServers(ctx)
			return networkPortBindingsForNode(servers, cfg.NodeID)
		},
	}
	edgeWaker := edgeWakerFuncs{
		ensure: func(c context.Context, id string) (string, error) {
			if b, ok := cache.ResolveByID(id); ok && wakeJoinBlocked(b.WakeOnJoin, b.State) {
				return "", lifecycle.ErrWakeOnJoinDisabled
			}
			// Forensics: record a wake only when the server was actually asleep —
			// EnsureRunning on an already-running server is a no-op, not a wake.
			// Gate on the steady pre-wake states only (hibernated, start_failed):
			// "starting"/"stopping"/"running" are transitional, and N players
			// joining concurrently while the server boots must not each record
			// their own wake.join for what is really ONE wake attempt. A retry
			// from start_failed IS a genuine new wake attempt, so it counts.
			var wasAsleep bool
			var acct string
			if srv, ok := cache.GetServer(c, id); ok {
				wasAsleep = srv.State == lifecycle.StateHibernated.DBString() || srv.State == lifecycle.StateStartFailed.DBString()
				acct = srv.AccountID
			}
			addr, err := router.EnsureRunning(c, id)
			if wasAsleep {
				kind, detail := "wake.join", ""
				if err != nil {
					kind, detail = "wake.timeout", err.Error()
					if len(detail) > 512 {
						detail = detail[:512]
					}
				}
				go func() {
					cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if rerr := st.RecordServerEvent(cctx, store.ServerEvent{ServerID: id, AccountID: acct, Kind: kind, Detail: detail}); rerr != nil {
						log.Printf("forensic event %s %s: %v", kind, id, rerr)
					}
				}()
			}
			return addr, err
		},
		wake: localIdleWake(cache.ResolveByID, cfg.NodeID, mon.Wake),
	}
	edgeSrv := grpc.NewServer()
	clusterv1pb.RegisterEdgeServiceServer(edgeSrv, edgesvc.NewServer(edgeResolver, edgeWaker, mon))
	edgeLn, err := net.Listen("tcp", cfg.EdgeListen)
	if err != nil {
		log.Fatalf("edge service listen: %v", err)
	}
	go func() { log.Fatal(edgeSrv.Serve(edgeLn)) }()
	log.Printf("control: EdgeService listening on %s", cfg.EdgeListen)

	if err := startSFTP(cfg.DataPlane.Sftp, cfg.DataPlane.DataRoot, func(id string) (bool, string, bool) {
		srv, ok := cache.GetServer(context.Background(), id)
		if !ok {
			return false, "", false
		}
		return srv.SftpEnabled, srv.SftpPasswordHash, true
	}); err != nil {
		log.Fatalf("sftp: %v", err)
	}

	// stats collector: scrape live TPS/MSPT/players from RUNNING servers over RCON.
	// Local node only: a remote-node server's RCON lives on its own box, unreachable
	// from here. Those servers report metrics via ControlService.ReportStats into
	// statsCache, and compositeMetrics routes them there — scraping them locally would
	// only dial our own loopback and fail. Mirrors the seedRunning/BakeNext node guard.
	running := func() []serverstats.ServerAddr {
		out := []serverstats.ServerAddr{}
		servers, _ := cache.ListServers(ctx)
		for _, s := range servers {
			if cfg.NodeID != "" && s.NodeID != cfg.NodeID {
				continue // remote-node servers report via ReportStats; their RCON isn't local
			}
			if s.State != "running" || s.Addr == "" {
				continue
			}
			ra, err := provision.RconAddr(s.Addr, cfg.DataPlane.RconPortOffset)
			if err != nil {
				continue
			}
			addr := serverstats.ServerAddr{
				ID: s.ID, RconAddr: ra, Hostname: s.Hostname, AlertWebhookURL: s.AlertWebhookURL,
				ContainerName: s.Container,
				CPUQuota:      cpuTiers.CPUsForRAM(s.RamMB, cfg.DataPlane.CpusPerServer),
				MemLimitMB:    float64(s.RamMB),
				Type:          s.Type,
				Version:       s.Version,
			}
			// Shared with agent.go via heapURLFor (provisioncfg.go): "" for a
			// profiled type, which never gets an exporter to poll.
			addr.HeapURL = heapURLFor(cfg, s.Type, s.Addr)
			out = append(out, addr)
		}
		return out
	}
	dial := func(addr string) (serverstats.RCONConn, error) {
		return rcon.DialServer(addr, cfg.rconCredentials(), 3*time.Second)
	}
	// staleness = 3 ticks: a sample older than that is no longer reported as live.
	collector := serverstats.New(running, dial, 60, 3*cfg.StatsInterval.Duration)
	// Publish it to ctlCfg.Contention (declared before the controller, which
	// is built long before this line).
	statsCollector.Store(collector)
	collector.SetAlerter(alerter) // Discord TPS alerts (per-server webhook; same instance as start-failure hooks)

	// Lag-diagnostics Task 10: auto-snapshot a lag diagnosis on every dip,
	// fed by a SECOND DipDetector instance — independent of alerter's own
	// private one, which only ever acts once a Discord webhook is
	// configured (dip.go's DipDetector doc comment). Wired here, not in
	// agent.go: an auto-snapshot writes to Postgres, which an agent node
	// does not have (design doc §5) — the control node is the only place
	// this belongs.
	//
	// autoDiagCfg.PerServer intentionally matches internal/api's
	// manualDiagnosticCooldown (5 min): both close design doc §5's third
	// cooldown from opposite ends (LatestDiagnosticAt is kind-agnostic, so
	// either path suppresses the other regardless of which duration fired),
	// and internal/api/diagnostics.go's own comment on that constant flags
	// this exact call site as the one that must not let the two silently
	// diverge.
	autoDiagCfg := diagnose.AutoConfig{
		PerServer: 5 * time.Minute,
		// PerNode is the load-bearing cooldown design doc §5 calls out by
		// name: when a NODE sinks, every server on it dips within the same
		// few polls, and profiling all of them at once would spend that
		// node's own CPU/RCON budget on diagnosing it right when it is
		// already struggling — the diagnostic tool must not be the thing
		// that finishes the node off.
		PerNode: 10 * time.Minute,
	}
	autoSnapshotter := diagnose.NewAutoSnapshotter(
		router.Diagnose,
		newAutoDiagnosticSaver(st, time.Now),
		st.LatestDiagnosticAt,
		// Same ResolveByID lookup Router itself was built with above
		// (router := cluster.NewRouter(...)) — the node this cooldown
		// reserves against must always be the SAME node Router.Diagnose
		// would actually route to, so this deliberately does not
		// factor out to a shared helper that could drift from the
		// inline closure Router owns.
		func(serverID string) (string, bool) {
			b, ok := cache.ResolveByID(serverID)
			if !ok {
				return "", false
			}
			return b.NodeID, true
		},
		autoDiagCfg,
		time.Now,
	)
	dipDetector := serverstats.NewDipDetector()
	collector.SetDipDetector(dipDetector, func(serverID string) {
		// Hand off to its own goroutine: OnDip's RCON census + routed RPC
		// must never hold the scrape worker slot that fed it — collector's
		// SetDipDetector doc comment is explicit that onDip is called
		// synchronously from the scrape goroutine, and up to scrapeWorkers-1
		// OTHER servers are waiting behind this one's slot in the same tick.
		go autoSnapshotter.OnDip(context.Background(), serverID)
	})
	// remoteDipDetector is dipDetector's counterpart for AGENT-NODE servers
	// (lag-diagnostics Task 10b, closing the gap Task 10's review found: the
	// running() closure above deliberately excludes remote-node servers, so
	// dipDetector above never sees them). A SEPARATE *serverstats.DipDetector
	// instance on purpose, not the same one collector uses: server-id
	// ownership between the local collector's running() set and
	// ReportStats-reported servers is exclusive (a server is on exactly one
	// node), so this is still "one detection machine per server, not two" —
	// see clustersvc.ControlServer.SetDipDetector's doc comment, and
	// ctrlSrv.SetDipDetector + the eviction loop below (only wired inside
	// the cluster-transport block, since ControlServer only exists there).
	remoteDipDetector := serverstats.NewDipDetector()
	collector.SetStatsSource(func(ctx context.Context, name string) (lifecycle.ContainerStats, error) {
		return eng.Stats(ctx, name)
	})
	if cfg.DataPlane.HeapMetrics.Enabled {
		collector.SetHeapSource(serverstats.HTTPHeapSource(1 * time.Second))
	}
	go func() { defer obs.Recover("stats"); collector.Run(ctx, cfg.StatsInterval.Duration) }()

	// Gate idle hibernation on REAL players (RCON `list`), not raw connection
	// count: a held connection with no real player must not keep a server awake
	// and drain the owner's wallet (denial-of-wallet, ADR-0033). Unknown (stale
	// sample, or `list` didn't answer) → the monitor falls back to conns.
	mon.SetPlayerSource(playerSourceFor(collector.Latest))

	// Money-critical email delivery (low_balance / server_stopped_no_balance):
	// see cmd/controlplane/notify.go for why this is a separate worker from the
	// discordbot process's Discord-DM delivery. Inert without a mailer — the
	// loop still runs (so unlinked-account rows keep getting marked delivered
	// and don't pile up) but sendEligibleEmail no-ops when d.mailer is nil.
	go func() {
		defer obs.Recover("notify-email")
		runEmailNotifier(st, notifyDeps{
			mailer:    mailer,
			walletURL: strings.TrimRight(cfg.PublicBaseURL, "/") + "/dashboard/wallet",
			earnURL:   strings.TrimRight(cfg.PublicBaseURL, "/") + "/dashboard/earn",
			balance: func(ctx context.Context, accountID string) (int64, error) {
				w, err := st.GetWallet(ctx, accountID)
				return w.BalanceMicros, err
			},
			serverName: func(ctx context.Context, serverID string) (string, bool) {
				srv, ok := cache.GetServer(ctx, serverID)
				return srv.Hostname, ok
			},
			// free_hours_exhausted's only honest CTA: the server's own settings
			// (plan switch), never the wallet — see notifyDeps.serverURL's doc.
			serverURL: func(serverID string) string {
				return strings.TrimRight(cfg.PublicBaseURL, "/") + "/dashboard/servers/" + serverID + "#plan-switch"
			},
			// Where a terms_change notice sends the reader (Terms §8).
			termsURL:   strings.TrimRight(cfg.PublicBaseURL, "/") + "/terms",
			privacyURL: strings.TrimRight(cfg.PublicBaseURL, "/") + "/privacy",
		}, 30*time.Second)
	}()

	// Capacity-buffer monitor (strategy W2/D2): alert-only, never provisions.
	// Wired outside the cfg.Fleet.Enabled block on purpose — it must keep
	// working with fleet autoscaling off (today's prod). Dormant unless
	// cfg.CapacityBuffer.Enabled (default false).
	if cfg.CapacityBuffer.Enabled {
		cb := cfg.CapacityBuffer
		alertCooldown, refusalCooldown := cb.AlertCooldown.Duration, cb.RefusalCooldown.Duration
		if alertCooldown <= 0 {
			alertCooldown = 6 * time.Hour
		}
		if refusalCooldown <= 0 {
			refusalCooldown = time.Hour
		}
		webhook := os.Getenv("ALERT_DISCORD_WEBHOOK")
		if webhook == "" {
			log.Printf("warning: capacityBuffer.enabled=true but no alert channel (ALERT_DISCORD_WEBHOOK unset) — alerts go to log only")
		}
		var stockPlans []capwatch.PlanStock
		for _, p := range cb.OVH.Plans {
			stockPlans = append(stockPlans, capwatch.PlanStock{PlanCode: p.PlanCode, Label: p.Label})
		}
		stock := capwatch.NewStockChecker("", stockPlans, cb.OVH.RegionDatacenters, nil, log.Printf)
		notify := capwatch.NewNotifier(webhook, nil, log.Printf)
		logNotify := func(subject, body string) {
			log.Printf("capwatch ALERT: %s\n%s", subject, body)
			notify(subject, body)
		}
		capMon := capwatch.New(capwatch.Deps{
			ListNodes: st.ListNodes,
			Snapshot:  router.CapacityForNode,
			// Names the server behind each refusal in the alert. A miss is a
			// normal outcome (the server may have been deleted between the
			// refusal and this poll) — capwatch prints the bare id then.
			LookupServer: func(ctx context.Context, id string) (store.Server, bool) {
				srv, err := st.GetServer(ctx, id)
				return srv, err == nil
			},
			Notify:     logNotify,
			FetchStock: stock.Fetch,
			Logf:       log.Printf,
		}, capwatch.Config{
			MinFreeCores:    cb.MinFreeCores,
			MinFreeRamMB:    cb.MinFreeRamMB,
			SustainedFor:    cb.SustainedFor.Duration,
			AlertCooldown:   alertCooldown,
			RefusalCooldown: refusalCooldown,
			// Per-node CPU-contention detector (spec 2026-09-09 §3.1.3):
			// loadConfig defaults these inside the same Enabled block that
			// validates the capacity thresholds, so they are never zero here.
			ContentionBusyFraction:  cb.Contention.BusyFraction,
			ContentionThrottlePct:   cb.Contention.ThrottlePct,
			ContentionSustainedFor:  cb.Contention.SustainedFor.Duration,
			ContentionAlertCooldown: cb.Contention.AlertCooldown.Duration,
		}, time.Now)
		go func() { defer obs.Recover("capwatch"); capMon.Run(ctx, time.Minute) }()
		log.Printf("capwatch: buffer monitor running (min %.1f cores / %d MB, sustained %s; contention: busy > %.0f%% of usable cores for %s, or throttle > %.0f%%)",
			cb.MinFreeCores, cb.MinFreeRamMB, cb.SustainedFor.Duration,
			100*cb.Contention.BusyFraction, cb.Contention.SustainedFor.Duration, cb.Contention.ThrottlePct)
	}

	// Node-rebalance loop (tasks 9-12): control-node only — needs the store
	// directly, like capacityBuffer/memWatch above (this whole function body,
	// past the agent/edge/frontproxy early-returns near the top of main, is
	// already control-node only, so there is no separate cfg.Mode check here).
	//
	// UNLIKE capacityBuffer/memWatch, this goroutine starts UNCONDITIONALLY,
	// not gated behind cfg.Rebalance.Enabled: the loop ships dormant
	// (enabled: false is the documented default — see rebalanceConfig's doc),
	// but "dormant" means it still runs Tick on schedule and logs exactly the
	// move it would have made, it just never calls Move. That is the point —
	// a week of dry-run log lines on prod the founder can compare against
	// reality before flipping enabled to true. Config.Enabled (passed through
	// below) is what actually gates the Move call, inside Tick.
	{
		rc := cfg.Rebalance
		windows := rebalance.Windows{Active: rc.ActiveWindow.Duration, Owner: rc.OwnerWindow.Duration}
		rebalanceDeps := newRebalanceDeps(st, router, mover, cpuTiers, cfg.DataPlane.CpusPerServer, windows,
			// Notify is the SAME operator alert channel capwatch/memWatch already
			// use (opsNotify, ALERT_DISCORD_WEBHOOK/ALERT_EMAIL_TO) — dispatched on
			// a goroutine like memWatch's Notify, so a slow Discord/SMTP call can
			// never stall this monitor's own ticker.
			func(subject, body string) {
				log.Printf("rebalance ALERT: %s\n%s", subject, body)
				go opsNotify(subject, body)
			},
			log.Printf,
		)
		rebalanceMon := rebalance.NewMonitor(rebalanceDeps, rebalance.Config{
			Enabled:               rc.Enabled,
			Interval:              rc.Interval.Duration,
			Windows:               windows,
			Buffer:                rc.Buffer,
			MinGain:               rc.MinGain,
			Limits:                rebalance.Limits{MaxMoveMB: rc.MaxMoveMB, ServerCooldown: rc.ServerCooldown.Duration},
			MaxMovesPerTick:       rc.MaxMovesPerTick,
			MaxMovesPerDay:        rc.MaxMovesPerDay,
			NoTargetAlertCooldown: rc.NoTargetAlertCooldown.Duration,
		}, time.Now)
		go func() { defer obs.Recover("rebalance"); rebalanceMon.Run(ctx) }()
		if rc.Enabled {
			log.Printf("rebalance: loop running ENABLED (interval %s, buffer %.0f%%, minGain %.0f%%, maxMovesPerTick %d, maxMovesPerDay %d)",
				rc.Interval.Duration, rc.Buffer*100, rc.MinGain*100, rc.MaxMovesPerTick, rc.MaxMovesPerDay)
		} else {
			log.Printf("rebalance: loop running in DRY-RUN (enabled=false) — logging would-be moves only (interval %s)", rc.Interval.Duration)
		}
	}

	// gRPC
	// Build the push-cache (remote-agent stats) unconditionally so the composite
	// Metrics can route local vs remote server reads even when the cluster
	// transport is enabled later.  If no cluster is configured the cache stays
	// empty and Latest/Series return (zero, false) for any id not on this node —
	// same honest-empty contract as the local collector for non-running servers.
	statsCache := clustersvc.NewStatsCache(60, 3*cfg.StatsInterval.Duration)
	// nodeOf resolves a server id to its assigned data-plane node id via the
	// registry cache — zero-allocation closure, no extra lock beyond the cache.
	nodeOf := func(id string) (string, bool) {
		b, ok := cache.ResolveByID(id)
		if !ok {
			return "", false
		}
		return b.NodeID, true
	}
	compositeMetrics := api.NewCompositeMetrics(collector, statsCache, nodeOf, cfg.NodeID)

	// Pre-OOM memory-headroom monitor (incident 2026-07-27): alert the operator
	// while a container is still alive but close to its cgroup limit — the JVM
	// reports nothing when the kernel OOM-kills it. Cluster-wide: reads
	// compositeMetrics (routes local + remote-agent samples alike) and
	// cache.ListForNode("") (every running server, any node). Dormant unless
	// cfg.MemWatch.Enabled (default false); a control node with no memWatch
	// block behaves exactly as before.
	if mw := cfg.MemWatch; mw.Enabled {
		memMon := memwatch.New(memwatch.Deps{
			Running: func() []memwatch.Server {
				var out []memwatch.Server
				for _, r := range cache.ListForNode("") {
					if r.State == lifecycle.StateRunning {
						out = append(out, memwatch.Server{ID: r.ID, NodeID: r.NodeID})
					}
				}
				return out
			},
			Latest: compositeMetrics.Latest,
			// Dispatched on a goroutine, matching the two crash-notifier call
			// sites (OnCrashDetected above, ctrlSrv.SetCrashNotifier below):
			// opsNotify's Discord POST + SMTP send are synchronous with no
			// dial timeout on the SMTP leg (internal/email/mailer.go). Tick
			// runs on this monitor's own single goroutine (memMon.Run below),
			// so a blocking call here would stall the ticker — if several
			// servers breach in the same tick, that is minutes of no further
			// measurement lines or alerts, i.e. the watch goes blind exactly
			// when a node-wide memory squeeze needs it awake.
			Notify: func(subject, body string) {
				log.Printf("memwatch ALERT: %s\n%s", subject, body)
				go opsNotify(subject, body)
			},
			Logf: log.Printf,
		}, memwatch.Config{
			MinHeadroomMB:      mw.MinHeadroomMB,
			MinHeadroomPercent: mw.MinHeadroomPercent,
			Sustain:            mw.Sustain.Duration,
			Cooldown:           mw.Cooldown.Duration,
			LogInterval:        mw.LogInterval.Duration,
		}, time.Now)
		go func() { defer obs.Recover("memwatch"); memMon.Run(ctx, mw.Interval.Duration) }()
		if mw.MinHeadroomPercent > 0 {
			log.Printf("memwatch: memory-headroom monitor running (min %.0f MB or %.0f%% of limit, sustained %s)",
				mw.MinHeadroomMB, mw.MinHeadroomPercent, mw.Sustain.Duration)
		} else {
			log.Printf("memwatch: memory-headroom monitor running (min %.0f MB, sustained %s)", mw.MinHeadroomMB, mw.Sustain.Duration)
		}
	}

	// Player-count sampler (public-status Phase 1b): persists periodic player
	// counts into server_player_samples, which feeds peak-players on the public
	// status page. Control-node only (needs the store). Bound to compositeMetrics
	// (not the bare local collector) and to a cluster-wide running list from the
	// store, not the node-filtered `running` closure used for local RCON scraping
	// above -- a remote-node (e.g. EU agent) server's live sample only exists in
	// statsCache, which compositeMetrics routes to by node; sampling only the
	// local-node list would silently miss every remote server's peak-players.
	sampleRunning := func() []serverstats.ServerAddr {
		servers, err := st.ListRunningServers(ctx)
		if err != nil {
			log.Printf("sampler: list running servers: %v", err)
			return nil
		}
		out := make([]serverstats.ServerAddr, 0, len(servers))
		for _, s := range servers {
			out = append(out, serverstats.ServerAddr{ID: s.ID})
		}
		return out
	}
	sampler := serverstats.NewSampler(sampleRunning, compositeMetrics, st)
	go func() { defer obs.Recover("player-sampler"); sampler.Run(ctx, 60*time.Second, 6*time.Hour, 8) }()

	// Minute-bucket aggregator (Task 6): folds each server's live sample
	// history into one-minute rows of tick health (server_tick_minutes,
	// migration 0062), feeding the 24h history chart and lagging-window
	// lookups. Control-node only (needs the store), same as sampler above —
	// and reuses the SAME two dependencies: sampleRunning (the cluster-wide
	// running list, so EU/agent-node servers are covered) and compositeMetrics
	// as the SeriesReader. compositeMetrics merges the local collector's ring
	// with the push-cache fed by agent ReportStats, so a remote-node server's
	// history lands here through the same code path as a local one — but
	// this DID require widening the cluster wire, in the Task 7 review:
	// cluster.StatsSample carried no tick_count/tick_count_live/players_live
	// until then, so every remote-node Sample arrived with TickCountLive
	// stuck at false forever and aggregateMinute could never write a
	// counter-based bucket for any server off the control node (most of the
	// fleet). See cluster.proto's StatsSample for the fields and
	// controlserver.go's ReportStats for where they land. A server with no
	// bucket for a given minute (asleep, or too few live samples — see
	// aggregateMinute) simply gets no row: the resulting gap in the chart is
	// honest, unlike a fabricated 0 TPS that would read as a stall.
	buckets := serverstats.NewBucketWriter(sampleRunning, compositeMetrics, st)
	// 30-day retention (honest-tick-metrics design §5). This is the only place
	// the number lives: migration 0062 creates the table with no retention of
	// its own — a schema cannot express one — so nothing enforces it except
	// BucketWriter's prune, which runs once at startup as well as on a 24h
	// ticker (see BucketWriter.Run for why the startup pass is required). An
	// earlier version of this line said it was "matching migration 0062's
	// comment"; there is no such comment, and pointing at one that does not
	// exist is worse than pointing at nothing, because the next reader stops
	// looking instead of checking.
	go func() { defer obs.Recover("tick-buckets"); buckets.Run(ctx, 30) }()

	// fileStore and backups were created earlier (before localNode); reuse them here.
	svc := api.NewService(cache, ctl, st, provr, compositeMetrics, st, st, st, cat, st, st,
		cfg.DataPlane.MaxServersPerAccount, cfg.DataPlane.MinFreeDiskMB, cfg.SignupCreditMicros, cfg.DataPlane.DataRoot, provision.FreeDiskMB,
		mailer, cfg.EmailVerificationRequired, cfg.PublicBaseURL, cpuTiers, cfg.DataPlane.BackupRetention, router)
	svc.SetMover(mover) // admin-only MigrateServer RPC (task 7); mover built above, right after router.SetMovingCheck.
	// SAME moveInflight instance passed to servermove.New above (mover :=
	// servermove.New(..., moveInflight)) and to router.SetMovingCheck — a
	// second *servermove.Inflight here would report a different truth to the
	// panel's Moving field than the one the move pipeline itself is using.
	svc.SetMoveWatcher(moveInflight)
	svc.SetNameStore(st) // ADR-0083: server_names — renames, holds, the expiry sweep
	svc.SetServerRenameOwnerEnabled(cfg.ServerRenameOwnerEnabled)
	// The rename latch is the SAME moveInflight: wakes, file writes, backups,
	// moves and creates refuse a latched id whichever operation holds it, and
	// the held renames were latched on it at boot (restoreRenameLatches above).
	svc.SetRenameLatch(moveInflight)
	// A pair the settler cannot settle within ~5 minutes (a conflict on its
	// node, an unreachable node) pages the operator once — the ops channel
	// everything operator-facing uses, dispatched off the settler's goroutine
	// (opsNotify's POST is synchronous).
	svc.SetRenameAlert(func(subject, body string) { go opsNotify(subject, body) })
	// Records the held renames latched at boot, so an owner's retry of the
	// same pair resumes it and the settler below settles it. Before the API
	// listener (gsrv.Serve, further down) — no request can race it.
	svc.RestoreHeldRenames(heldRenames)
	// ChangeServerRegion's cooldown stamp (ADR-0079, task 8): a direct-to-store
	// port, same convention as SetFreeReaperStore — *store.Store already
	// satisfies RegionMoveStore via MarkServerRegionChanged.
	svc.SetRegionMoveStore(st)
	svc.SetBillingRates(rateMicrosPerGBHour, flatRateMicrosPerGBMonth)
	svc.SetMaxDiscountBps(int32(cfg.MaxDiscountBps)) // partner discount ceiling (ADR-0076)
	// Detached snapshot/restore ceiling (Task 3): zero/absent keeps the
	// Service's 30-minute default.
	svc.SetBackupOpTimeout(cfg.DataPlane.BackupOpTimeout.Duration)

	// Automatic backups + orphan-archive adoption. Moved here (was
	// previously assembled before svc existed) because it now needs
	// svc.BackupOpBusy/BackupOpTryAcquire — both are opGuard accessors that
	// only exist on a constructed *api.Service.
	//
	// Due by age, not by a process-lifetime ticker (see autoBackups): a pass
	// backupFirstPassDelay after start and then every backupCheckEvery backs up
	// each server whose newest backup is about backupInterval old (at least
	// backupInterval less backupDueSlack) or that has none. The bare
	// 24h ticker this replaces restarted with every deploy and, judging by the
	// promote tag times, went up to a week without firing.
	// Before the sweep goroutine starts: svc.AutoBackupCap reads the tiers.
	svc.SetDiskQuota(cfg.diskTiers(), cfg.DataPlane.MaxServerDiskMB)
	sweepBackup := sweepBackupFunc(router, st, cfg.DataPlane.BackupRetention, svc.AutoBackupCap)
	go func() {
		defer obs.Recover("backup")
		t := time.NewTicker(backupCheckEvery)
		defer t.Stop()
		autoBackups{
			interval: cfg.DataPlane.BackupInterval.Duration,
			servers:  cache.ListServers,
			backups:  st.ListBackups, // the central rows the panel lists
			// moveInflight is the same process-wide instance every other move
			// gate reads (router.SetMovingCheck, ctlCfg.Moving, ...).
			moving: moveInflight.Moving,
			// Route through the owning node: CreateAndRecordBackup snapshots on
			// the node that actually holds the world, records the central row and
			// prunes remote files correctly. The previous local backups.Create
			// silently produced nothing for every server on an agent node — 17 of
			// 23 production servers had no automatic snapshot at all (2026-07-26).
			// The per-server guard around each snapshot, shared with the
			// scheduler path so both obey one rule (see guardedBackupFunc).
			// Before, the sweep bypassed the guard entirely.
			create: guardedBackupFunc(nil, svc.BackupOpTryAcquire, sweepBackup),
			// Orphan-archive adoption (ashsmp, 2026-08-04): a snapshot's caller
			// can go away before InsertBackup runs, leaving a complete archive on
			// a node's disk with no central-DB row — invisible to the panel and
			// never pruned. This scans every server's on-disk archives against the
			// DB and records what is missing. busy servers are skipped so a
			// half-written archive is never adopted; moving servers are skipped
			// (same moveInflight instance runBackupSweep's own moving check
			// reads) so a source-node archive Move's DeprovisionOn is about to
			// delete never gets a central row pointing at nothing (2026-08-05
			// review finding).
			adopt: func(c context.Context, ids []string) int {
				return api.AdoptOrphanBackups(c, router, st, svc.BackupOpBusy, moveInflight.Moving, time.Now(), ids)
			},
			ping: backupPing,
			// Snapshots taken before a restore or a version change live 72
			// hours outside rotation; this pass is what removes them.
			expire: func(c context.Context, now time.Time) int {
				return api.DeleteExpiredSnapshots(c, router, st, svc.BackupOpTryAcquire, moveInflight.Moving, now)
			},
		}.run(ctx, time.After(backupFirstPassDelay), t.C)
	}()
	// Partial archives a tar left when its process died mid-write (every
	// deploy recreates this container, with or without a tar in flight) on
	// this node's own disk; agents sweep theirs. See sweepStaleBackupParts.
	go func() {
		defer obs.Recover("backup-parts")
		runStaleBackupPartSweep(ctx, cfg.DataPlane.BackupRoot)
	}()

	svc.SetStartupCache(startupCache)
	svc.SetExtraPortConfig(cfg.DataPlane.ExtraPortBaseOffset, cfg.DataPlane.ExtraPortStride, cfg.DataPlane.MaxExtraPortsPerServer)
	svc.SetCustomDomainConfig(cfg.CustomDomains.MaxPerServer, cfg.CustomDomains.FailuresBeforeDemote, cfg.CustomDomains.CheckInterval.Duration)
	svc.SetExperimentalTypes(cfg.DataPlane.ExperimentalTypes) // hidden-type allowlist (PUMPKIN), task-4
	svc.SetDiscord(st)
	svc.SetApiKeys(st)
	svc.SetNetworksStore(st)                                        // server networks (ADR-0050)
	svc.SetNetworkPortRange(cfg.networkPortRange())                 // AttachServer's port allocation range (task-3, ADR-0050 phase 1b)
	svc.SetExternalBackendPortRange(cfg.externalBackendPortRange()) // SetExternalBackend's port allocation range (external-backend-port work, phase 2)
	svc.SetDeviceCodes(st)
	svc.SetDomain(cfg.Domain)
	// Region-less hostnames: per-server DNS A-records via Cloudflare (spec
	// 2026-07-15-region-less-hostnames). Empty zone/token → Noop client (no
	// record management). The primary <id>.<domain> hostname form itself is
	// gated separately, on cfg.RegionlessHostnames() (Task 11 hardening): it
	// only switches on when domain + BOTH Cloudflare creds are set, so a
	// partial config (e.g. domain set but no token) can never advertise an
	// address with no backing A-record — which would misroute a non-home-node
	// (EU/NA-2) server via the apex wildcard.
	// dnsClient itself was built earlier, above the move pipeline, which shares
	// it (see the comment there).
	svc.SetCloudDNS(dnsClient)
	svc.SetRegionlessHostnames(cfg.RegionlessHostnames())
	if cfg.RegionlessHostnames() {
		log.Printf("region-less hostnames: ENABLED (domain %s, Cloudflare zone %s)", cfg.Domain, cfg.CloudflareZoneID)
	} else {
		log.Printf("region-less hostnames: INERT (domain/cloudflareZoneId/cloudflareApiToken not all set) — legacy per-node hostnames only")
	}
	// DNS reconcile loop (region-less hostnames): backfills missing A-records for
	// existing servers and sweeps orphaned managed records. Control-mode only —
	// this code path is unreachable in agent/edge mode (both return earlier in
	// main, before svc even exists). Same shape as the reconcile/backup loops
	// above: Recover-wrapped, one pass on boot, then ticked. With the Noop client
	// (no token) ReconcileDNS is a cheap no-op, so this stays harmless in prod
	// until a real Cloudflare token is set.
	go func() {
		defer obs.Recover("dns-reconcile")
		t := time.NewTicker(15 * time.Minute)
		defer t.Stop()
		if err := svc.ReconcileDNS(ctx); err != nil {
			log.Printf("dns-reconcile (initial): %v", err)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := svc.ReconcileDNS(ctx); err != nil {
					log.Printf("dns-reconcile: %v", err)
				}
			}
		}
	}()
	// Name-hold expiry sweep (ADR-0083, task 9): hourly, releases expired
	// server_names holds in safety order — aliases dropped through the cache
	// (re-indexes, pushes spec to the node), then their DNS records, and only
	// then the hold row. Control-mode only, same shape as dns-reconcile above.
	go func() {
		defer obs.Recover("name-sweep")
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			if err := svc.SweepNameHolds(ctx); err != nil {
				log.Printf("name-sweep: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	// Held-rename settler (ADR-0083, Task 16b): every api.RenameSettleInterval,
	// each held rename no retry is running is settled on its own — committed →
	// adopted; known not committed → the node is put back; otherwise it stays
	// held and is tried again next tick. Also picks up intents a definitive
	// outcome failed to delete. The first pass waits one interval, so agents
	// restarted with this control plane have time to reconnect before their
	// servers' node steps are retried. Control-mode only.
	go func() {
		defer obs.Recover("rename-settler")
		t := time.NewTicker(api.RenameSettleInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				svc.SettleHeldRenames(ctx)
			}
		}
	}()
	// Custom-domain re-verification (spec 2026-09-08-custom-domains-design.md):
	// promotes a pending domain once the customer's DNS lands, and unbinds a
	// verified one that stopped pointing at us after domainFailuresBeforeDemote
	// consecutive non-timeout failures. Control-mode only, same as dns-reconcile
	// above. A freshly-added domain also gets its own immediate detached check
	// from AddServerDomain (domains.go) — this ticker is the backstop for
	// everything else: domains that keep failing, domains added before this
	// process last restarted, and eventual recovery of a demoted domain.
	go func() {
		defer obs.Recover("domain-reconcile")
		t := time.NewTicker(cfg.CustomDomains.CheckInterval.Duration)
		defer t.Stop()
		if err := svc.ReconcileDomains(ctx); err != nil {
			log.Printf("domain-reconcile (initial): %v", err)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := svc.ReconcileDomains(ctx); err != nil {
					log.Printf("domain-reconcile: %v", err)
				}
			}
		}
	}()
	svc.SetReferralConfig(cfg.ReferralRefereeBonusMicros, cfg.ReferralMaxPerReferrer)
	// Support widget inbox; empty env keeps SubmitSupportRequest disabled
	// (honest FailedPrecondition — the panel shows "use Discord" instead).
	svc.SetSupportEmail(os.Getenv("SUPPORT_EMAIL"))
	svc.SetReferrals(st)
	svc.SetContributions(st, api.ContributionRates{
		Post:         cfg.Contribution.PostMicros,
		Video:        cfg.Contribution.VideoMicros,
		Modpack:      cfg.Contribution.ModpackMicros,
		AccountCap:   cfg.Contribution.AccountMonthlyCapMicros,
		ProgramCap:   cfg.Contribution.ProgramMonthlyCapMicros,
		MonthlyLimit: cfg.Contribution.MonthlySubmissions,
	})
	svc.SetAutoTopUp(st)
	// GetFreeUsage grant (free-tier spec, Task 9): same seconds conversion as
	// billing.MeterConfig.FreeGrantSeconds above.
	svc.SetFreeGrantSeconds(int64(cfg.FreeGrantHours) * 3600)
	// GetSpendCap / SetSpendCap (spend-cap spec, Task 6).
	svc.SetSpendCapStore(st)
	// JoinFreeWaitlist / GetWaitlistStatus / LeaveFreeWaitlist (free-tier public
	// funnel spec, Task B3).
	svc.SetWaitlistStore(st)
	// ReapUnusedFreeServers' warn-once marker (free-tier public funnel spec,
	// Task B5).
	svc.SetFreeReaperStore(st)
	if _, p, err := net.SplitHostPort(cfg.DataPlane.Sftp.Listen); err == nil {
		if n, aerr := strconv.Atoi(p); aerr == nil {
			svc.SetSftpConfig(n)
		}
	}
	// Live Minecraft version list for the panel dropdown (replaces the hardcoded
	// web list). MOJANG_MANIFEST_URL overrides the upstream (tests/mirrors); empty
	// → the Mojang default.
	svc.SetMCVersions(mcversions.New(os.Getenv("MOJANG_MANIFEST_URL")))
	// Owner-start jar-update window (Task 4): a start/restart may open the
	// 2-minute window ONLY when LatestFresh got a same-call answer from the
	// vendor — see requestBuildUpdateIfVendorUp. This same *mcbuilds.Service
	// also serves Latest for the panel's build display (files.go
	// GetServerBuild), which is warm-cache/last-good and deliberately NOT the
	// same guarantee — LatestFresh exists precisely because that display value
	// alone would report the vendor "up" through an outage. A vendor outage (or
	// this call's own fetch failing) means no window, so the boot falls back to
	// the on-disk jar and the start still succeeds (2026-07-16: fill.papermc.io
	// down blocked a paying customer's wake twice).
	svc.SetBuildProbe(mcbuilds.New("", ""))
	// The same window re-resolves a server's Modrinth projects, so it also
	// waits for Modrinth to answer for them; otherwise they boot from disk
	// (2026-09-26: a Modrinth API outage failed every Modrinth-plugin boot).
	svc.SetModsProbe(cat)
	// ListRegions needs to know which region's capacity snapshot is THIS host's
	// own, to probe real disk numbers for it (see Service.SetLocalNodeID doc).
	svc.SetLocalNodeID(cfg.NodeID)
	// Wire the node registry so CreateServer can route to the correct region node
	// (ADR-0027 Phase A). ListNodes returns the row we just upserted, so the na-1
	// node is immediately available for region "na".
	if nodes, err := st.ListNodes(ctx); err != nil {
		log.Fatalf("list nodes: %v", err)
	} else {
		svc.SetNodeRegistry(nodes)
		log.Printf("node registry loaded: %d node(s)", len(nodes))
	}
	// Free-tier waitlist re-offer sweep (free-tier public funnel spec, Task
	// B4): for every region with a free slot open right now, notify the next
	// un-notified waitlisted account (see api.Service.SweepFreeWaitlist's
	// doc for the self-terminating first-come re-offer mechanics). Control
	// node only — this file already returned early above for
	// cfg.Mode=="agent"/"edge", and the free-tier admission gate + waitlist
	// DB both live on control, so this whole block never runs on an agent or
	// edge process. ~1h cadence: a re-offer isn't time-critical for the
	// pilot, so this mirrors the pruning loops' cadence (lines above) rather
	// than the reconcile loop's.
	go func() {
		defer obs.Recover("free-waitlist-sweep")
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for range t.C {
			svc.SweepFreeWaitlist(ctx)
		}
	}()
	// Free-tier reap sweep (free-tier public funnel spec, Task B5): a pass
	// freeReapFirstPassDelay after start, then once a day, warn (idle 27d+)
	// then reap (idle 30d+ and warned 72h+ earlier, backup-then-deprovision,
	// freeing the slot to the waitlist) abandoned HIBERNATED free servers — see
	// api.Service.ReapUnusedFreeServers's doc. Control node only, same
	// reasoning as the waitlist sweep above (this file already returned early
	// for cfg.Mode=="agent"/"edge", and the free-tier store + waitlist both
	// live on control). Daily cadence: idle is measured in whole days, so
	// there is no benefit to a tighter loop, unlike the ~1h waitlist re-offer.
	go func() {
		defer obs.Recover("free-reap-sweep")
		t := time.NewTicker(freeReapEvery)
		defer t.Stop()
		// ReapIdleServers is the free sweep, then the paid one (servers asleep
		// 60 days, Terms §5 from api.PaidReapFrom; a no-op before that day).
		runFreeReapSweep(ctx, time.After(freeReapFirstPassDelay), t.C, svc.ReapIdleServers)
	}()
	// Drop a deleted server's idle entry and clear its push-cache stats so both
	// the idle monitor map and the StatsCache stay bounded across create/delete
	// churn. statsCache.Delete is a safe no-op for local (non-remote) servers.
	svc.SetOnServerDeleted(func(id string) {
		mon.Forget(id)
		statsCache.Delete(id)
	})

	// Plugin-verdict revalidator wiring (spec 2026-08-23-plugin-install-validity,
	// Task 6). A verdict earned at add time goes stale on its own — a
	// Minecraft version change, an upstream project archived, a version
	// pulled — and nothing re-asked until this loop existed. Control node
	// only: it needs both the DB and the catalog, and agents have neither.
	// modChecker holds no mutable state (see Checker's doc), so the one
	// instance below is shared safely between the hourly sweep and the
	// on-demand SweepServer the version-change hook fires.
	modChecker := modcheck.New(st, cat, modcheck.Options{
		// OnSweepComplete fires at most once per server per run, carrying
		// every verdict change that run produced for that server (review
		// round 1, C1) — a 60-plugin server bumped to a new MC version
		// invalidates all 60 rows at once, and firing once per row would mean
		// up to 60 audit writes and up to 60 serialized Discord POSTs from one
		// button press, repeating every time the version is toggled.
		OnSweepComplete: func(serverID string, changes []modcheck.Change) {
			// Defensive (review round 2, Min-6): this goroutine's
			// obs.Recover re-panics by design (crashes and restarts the
			// whole control-plane process, not just this sweep), so an
			// empty slice here — never produced by sweepBatch today, but
			// nothing stops a future change from doing so — must not reach
			// changes[0] below.
			if len(changes) == 0 {
				return
			}
			// Audit rows: one per plugin (a ledger should stay granular),
			// inline in the sweep loop — a fast local INSERT, unlike the
			// alert below (review round 1, C2). RecordSystemAuditForAccount
			// (not RecordSystemAudit) because Change already carries
			// AccountID from the same snapshot the check used (review round
			// 2, Min-2) — a server with dozens of changed plugins would
			// otherwise cost one cache.GetServer PER PLUGIN to resolve the
			// same account every time.
			for _, row := range modVerdictAuditRows(changes) {
				svc.RecordSystemAuditForAccount(ctx, row.ServerID, row.AccountID, row.Action, row.Detail)
			}
			// The alert is the slow half: a blocking ~10s HTTP POST (no DB
			// read needed — Change already carries Hostname/AlertWebhookURL
			// from the same snapshot, review round 1, M2). Dispatched on its
			// own goroutine, mirroring the OnStartFailed/OnStartRecovered
			// precedent above in this same ControllerConfig, so a slow or
			// down Discord can never serialize the sweep loop behind it
			// (review round 1, C2).
			webhook := changes[0].AlertWebhookURL
			if webhook == "" {
				return
			}
			msg, color := modVerdictAlertText(changes)
			if msg == "" {
				return
			}
			hostname := changes[0].Hostname
			go func() {
				defer obs.Recover("mod-verdict-alert")
				alerter.Send(webhook, hostname, msg, color)
			}()
		},
		// OnBatchAbandoned fires when a blast-radius gate refuses to commit
		// an entire run (see modcheck.BatchAbandoned's doc). This is an
		// operator page, not a log line (review round 2, Min-5): opsNotify
		// is the same operator Discord rail OnCrashDetected already uses
		// below (Discord is the ONLY operator-alert channel, ADR-0058 —
		// capwatch.NewNotifier's doc) — a gate that fires on a fleet-wide
		// upstream incident and pages nobody is one an operator learns about
		// from a customer.
		OnBatchAbandoned: func(a modcheck.BatchAbandoned) {
			subject := fmt.Sprintf("modcheck: sweep abandoned (%s)", a.Reason)
			body := fmt.Sprintf("%d/%d checked rows flagged fatal across %d server(s) this run — very likely an upstream catalog defect (e.g. a 404-shaped outage caching a wrong verdict), not a real fleet-wide break. Nothing was written or alerted this run; the next sweep will re-check.",
				a.FlaggedRows, a.Checked, a.DistinctServers)
			log.Printf("modcheck ALERT: %s\n%s", subject, body)
			go opsNotify(subject, body)
		},
	})
	go func() {
		defer obs.Recover("mod-verdict-sweep")
		t := time.NewTicker(modCheckInterval(cfg.ModCheckInterval.Duration))
		defer t.Stop()
		for range t.C {
			// "checked" is verdicts FORMED this run, not necessarily written
			// (review round 2, Min-4) — a formed verdict can still no-op
			// (already matched what was stored) or fail to write.
			checked, changed := modChecker.Sweep(ctx)
			if checked > 0 {
				log.Printf("modcheck: formed %d verdict(s) this sweep, %d changed", checked, changed)
			}
		}
	}()
	// Immediate targeted revalidation: applyServerVersion clears a
	// server's verdicts on a real type/version change and fires this hook so
	// they are re-earned at once instead of sitting stale for up to an hour.
	// Fired in its own goroutine on ctx (the process-lifetime context this
	// file already uses for every other background loop, NOT the version-change
	// RPC's request context, which is gone by the time this runs) so a slow
	// catalog can never block or fail that RPC.
	svc.SetOnModVerdictsInvalidated(func(serverID string) {
		go func() {
			defer obs.Recover("mod-verdict-sweep-server")
			modChecker.SweepServer(ctx, serverID)
		}()
	})

	// Ф3 scheduled tasks: build Actions, start the worker, and wire the runner
	// into the api.Service so RunScheduleNow can execute on demand. Ordering:
	// NewService → SetScheduleStore/SetScheduleRunner → go sched.Run.
	scheduledBackup := scheduledBackupFunc(router, st, cfg.DataPlane.BackupRetention, svc.AutoBackupCap)
	schedActions := scheduler.Actions{
		// State: non-waking read from the registry cache; never triggers a wake.
		State: func(id string) (string, bool) {
			srv, ok := cache.GetServer(ctx, id)
			return srv.State, ok
		},
		Restart: func(c context.Context, id string) error {
			return router.Restart(c, id)
		},
		RunCommand: func(c context.Context, id, cmd string) error {
			_, err := router.RunCommand(c, id, cmd)
			return err
		},
		// Same guards as the nightly sweep. This path (Schedules tab and
		// RunScheduleNow) went straight to CreateAndRecordBackup with
		// neither, so a user-scheduled snapshot could tar a world mid-restore
		// or snapshot a server onto a box a move was about to deprovision
		// (audit 2026-08-27). A skip comes back as scheduler.ErrSkipped, and
		// the schedule records "skipped".
		Backup: guardedBackupFunc(moveInflight.Moving, svc.BackupOpTryAcquire, scheduledBackup),
	}
	sched := scheduler.NewWorker(st, schedActions, time.Minute, time.Now)
	svc.SetScheduleStore(st)
	svc.SetScheduleRunner(api.NewScheduleRunner(schedActions))
	// Ф4: always wire the database store so CreateDatabase/DropDatabase/
	// RotateDatabasePassword can persist and query managed-database records.
	svc.SetDatabaseStore(st)
	// Ф7: wire the audit store so recordAudit (best-effort) and ListServerAudit
	// persist/query per-server activity events.
	svc.SetAuditStore(st)
	// lag-diagnostics Task 9 shipped ListServerDiagnostics/RunServerDiagnostic
	// but never called this — both RPCs returned codes.Internal in production
	// with nobody the wiser until Task 10 (this call) closed the gap. *store.Store
	// satisfies api.DiagnosticsStore (InsertDiagnostic/ListDiagnostics/
	// LatestDiagnosticAt), same convention as every other svc.Set*Store(st) call
	// in this block.
	svc.SetDiagnosticsStore(st)
	svc.SetTickWaitStore(st, cfg.NodeID)
	// Admin forensics (Task 4): wire the server_events forensic log so
	// AdminServerTimeline can merge system events alongside audit entries.
	svc.SetForensicsStore(st)
	// Admin ops (Task 2, slice 3): wire the freeze store so the friendly
	// pre-checks in CreateServer/StartServer/RestartServer and the admin-ops
	// RPCs (later tasks) can read/write account-frozen state.
	svc.SetAdminOpsStore(st)
	// Admin analytics (Task 2, slice 4): wire the growth-dashboard aggregate
	// store so AdminAnalytics can serve revenue/charges/signups/paying/free-
	// funnel data instead of returning Internal.
	svc.SetAdminAnalyticsStore(st)
	// Admin analytics v2 (overview / activity / cohorts) reads the same DB.
	svc.SetAdminInsightsStore(st)
	// honest-tick-metrics Task 7: wire the minute-bucket tick history store
	// (server_tick_minutes, written by the buckets writer above) so
	// GetServerTickHistory can serve the panel's 24h chart instead of
	// returning Internal.
	svc.SetTickHistoryStore(st)
	go sched.Run(ctx)

	// Cluster transport (ADR-0027 Phase B): spin up ControlServer and wire remote
	// agent nodes when the cluster cert paths are configured or remote nodes exist.
	if cfg.Cluster.CACert != "" && cfg.Cluster.Cert != "" && cfg.Cluster.Key != "" && cfg.ClusterListen != "" {
		// Watch this node's own leaf too: control is on the same 90-day TTL and
		// the same absent rotation schedule as the agents.
		watchLeafExpiry(ctx, cfg.NodeID, cfg.Cluster.Cert, opsNotify)
		clusterServerCreds, cerr := cluster.ServerCreds(cfg.Cluster.CACert, cfg.Cluster.Cert, cfg.Cluster.Key)
		if cerr != nil {
			log.Fatalf("cluster server creds: %v", cerr)
		}
		gates := &controlGates{cache: cache, st: st, emailRequired: cfg.EmailVerificationRequired, freeGrantSeconds: int64(cfg.FreeGrantHours) * 3600, moving: moveInflight}
		// Real liveness registry: records time.Now() on every Heartbeat and
		// exposes Alive(nodeID, timeout) / DownNodes(timeout).
		nodeLiveness := clustersvc.NewLiveness()
		nodeDownLiveness = nodeLiveness
		// Capacity reads skip a node whose heartbeats stopped: the same
		// liveness the node-down ticker below and the meter's NodeDown use, so
		// "down" means one thing everywhere. The router never applies it to the
		// in-process node (Router.SetDownCheck).
		router.SetDownCheck(func(nodeID string) bool { return !nodeLiveness.Alive(nodeID, cluster.NodeDownTimeout) })
		// statsCache was built before api.NewService so the composite Metrics is
		// already wired to it; reuse it here for the ControlServer push receiver.
		rr := regionRouterImpl{cache: cache, st: st}
		ctrlSrv := clustersvc.NewControlServer(gates, nodeLiveness, cache, cache, statsCache, st.SetServerStartError, rr)
		// Agent-node install failures reach the panel (atm-10 on na-3, 2026-09-25).
		ctrlSrv.SetInstallErrorRecorder(st.SetServerInstallError)
		ctrlSrv.SetEventRecorder(st) // forensic state.running/state.hibernated events for remote (agent-reported) transitions (Task 3)
		// Feed agent-node servers into remoteDipDetector (declared above,
		// alongside the local dipDetector) — lag-diagnostics Task 10b. Same
		// hand-off contract as dipDetector's own wiring above:
		// ControlServer.SetDipDetector's doc comment is explicit that onDip
		// runs synchronously inside ReportStats, so a caller doing real work
		// (OnDip's RCON census + routed RPC) must hand off to its own
		// goroutine or it blocks this RPC's response, the rest of the batch,
		// and the reporting node's next ReportStats call behind it.
		ctrlSrv.SetDipDetector(remoteDipDetector, func(serverID string) {
			go autoSnapshotter.OnDip(context.Background(), serverID)
		})
		// The owner's Discord TPS alerts for agent-node servers: alerter above
		// is fed only by the local collector, whose running() skips them. Its
		// own instance, like remoteDipDetector — the collector evicts alerter
		// by the LOCAL running set every tick (ControlServer.SetAlerter's
		// doc). The lookup reads the in-memory projection, no DB round-trip
		// per sample; SetServerAlertWebhook updates it on save.
		remoteAlerter := serverstats.NewAlerter()
		ctrlSrv.SetAlerter(remoteAlerter, func(id string) (string, string, bool) {
			b, ok := cache.ResolveByID(id)
			if !ok {
				return "", "", false
			}
			return b.Hostname, b.AlertWebhookURL, true
		})
		// The owner's start-failure / recovery posts for agent-node servers:
		// the very hooks this node's own controller calls (ctlCfg above) — an
		// agent's controller has none. SetStartHooks' doc says when each
		// fires; both already hand off to their own goroutines.
		ctrlSrv.SetStartHooks(ctlCfg.OnStartFailed, ctlCfg.OnStartRecovered)
		// remoteDipDetector's (and remoteAlerter's) eviction, mirroring collector.tick()'s local
		// eviction (dip.go's Evict doc comment: a slept server must start a
		// FRESH streak on wake, not complete a stale one across the gap).
		// This cannot be driven off ReportStats' own cadence — the very
		// trigger it protects against is a server (or its whole node) going
		// quiet, so no more ReportStats calls arrive for it at all during the
		// sleep, leaving no in-band signal to evict on. It has to run on its
		// own clock, reading the centrally-updated cache instead: ReportState
		// (a separate RPC from ReportStats) lands independently of stats
		// reporting, so "hibernated" is visible here even mid-gap.
		remoteRunning := func() map[string]bool {
			out := map[string]bool{}
			if cfg.NodeID == "" {
				return out // single-node: no agent-node concept, nothing to evict here
			}
			servers, _ := cache.ListServers(ctx)
			for _, s := range servers {
				if s.NodeID == "" || s.NodeID == cfg.NodeID {
					continue // this control node's own servers: dipDetector (above) already owns their eviction
				}
				if s.State != "running" {
					continue
				}
				out[s.ID] = true
			}
			return out
		}
		go func() {
			defer obs.Recover("remote-dip-evict")
			t := time.NewTicker(cfg.StatsInterval.Duration)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					running := remoteRunning()
					remoteDipDetector.Evict(running)
					remoteAlerter.Evict(running)
				}
			}
		}()
		// Operator alert for remote-agent crashes reported over ReportState
		// (reason set — see internal/clustersvc/controlserver.go). fn "must not
		// block: it runs inline on the RPC path" (SetCrashNotifier's own doc) —
		// the calling agent uses a 5s RPC timeout, so opsNotify's synchronous
		// Discord/SMTP send is dispatched on a goroutine, never awaited here.
		ctrlSrv.SetCrashNotifier(func(serverID, nodeID, reason string) {
			subject := fmt.Sprintf("Server crashed: %s (%s)", serverID, nodeID)
			log.Printf("crash ALERT: %s\n%s", subject, reason)
			go opsNotify(subject, reason)
		}, crashAlertCooldown, time.Now)
		clusterGRPC := grpc.NewServer(
			grpc.Creds(clusterServerCreds),
			grpc.MaxRecvMsgSize(cluster.MaxMsgBytes),
			grpc.MaxSendMsgSize(cluster.MaxMsgBytes),
		)
		clusterv1pb.RegisterControlServiceServer(clusterGRPC, ctrlSrv)
		clusterLn, clerr := net.Listen("tcp", cfg.ClusterListen)
		if clerr != nil {
			log.Fatalf("cluster listen %s: %v", cfg.ClusterListen, clerr)
		}
		go func() { log.Fatal(clusterGRPC.Serve(clusterLn)) }()
		log.Printf("control: ControlService (cluster) listening on %s", cfg.ClusterListen)

		// Wire remote agent nodes into the router via the hot NodeRegistry.
		// The registry owns the dial → wire → liveness-seed → refresh sequence
		// and can add/remove nodes at runtime (F3 provisioning, F5 drain)
		// without a control-plane restart. The dial closure keeps grpc + genpb
		// here so internal/nodereg stays free of those imports.
		dial := func(n store.Node) (cluster.NodeClient, func() error, error) {
			cc, derr := cluster.ClientCreds(cfg.Cluster.CACert, cfg.Cluster.Cert, cfg.Cluster.Key, n.ID)
			if derr != nil {
				return nil, nil, derr
			}
			conn, derr := grpc.NewClient(n.Endpoint,
				grpc.WithTransportCredentials(cc),
				grpc.WithDefaultCallOptions(
					grpc.MaxCallRecvMsgSize(cluster.MaxMsgBytes),
					grpc.MaxCallSendMsgSize(cluster.MaxMsgBytes),
				),
			)
			if derr != nil {
				return nil, nil, derr
			}
			return cluster.NewRemoteNode(clusterv1pb.NewNodeServiceClient(conn)), conn.Close, nil
		}
		// nodeReg must be stored and reused by the F3/F5 fleet tasks for
		// runtime Add/Remove. Do NOT construct a second nodereg.New() — a fresh
		// instance has an empty closers map and would orphan the gRPC
		// connections opened here (their closers live only in this instance).
		nodeReg := nodereg.New(nodereg.Config{
			Router:      router,
			Store:       st,
			Refresher:   svc,
			Dial:        dial,
			SeedLive:    func(id string) { nodeLiveness.MarkAlive(id, nil, nil) },
			OnErr:       func(id string, err error) { log.Printf("cluster: wire node %s: %v (skipping)", id, err) },
			LocalNodeID: cfg.NodeID,
		})
		if rerr := nodeReg.Reconcile(ctx); rerr != nil {
			log.Printf("cluster: initial node reconcile: %v", rerr)
		} else {
			log.Printf("control: node registry reconciled")
		}

		// Node-down ticker: every heartbeat interval check each remote node's
		// liveness. A node that has not heartbeated within 3× the interval is
		// flipped to "down" in the DB and removed from the region registry so
		// CreateServer returns FailedPrecondition instead of routing to a dead
		// agent. Recovery (MarkAlive again) flips it back to "active".
		//
		// The local node (kind=="local") is always alive — the control-plane IS
		// that node — so we never mark it down.
		go func() {
			t := time.NewTicker(cluster.HeartbeatInterval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					allNodes, err := st.ListNodes(ctx)
					if err != nil {
						log.Printf("node-down ticker: ListNodes: %v", err)
						continue
					}
					changed := false
					for _, n := range allNodes {
						// The local node is always alive (we are that node).
						if n.Kind == "local" {
							continue
						}
						// Fleet-managed states are owned by the drain/provision flow — the
						// liveness ticker must not fight them back to active/down.
						switch n.State {
						case "cordoned", "draining", "terminated":
							continue
						}
						alive := nodeLiveness.Alive(n.ID, cluster.NodeDownTimeout)
						want := "active"
						if !alive {
							want = "down"
						}
						if n.State == want {
							continue // no change needed
						}
						if err := st.SetNodeState(ctx, n.ID, want); err != nil {
							log.Printf("node-down ticker: SetNodeState %s→%s: %v", n.ID, want, err)
							continue
						}
						log.Printf("node-down ticker: node %s state %s→%s", n.ID, n.State, want)
						// Page, don't just log. A node going down takes its
						// customers' servers with it and silently stops their
						// metering; until this alert existed the only trace was
						// this log line, so the first signal was a customer
						// ticket (audit 2026-08-27). opsNotify is already in
						// scope and used by the rebalance/capwatch loops below.
						subject, body := nodeStateAlert(n.ID, n.State, want, n.Region)
						go opsNotify(subject, body)
						changed = true
					}
					// Refresh the region registry so CreateServer sees the updated
					// node states immediately. Only refresh when something changed to
					// avoid unnecessary lock churn on the happy path.
					if changed {
						updated, err := st.ListNodes(ctx)
						if err != nil {
							log.Printf("node-down ticker: ListNodes for registry refresh: %v", err)
							continue
						}
						svc.SetNodeRegistry(updated)
					}
				}
			}
		}()

		// Fleet autoscaling (ADR-0041 / F3): build the Manager when enabled.
		// nodeReg and nodeLiveness are the SAME instances wired above — no second
		// nodereg.New() call. Inert when cfg.Fleet.Enabled=false (default).
		if cfg.Fleet.Enabled {
			providers := map[string]fleet.Provider{}
			if cfg.Fleet.DOToken != "" {
				providers["do"] = fleet.NewDOProvider("", cfg.Fleet.DOToken, cfg.Fleet.FleetTag)
			}
			if cfg.Fleet.VultrToken != "" {
				providers["vultr"] = fleet.NewVultrProvider("", cfg.Fleet.VultrToken, cfg.Fleet.FleetTag)
			}
			agentTmpl, terr := template.New("agentcfg").Parse(cfg.Fleet.AgentConfigYAMLTemplate)
			if terr != nil {
				log.Fatalf("fleet: parse agentConfigYamlTemplate: %v", terr)
			}
			render := func(nodeID, region, joinToken string) (string, error) {
				var acfg bytes.Buffer
				if err := agentTmpl.Execute(&acfg, map[string]string{"NodeID": nodeID, "Region": region}); err != nil {
					return "", err
				}
				return bootstrap.RenderAgentCloudInit(bootstrap.CloudInitParams{
					NodeID: nodeID, Region: region, JoinToken: joinToken,
					BootstrapURL: cfg.Fleet.BootstrapURL, ControlEndpoint: cfg.Fleet.ControlEndpoint,
					ServerName: cfg.Fleet.ServerName, ImageTag: cfg.Fleet.ImageTag,
					AgentConfigYAML: acfg.String(),
				})
			}
			regions := map[string]fleet.RegionConfig{}
			for r, rc := range cfg.Fleet.Regions {
				regions[r] = fleet.RegionConfig{
					Provider: rc.Provider, ProviderRegion: rc.ProviderRegion, Size: rc.Size, Image: rc.Image,
					CostPerHourMicros: rc.CostPerHourMicros,
					HeavyProvider:     rc.HeavyProvider, HeavyProviderRegion: rc.HeavyProviderRegion,
					HeavySize: rc.HeavySize, HeavyImage: rc.HeavyImage,
					HeavyCostPerHourMicros: rc.HeavyCostPerHourMicros,
				}
			}
			clusterPort := cfg.Fleet.ClusterPort
			if clusterPort == 0 {
				clusterPort = 9091
			}
			mgrCfg := fleet.ManagerConfig{
				FleetTag: cfg.Fleet.FleetTag, TokenTTL: cfg.Fleet.TokenTTL.Duration,
				ProvisionTimeout: cfg.Fleet.ProvisionTimeout.Duration, WireInterval: cfg.Fleet.WireInterval.Duration,
				MaxNodesPerRegion: cfg.Fleet.MaxNodesPerRegion, ClusterPort: clusterPort,
				HeavyRAMMb: cfg.Fleet.HeavyRamMb, Regions: regions,
				BudgetCapMicrosMonth: int64(cfg.Fleet.BudgetCapUsdMonth * 1_000_000),
				IdleCooldown:         cfg.Fleet.IdleCooldown.Duration,
				MinLifetime:          cfg.Fleet.MinLifetime.Duration,
			}
			idgen := func() string { return randomHex(6) }
			mgr := fleet.New(fleetStoreAdapter{Store: st, cache: cache}, providers, nodeReg, bootstrap.MintToken, render,
				func(id string) bool { return nodeLiveness.Alive(id, cluster.NodeDownTimeout) },
				mgrCfg, time.Now, idgen,
				clusterTransferer{router: router}, // real node-to-node transfer (Task 2)
				router,                            // cluster-aware Hibernator (routes by node_id)
				routerCapChecker{router: router})  // static capacity gate for pickTarget
			// The SAME latch the movers and both wake gates use. A drain hibernates,
			// copies and only then reassigns; during the copy the server is wakeable,
			// and a join would restart it on the box about to be destroyed. A second
			// Inflight instance would see half the picture and defeat the gate.
			mgr.SetMoveLatch(moveInflight)
			svc.SetFleetManager(mgr)
			// Periodic reconcile-reap of orphaned cloud instances.
			reap := cfg.Fleet.ReapInterval.Duration
			if reap > 0 {
				go func() {
					t := time.NewTicker(reap)
					defer t.Stop()
					for {
						select {
						case <-ctx.Done():
							return
						case <-t.C:
							if err := mgr.ReconcileReap(ctx); err != nil {
								log.Printf("fleet reconcile-reap: %v", err)
							}
						}
					}
				}()
			}
			// Reactive autoscaler: scale-up on capacity pressure, scale-down idle burst.
			as := fleet.NewAutoscaler(fleet.AutoscalerDeps{
				Provision: mgr.Provision,
				Drain:     mgr.Drain,
				ListNodes: st.ListNodes,
				RunningOnNode: func(nodeID string) int {
					c, _ := cache.RunningAllocationForNode(nodeID)
					return c
				},
				Logf: log.Printf,
			}, fleet.AutoscalerConfig{
				IdleCooldown: cfg.Fleet.IdleCooldown.Duration,
				MinLifetime:  cfg.Fleet.MinLifetime.Duration,
				Demand:       fleet.Demand{RAMMb: 4096},
			}, time.Now)
			if cfg.Fleet.AutoProvision {
				svc.SetPressureSignal(as.NotifyPressure)
			} else {
				log.Printf("fleet: reactive auto-provision dormant (fleet.autoProvision=false); manual AdminProvisionNode + idle drain remain active")
			}
			router.SetDrainingCheck(func(nodeID string) bool {
				n, err := st.GetNode(context.Background(), nodeID)
				if err != nil {
					return false
				}
				return n.State == "cordoned" || n.State == "draining" || n.State == "terminated"
			})
			sweep := cfg.Fleet.IdleCooldown.Duration
			if sweep <= 0 {
				sweep = time.Minute
			}
			go as.Run(ctx, sweep)
			log.Printf("fleet: manager enabled (%d providers, %d regions)", len(providers), len(regions))
		}
	} else if cfg.Fleet.Enabled {
		log.Printf("warning: fleet.enabled=true but cluster transport is not configured (need clusterListen + cluster.{caCert,cert,key}) — the fleet manager will NOT start")
	}

	// Token-gated node bootstrap endpoint (ADR-0041 / F2b). Disabled when
	// bootstrap.listen is empty. Plain HTTP — front by Caddy TLS in prod. The
	// box has no cert yet, so this cannot be mTLS; the single-use token + CSR
	// are the auth, and the node's private key never leaves the box.
	if cfg.Bootstrap.Listen != "" {
		signer, serr := nodeca.LoadSigner(cfg.Bootstrap.IntermediateCert, cfg.Bootstrap.IntermediateKey, cfg.Bootstrap.RootCert)
		if serr != nil {
			log.Fatalf("bootstrap: load signer: %v", serr)
		}
		leafTTL := cfg.Bootstrap.LeafTTL.Duration
		if leafTTL <= 0 {
			leafTTL = 90 * 24 * time.Hour
		}
		bh := bootstrap.NewHandler(st, signer, cfg.Bootstrap.ControlEndpoint, cfg.Bootstrap.ServerName, leafTTL)
		bln, berr := net.Listen("tcp", cfg.Bootstrap.Listen)
		if berr != nil {
			log.Fatalf("bootstrap listen %s: %v", cfg.Bootstrap.Listen, berr)
		}
		bmux := http.NewServeMux()
		bmux.Handle("/bootstrap", bh)
		go func() { log.Fatal(http.Serve(bln, bmux)) }()
		log.Printf("control: bootstrap endpoint listening on %s", cfg.Bootstrap.Listen)
	}

	keyResolver := func(ctx context.Context, secret string) (string, []string, bool) {
		auth, ok, err := st.ResolveApiKey(ctx, secret)
		if err != nil || !ok {
			return "", nil, false
		}
		return auth.AccountID, auth.Scopes, true
	}
	appResolver := func(ctx context.Context, secret string) (string, string, []string, bool, error) {
		a, ok, err := st.ResolveAppToken(ctx, secret)
		if err != nil {
			return "", "", nil, false, err
		}
		if !ok {
			return "", "", nil, false, nil
		}
		return a.UserID, a.ClientID, a.Scopes, true, nil
	}
	// NOTE: raw HTTP handlers (apiKeyOK / backup-download / world-import / mods-upload)
	// remain service-key-only — per-account ttk_ keys for those endpoints are out of Stage-0 scope.
	// StreamInterceptor is required here even though every other RPC on this
	// server is unary: gRPC does NOT run a UnaryServerInterceptor for
	// streaming RPCs, so StreamServerLogs (the first streaming RPC on this
	// server — Discord chat-bridge log follower) would otherwise be served
	// completely unauthenticated. See api.APIKeyStreamInterceptor.
	gsrv := grpc.NewServer(
		grpc.UnaryInterceptor(api.APIKeyInterceptor(apiKey, keyResolver)),
		grpc.StreamInterceptor(api.APIKeyStreamInterceptor(apiKey, keyResolver)),
	)
	pb.RegisterControlPlaneServer(gsrv, svc)
	gln, err := net.Listen("tcp", cfg.GRPCListen)
	if err != nil {
		log.Fatalf("grpc listen: %v", err)
	}
	go func() { log.Fatal(gsrv.Serve(gln)) }()

	// REST gateway -> gRPC
	// Forward x-api-key HTTP header as gRPC metadata so the auth interceptor sees it.
	mux := runtime.NewServeMux(
		runtime.WithIncomingHeaderMatcher(func(key string) (string, bool) {
			// grpc-gateway canonicalizes header keys, so the api key arrives as "X-Api-Key".
			if key == "X-Api-Key" {
				return "x-api-key", true
			}
			// The panel/bot asserts its account via X-Account-Id; forward it so
			// handlers can verify ownership (defense-in-depth over the trusted gateway).
			if key == "X-Account-Id" {
				return "x-account-id", true
			}
			if key == "X-User-Id" {
				return "x-user-id", true
			}
			// X-Actor-Kind has NO explicit entry here, deliberately: this is
			// the trusted-gateway header a service-key holder uses to declare
			// "I act for the whole account" (ttk_ key, Discord bot — see
			// actorKindAccount in internal/api/caller.go), and it grants an
			// unconditional pass at ANY minRole in requireMemberOf. An explicit
			// entry would let ANY browser-supplied X-Actor-Kind header reach the
			// gate over REST; omitting it means the value only arrives via
			// DefaultHeaderMatcher's fallback below, which requires the raw gRPC
			// metadata prefix. A curl against the REST API (the documented
			// support workflow: service key + a customer's x-account-id) must
			// spell it `-H 'Grpc-Metadata-X-Actor-Kind: account'` — plain
			// `-H 'x-actor-kind: account'` is silently dropped and looks like an
			// identical 403 to someone who doesn't know this.
			return runtime.DefaultHeaderMatcher(key)
		}),
	)
	if err := pb.RegisterControlPlaneHandlerFromEndpoint(ctx, mux, cfg.GRPCListen,
		[]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}); err != nil {
		log.Fatalf("gateway: %v", err)
	}
	// Public API surface (ADR-0029, Stage 1a): ttk_-only gRPC + a gateway that mounts
	// ONLY the RPC routes (no raw file handlers). Config-gated; loopback; Caddy fronts it.
	if cfg.PublicApi.GRPCListen != "" {
		limiter := api.NewRateLimiter(cfg.PublicApi.RateLimitPerMin)
		go func() {
			t := time.NewTicker(10 * time.Minute)
			defer t.Stop()
			for range t.C {
				limiter.Evict(30 * time.Minute)
			}
		}()
		pubGrpc := grpc.NewServer(
			grpc.UnaryInterceptor(api.PublicAPIKeyInterceptor(keyResolver, appResolver, limiter)),
			grpc.StreamInterceptor(api.DenyStreams()),
		)
		pb.RegisterControlPlaneServer(pubGrpc, svc)
		pgln, err := net.Listen("tcp", cfg.PublicApi.GRPCListen)
		if err != nil {
			log.Fatalf("public grpc listen: %v", err)
		}
		go func() { log.Fatal(pubGrpc.Serve(pgln)) }()

		pubMux := runtime.NewServeMux(
			runtime.WithIncomingHeaderMatcher(func(key string) (string, bool) {
				if key == "X-Api-Key" {
					return "x-api-key", true
				}
				// Authorization needs no entry here: grpc-gateway v2 forwards it as
				// "authorization" itself (runtime/context.go), unlike X-Api-Key which
				// is a custom header outside its default allowlist.
				//
				// A raw `Grpc-Metadata-X-Account-Id` / `-X-User-Id` header IS forwarded
				// by DefaultHeaderMatcher below (that prefix always passes through) —
				// this gateway does not block them. The safety guarantee is downstream,
				// in the interceptor: applyKeyAuth/applyAppTokenAuth overwrite
				// x-account-id/x-user-id/x-actor-kind from the resolved credential
				// before the RPC handler ever sees them, so a caller-supplied value
				// here is clobbered, not trusted.
				return runtime.DefaultHeaderMatcher(key)
			}),
		)
		if err := pb.RegisterControlPlaneHandlerFromEndpoint(ctx, pubMux, cfg.PublicApi.GRPCListen,
			[]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}); err != nil {
			log.Fatalf("public gateway: %v", err)
		}

		// Wire SSE config from publicApi block and build the SSE log-stream handler.
		// SSE lives outside the grpc-gateway because it is a long-lived HTTP stream
		// (no proto encoding, no unary interceptor).
		svc.SetSSEConfig(
			cfg.PublicApi.MaxConcurrentLogStreams,
			cfg.PublicApi.MaxStreamDuration.Duration,
			0, // poll interval: use built-in default (1s)
		)
		sseHandler := svc.SSELogHandler(keyResolver, limiter)

		// parentMux adds the SSE route on top of the grpc-gateway mux. Requests for
		// GET /v1/servers/{id}/logs/stream are handled by the SSE handler; all other
		// paths fall through to pubMux (grpc-gateway REST routes).
		parentMux := http.NewServeMux()
		parentMux.HandleFunc("GET /v1/servers/{id}/logs/stream", sseHandler)

		// Unauthenticated onboarding endpoints (ADR-0034): raw handlers on parentMux,
		// outside the ttk_ key interceptor, each with its own per-IP rate limit.
		signupLim := api.NewWindowLimiter(5, time.Hour)      // 5 signups / IP / hour
		loginLim := api.NewWindowLimiter(10, 10*time.Minute) // 10 logins / IP / 10 min
		go func() {
			t := time.NewTicker(15 * time.Minute)
			defer t.Stop()
			for range t.C {
				signupLim.Sweep()
				loginLim.Sweep()
			}
		}()
		hops := cfg.PublicApi.TrustedProxyHops
		parentMux.HandleFunc("POST /v1/public/signup", svc.PublicSignupHandler(signupLim, hops))
		parentMux.HandleFunc("POST /v1/public/login", svc.PublicLoginHandler(loginLim, hops))

		// Device-flow handlers (ADR-0034): unauthenticated, per-IP/per-code rate-limited.
		// verifyBase points at the panel's CLI-auth page; PublicBaseURL is the panel origin
		// (also used by the email mailer), so no new config field is required.
		deviceStartLim := api.NewWindowLimiter(20, time.Hour) // 20 device-starts / IP / hour
		devicePollLim := api.NewWindowLimiter(300, time.Hour) // 300 polls / device_code / hour (comfortably above the CLI's ~150)
		go func() {
			t := time.NewTicker(15 * time.Minute)
			defer t.Stop()
			for range t.C {
				deviceStartLim.Sweep()
				devicePollLim.Sweep()
			}
		}()
		verifyBase := strings.TrimRight(cfg.PublicBaseURL, "/") + "/dashboard/cli-auth"
		verifyShort := strings.TrimRight(cfg.PublicBaseURL, "/") + "/device"
		parentMux.HandleFunc("POST /v1/public/device/start", svc.DeviceStartHandler(deviceStartLim, hops, verifyBase, verifyShort))
		parentMux.HandleFunc("POST /v1/public/device/poll", svc.DevicePollHandler(devicePollLim, hops))

		// TickWait report uploads/deletes (ADR-0105): unauthenticated, rate-limited
		// per IP and in total (the total caps what a botnet or a drive-by page could
		// write; the table also has a size ceiling in the handler).
		tickwaitAllLim := api.NewWindowLimiter(300, time.Hour) // 300 shares / hour, everyone together
		tickwaitUpLim := api.NewWindowLimiter(20, time.Hour)   // 20 shares / IP / hour
		tickwaitDelLim := api.NewWindowLimiter(60, time.Hour)  // 60 deletes / IP / hour
		go func() {
			t := time.NewTicker(15 * time.Minute)
			defer t.Stop()
			for range t.C {
				tickwaitAllLim.Sweep()
				tickwaitUpLim.Sweep()
				tickwaitDelLim.Sweep()
			}
		}()
		parentMux.HandleFunc("POST /v1/public/tickwait/reports", svc.TickWaitUploadHandler(tickwaitAllLim, tickwaitUpLim, hops))
		parentMux.HandleFunc("DELETE /v1/public/tickwait/reports/{id}", svc.TickWaitDeleteHandler(tickwaitDelLim, hops))

		parentMux.Handle("/", pubMux)

		go func() {
			log.Printf("public API listening on %s (grpc %s, rate %d/min, sse cap %d)",
				cfg.PublicApi.HTTPListen, cfg.PublicApi.GRPCListen,
				cfg.PublicApi.RateLimitPerMin, cfg.PublicApi.MaxConcurrentLogStreams)
			// Explicit http.Server with connection timeouts to mitigate Slowloris
			// and idle-connection exhaustion. WriteTimeout is intentionally omitted:
			// the SSE log-stream is long-lived and a WriteTimeout would kill it.
			pubSrv := &http.Server{
				Addr:              cfg.PublicApi.HTTPListen,
				Handler:           parentMux,
				ReadHeaderTimeout: 10 * time.Second,
				IdleTimeout:       120 * time.Second,
			}
			log.Fatal(pubSrv.ListenAndServe())
		}()
	}

	root := http.NewServeMux()
	// Unauthenticated by design: the deploy job curls this over loopback right
	// after `compose up` and has no API key at that point. It answers verdicts
	// only, never error detail — see healthzHandler.
	root.HandleFunc("GET /healthz", healthzHandler(healthzTimeout, []healthProbe{
		{name: "db", fn: st.Ping},
		{name: "docker", fn: eng.Ping},
	}))
	if secret := os.Getenv("PADDLE_WEBHOOK_SECRET"); secret != "" {
		ph := payments.NewHandler(secret, st)
		ph.SetReferralConfig(cfg.ReferralRefererRewardMicros, cfg.ReferralMinTopUpMicros, cfg.ReferralMaxPerReferrer)
		root.Handle("/webhooks/paddle", ph)
		log.Printf("paddle webhook mounted at /webhooks/paddle")
	} else {
		log.Printf("PADDLE_WEBHOOK_SECRET unset -- paddle webhook disabled")
	}
	if apiKey := os.Getenv("PADDLE_API_KEY"); apiKey != "" {
		base := os.Getenv("PADDLE_API_BASE")
		if base == "" {
			base = "https://api.paddle.com"
		}
		if productID := os.Getenv("PADDLE_PRODUCT_ID"); productID != "" {
			svc.SetCheckout(payments.NewCheckout(apiKey, base, productID, &http.Client{Timeout: 15 * time.Second}))
			log.Printf("paddle checkout enabled (custom top-up $%d-$%d)", payments.MinTopUpUSD, payments.MaxTopUpUSD)
		} else {
			log.Printf("PADDLE_PRODUCT_ID unset -- checkout top-up disabled (panel AND CLI)")
		}
	} else {
		log.Printf("PADDLE_API_KEY unset -- checkout top-up disabled (panel AND CLI)")
	}
	// Backup download: stream the tar.gz directly (the gateway can't return raw bytes).
	// service-auth via x-api-key; the panel proxies this with its own ownership check.
	// b.ServerID == id guards against fetching a backup under the wrong server path.
	root.HandleFunc("GET /v1/servers/{id}/backups/{backupId}/download", func(w http.ResponseWriter, req *http.Request) {
		if !apiKeyOK(req.Header.Get("x-api-key"), apiKey) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		b, err := st.GetBackup(req.Context(), req.PathValue("backupId"))
		if err != nil || b.ServerID != req.PathValue("id") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", "attachment; filename="+b.ID+".tar.gz")
		cw := &countingResponseWriter{ResponseWriter: w}
		if err := router.DownloadBackup(req.Context(), req.PathValue("id"), b.ID, cw); err != nil {
			if cw.wrote {
				// Bytes are already on the wire — we cannot send an HTTP error
				// status. Panic with ErrAbortHandler so net/http aborts the
				// connection immediately; the client sees a broken/truncated
				// transfer rather than a silent clean-200 partial download.
				panic(http.ErrAbortHandler)
			}
			grpcSt, _ := status.FromError(err)
			if grpcSt.Code() == codes.Unavailable {
				// Agent unreachable — no bytes written yet, safe to send 503.
				http.Error(w, "node unavailable", http.StatusServiceUnavailable)
			} else {
				// Unknown error before streaming started — 500.
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}
	})
	if cfg.Assistant.Enabled {
		var _ assistant.ServerAPI = svc // compile-time: *api.Service carries every tool method
		anthropicKey := os.Getenv("ANTHROPIC_API_KEY")
		if anthropicKey == "" {
			log.Printf("assistant: enabled in config but ANTHROPIC_API_KEY is unset — assistant disabled")
		} else {
			ac := cfg.Assistant
			beta := map[string]bool{}
			for _, a := range ac.BetaAccounts {
				beta[a] = true
			}
			repo := assistant.NewStoreAdapter(st)
			registry := assistant.NewRegistry(svc, assistant.ReadTools()...)
			prov := assistant.NewAnthropic(anthropicKey, "", ac.Model, ac.Effort, ac.MaxTokens)
			var _ assistant.WriteAPI = svc // compile-time: *api.Service carries every write-tool method
			actions := assistant.NewActionStore(st)
			var writes *assistant.Writes
			system := assistant.SystemPrompt
			if ac.Writes {
				writes = assistant.NewWrites(svc, actions, assistant.WriteToolset()...)
				system = assistant.SystemPromptWrites
			}
			// nil when SMTP is unset: a support reply is then saved, not emailed.
			supportMail, _ := mailer.(assistant.SupportMailer)
			ah := assistant.NewHandler(assistant.Deps{
				APIKey: apiKey, API: svc, Members: st, Threads: repo, Budget: ac.Budget, Beta: beta, AllAccounts: ac.AllAccounts,
				TurnTimeout: ac.TurnTimeout.Duration, Support: svc, Users: st, Admins: st,
				Writes: writes, Actions: actions,
				SupportMail: supportMail, SupportEmail: os.Getenv("SUPPORT_EMAIL"), PanelURL: cfg.PublicBaseURL,
				NewLoop: func() *assistant.Loop {
					return &assistant.Loop{Provider: prov, Tools: registry, Store: repo, Prices: ac.Prices,
						System: system, MaxToolCalls: ac.MaxToolCalls, Writes: writes, MaxWrites: ac.maxWrites(), Journal: actions,
						PlatformCapMicros: ac.PlatformMonthCapMicros, PlatformSpend: assistant.NewPlatformSpend(st)}
				},
			})
			ah.Register(root)
			go func() { // retention janitor: threads idle past retentionDays
				t := time.NewTicker(6 * time.Hour)
				defer t.Stop()
				for {
					n, err := st.DeleteAssistantThreadsIdleSince(ctx, time.Now().Add(-time.Duration(ac.RetentionDays)*24*time.Hour))
					if err != nil {
						log.Printf("assistant janitor: %v", err)
					} else if n > 0 {
						log.Printf("assistant janitor: removed %d idle threads", n)
					}
					if n, err := st.SettleStuckAssistantActions(ctx); err != nil {
						log.Printf("assistant janitor: settle stuck actions: %v", err)
					} else if n > 0 {
						log.Printf("assistant janitor: %d interrupted action(s) marked for a look", n)
					}
					if n, err := st.ExpireAssistantActions(ctx); err != nil {
						log.Printf("assistant janitor: expire actions: %v", err)
					} else if n > 0 {
						log.Printf("assistant janitor: %d approval cards expired", n)
					}
					select {
					case <-ctx.Done():
						return
					case <-t.C:
					}
				}
			}()
			if ac.AllAccounts {
				log.Printf("assistant: enabled for all accounts, platform cap %d µ$/month, model %s, writes %v", ac.PlatformMonthCapMicros, ac.Model, ac.Writes)
			} else {
				log.Printf("assistant: enabled for %d beta accounts, model %s, writes %v", len(beta), ac.Model, ac.Writes)
			}
		}
	}
	// World import (worldImportHandler): importLimiter bounds concurrent
	// imports — at most one in flight per account plus a global backstop.
	importLimiter := provision.NewImportLimiter(4)
	// Separate limiter for jar uploads: same per-account=1 + global backstop
	// shape as world-import, so one tenant can't fan out many 100 MB spools.
	modUploadLimiter := provision.NewImportLimiter(8)
	root.HandleFunc("POST /v1/servers/{id}/world-import", worldImportHandler(worldImportDeps{
		apiKey:    apiKey,
		server:    cache.GetServer,
		limiter:   importLimiter,
		tryOp:     svc.BackupOpTryAcquire,
		preflight: svc.WorldImportPreflight,
		stage:     router.StageWorldImport,
		discard:   router.DiscardWorldImport,
		commit:    svc.CommitWorldImport,
	}))
	// Custom jar upload: raw .jar body (≤100 MB), outside the gateway (raw bytes).
	// service-auth via x-api-key; the panel proxies with its own owner-only check.
	// The jar lands on the persistent volume in plugins/ or mods/ (by server type)
	// and is recorded in server_mods as source="upload" so it lists/removes like a
	// catalog mod but is NOT itzg-managed (BuildEnv skips it). The zip magic is
	// sniffed before streaming to reject non-jars early; the full byte stream
	// (magic + rest) is delegated to router.UploadMod so local and remote nodes
	// both get complete data.
	root.HandleFunc("POST /v1/servers/{id}/mods/upload", func(w http.ResponseWriter, req *http.Request) {
		if !apiKeyOK(req.Header.Get("x-api-key"), apiKey) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := req.PathValue("id")
		srv, ok := cache.GetServer(req.Context(), id)
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if srv.ModpackPlatform != "" {
			http.Error(w, "custom uploads aren't supported on modpack servers yet", http.StatusBadRequest)
			return
		}
		dir, ok := provision.ModUploadDir(srv.Type)
		if !ok {
			http.Error(w, "this server type can't load plugins or mods", http.StatusBadRequest)
			return
		}
		name, err := provision.SanitizeJarName(req.URL.Query().Get("filename"))
		if err != nil {
			http.Error(w, "filename must be a single .jar name", http.StatusBadRequest)
			return
		}
		if ok, reason := modUploadLimiter.Acquire(srv.AccountID); !ok {
			if reason == "account" {
				http.Error(w, "an upload is already running for your account", http.StatusServiceUnavailable)
			} else {
				http.Error(w, "too many concurrent uploads, try again shortly", http.StatusServiceUnavailable)
			}
			return
		}
		defer modUploadLimiter.Release(srv.AccountID)

		req.Body = http.MaxBytesReader(w, req.Body, modUploadCap)
		// Sniff the first 4 bytes from the request body to validate the zip/jar
		// magic (PK\x03\x04) before streaming. The consumed bytes are re-prepended
		// via io.MultiReader so the router receives the full, intact stream.
		var magic [4]byte
		n, err := io.ReadFull(req.Body, magic[:])
		if n < 4 || magic[0] != 'P' || magic[1] != 'K' || magic[2] != 0x03 || magic[3] != 0x04 {
			http.Error(w, "not a .jar file (expected a zip/jar archive)", http.StatusBadRequest)
			return
		}
		if err != nil && err != io.ErrUnexpectedEOF {
			http.Error(w, "upload read error", http.StatusBadRequest)
			return
		}
		rel := dir + "/" + name
		// Re-prepend the consumed magic bytes so the router sees a complete stream.
		fullReader := io.MultiReader(bytes.NewReader(magic[:]), req.Body)
		expectedSize := parseUploadSize(req.Header)
		if err := router.UploadMod(req.Context(), id, rel, fullReader, modUploadCap, expectedSize); err != nil {
			code, msg := uploadErrorResponse(err, modUploadCap)
			log.Printf("mod upload %s %s: http %d: %v", id, rel, code, err)
			http.Error(w, msg, code)
			return
		}
		if err := st.UpsertServerMod(req.Context(), store.ServerMod{
			ServerID: id, Source: "upload", ProjectID: rel, Name: name,
		}); err != nil {
			log.Printf("mod upload %s %s: upsert: %v", id, rel, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	// Generic file upload: raw file body (≤fileUploadCap), outside the gateway
	// (raw bytes). The cap is passed to the router, so the owning node enforces
	// the same number whether it is this process or a remote agent.
	// service-auth via x-api-key; the panel proxies with its own owner-or-admin
	// check. Unlike mods/upload this accepts ANY file type (datapacks, configs,
	// schematics, resource-packs) into the browser's CURRENT folder, writes nothing
	// to server_mods, and has no modpack guard. router.UploadMod is the generic
	// stream-to-path primitive (local WriteStream / remote gRPC) so multi-region
	// routing by node_id comes free. No state gate: writing /data while running is
	// allowed, same as the text editor's WriteFile.
	fileUploadLimiter := provision.NewImportLimiter(8)
	root.HandleFunc("POST /v1/servers/{id}/files/upload", func(w http.ResponseWriter, req *http.Request) {
		if !apiKeyOK(req.Header.Get("x-api-key"), apiKey) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := req.PathValue("id")
		srv, ok := cache.GetServer(req.Context(), id)
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		name, err := provision.SanitizeUploadName(req.URL.Query().Get("filename"))
		if err != nil {
			http.Error(w, "filename must be a single safe name", http.StatusBadRequest)
			return
		}
		// path is the browser's current folder (may be empty = data root). The
		// node's jail (cleanRel) authoritatively rejects traversal/absolute paths.
		rel := name
		if dir := req.URL.Query().Get("path"); dir != "" {
			rel = dir + "/" + name
		}
		if ok, reason := fileUploadLimiter.Acquire(srv.AccountID); !ok {
			if reason == "account" {
				http.Error(w, "an upload is already running for your account", http.StatusServiceUnavailable)
			} else {
				http.Error(w, "too many concurrent uploads, try again shortly", http.StatusServiceUnavailable)
			}
			return
		}
		defer fileUploadLimiter.Release(srv.AccountID)

		req.Body = http.MaxBytesReader(w, req.Body, fileUploadCap)
		expectedSize := parseUploadSize(req.Header)
		if err := router.UploadMod(req.Context(), id, rel, req.Body, fileUploadCap, expectedSize); err != nil {
			code, msg := uploadErrorResponse(err, fileUploadCap)
			log.Printf("file upload %s %s: http %d: %v", id, rel, code, err)
			http.Error(w, msg, code)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	// Server icon upload: replaces server-icon.png (the 64×64 PNG Minecraft shows
	// in the multiplayer list). service-auth via x-api-key; the panel proxies with
	// its own ownership check. No state gate — the file is just written to the
	// persistent data volume; itzg picks it up on the next container start,
	// matching the same semantics as any other file written via WriteFile.
	//
	// The 1 MB body cap below only bounds the request; a validated 64×64 PNG
	// can still be larger than servericon.MaxBytes (20 KiB), the separate cap
	// internal/servericon.Loader.Load enforces when the sleep ping reads this
	// same file back off disk. Without the check just after Validate, such a
	// file uploads "fine" here and then silently vanishes from a sleeping
	// server's list entry — so this handler rejects it with the same number.
	root.HandleFunc("POST /v1/servers/{id}/server-icon", func(w http.ResponseWriter, req *http.Request) {
		if !apiKeyOK(req.Header.Get("x-api-key"), apiKey) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := req.PathValue("id")
		if _, ok := cache.GetServer(req.Context(), id); !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		req.Body = http.MaxBytesReader(w, req.Body, 1<<20) // 1 MB cap
		b, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, "read error or upload too large (max 1 MB)", http.StatusBadRequest)
			return
		}
		if err := servericon.Validate(b); err != nil {
			http.Error(w, "icon must be a 64x64 PNG: "+err.Error(), http.StatusBadRequest)
			return
		}
		if len(b) > servericon.MaxBytes {
			http.Error(w, iconSizeError(len(b)), http.StatusBadRequest)
			return
		}
		if err := router.WriteFile(req.Context(), id, servericon.FileName, b); err != nil {
			grpcSt, _ := status.FromError(err)
			if grpcSt.Code() == codes.Unavailable {
				http.Error(w, "node unavailable", http.StatusServiceUnavailable)
			} else {
				log.Printf("server-icon upload %s: %v", id, err)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	// File download: stream a regular file from the server's data dir. service-auth
	// via x-api-key; the panel proxies this with its own account-ownership check.
	root.HandleFunc("GET /v1/servers/{id}/files/download", func(w http.ResponseWriter, req *http.Request) {
		if !apiKeyOK(req.Header.Get("x-api-key"), apiKey) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := req.PathValue("id")
		if _, ok := cache.GetServer(req.Context(), id); !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		rel := req.URL.Query().Get("path")
		// Download filename = the base name, with CR/LF stripped to prevent header
		// injection. The node jail authoritatively rejects traversal/absolute paths.
		name := path.Base(rel)
		name = strings.NewReplacer("\r", "", "\n", "").Replace(name)
		if name == "" || name == "." || name == "/" {
			name = "download"
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(name))
		cw := &countingResponseWriter{ResponseWriter: w}
		if err := router.DownloadFile(req.Context(), id, rel, cw); err != nil {
			if cw.wrote {
				panic(http.ErrAbortHandler)
			}
			switch {
			case errors.Is(err, files.ErrInvalidPath):
				http.Error(w, "invalid path", http.StatusBadRequest)
			case errors.Is(err, os.ErrNotExist):
				// The local-node path returns a raw os error (not a gRPC status);
				// map it to 404 like the file RPCs do (internal/api fileErr).
				http.Error(w, "not found", http.StatusNotFound)
			default:
				grpcSt, _ := status.FromError(err)
				switch grpcSt.Code() {
				case codes.NotFound:
					http.Error(w, "not found", http.StatusNotFound)
				case codes.InvalidArgument:
					http.Error(w, "invalid path", http.StatusBadRequest)
				case codes.Unavailable:
					http.Error(w, "node unavailable", http.StatusServiceUnavailable)
				default:
					log.Printf("file download %s %s: %v", id, rel, err)
					http.Error(w, "internal error", http.StatusInternalServerError)
				}
			}
		}
	})
	root.Handle("/", mux)
	log.Printf("control-plane: proxy %s, grpc %s, rest %s", cfg.Listen, cfg.GRPCListen, cfg.RESTListen)
	// Capture HTTP handler panics in Sentry (pass-through when disabled, ADR-0030).
	log.Fatal(http.ListenAndServe(cfg.RESTListen, obs.HTTPMiddleware(root)))
}
