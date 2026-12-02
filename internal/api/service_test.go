package api

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/clouddns"
	"mchost/internal/cluster"
	"mchost/internal/diagnose"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/registry"
	"mchost/internal/startup"
	"mchost/internal/store"
)

type fakeCache struct {
	// mu guards m (and, since Task 6, domains too) against the places in this
	// package a test genuinely races them: MoveServerToNodeWithRoom
	// (ownermove.go) returns immediately and calls GetServer while its own
	// background goroutine (runOwnerMove) may already be writing m through
	// the mover's node flip (setNode, migrate_postflip_test.go); AddServerDomain's
	// detached first check (domains.go, Task 6) does the same for domains — a
	// real `go test -race` failure in both cases, not a theoretical one.
	// PatchServerProperties locks it too (R-N4 B7a): a test switches worlds
	// while a detached world change reads the row. Every other fakeCache
	// method stays unlocked: nothing else in this package writes m/domains
	// from a goroutine still running when the RPC that spawned it returns.
	mu              sync.Mutex
	m               map[string]store.Server
	createErr       error
	deleteErr       error // what DeleteServer answers; the row stays when set
	failSetAddr     bool
	lastSftpEnabled bool
	lastSftpHash    string
	diskQuotaErr    error
	// setPropsErr makes PatchServerProperties fail, for the CreateServer
	// rollback test (Task 4 fix-round 1 review finding).
	setPropsErr error
	// beforePropsWrite, when set, runs at the start of every properties
	// write, before the fake applies it: another writer whose change lands
	// after the caller read the row and before its own write reaches the
	// store (2026-09-23 review of B08, I1).
	beforePropsWrite func(id string)
	// renameErr makes RenameServer return this error, touching nothing
	// (ADR-0083; Task 16 uses this to test the ownership/cooldown gates
	// short-circuit before the cache write).
	renameErr error
	// renameLands makes a failing RenameServer (renameErr set) re-key the
	// row ANYWAY before returning the error — a commit that landed although
	// the call reported a failure (Task 16 ruling R5). m doubles as the
	// store here, so the row moving is exactly what AdoptRename then reads.
	renameLands bool
	// adopted records every AdoptRename call as "old->new".
	adopted []string
	// released records every ReleaseNameHold call that released, as
	// "name@serverID"; refuseRelease makes every release answer "not
	// released" (the store's re-check found the hold moved on).
	released      []string
	refuseRelease bool
	// indexLag models the real cache's index lagging the database: m doubles
	// as both, but after a commit that landed while its call reported an
	// error, registry.Cache still indexes the OLD id until AdoptRename
	// re-keys it. new id -> old id (Task 16b fix round 1, M2).
	indexLag map[string]string
	// onCtx, when set, sees the context of GetServer ("get"), RenameServer
	// ("rename") and AdoptRename ("adopt") calls — Task 16 fix I4 pins that
	// the commit, the adopt and the read-back each run on a bounded context.
	onCtx func(op, id string, ctx context.Context)
	// deadCtxFailsReads makes GetServer fail on a cancelled context, the way
	// the real store's query does — off by default, since every other test
	// here reads on a live one (orphan-guard review, M-7).
	deadCtxFailsReads bool
	// routed overrides the node ResolveByID reports for an id — the in-memory
	// routing entry, which m (standing in for the store row) otherwise
	// supplies. Set, it models registry.Cache's routing and its store row
	// naming different nodes after a failed move (orphan-guard review, I-1).
	routed map[string]string

	// getOverride lets a test make GetServer return a DIFFERENT (fresher) row
	// than what's in m / what ListServers already handed out, simulating a
	// TOCTOU race (e.g. a wake between ReapUnusedFreeServers's list read and
	// reapFreeServer's in-lock re-check) without real concurrency.
	getOverride map[string]store.Server

	// resizeCharges records every ResizeServerWithCharge call (ADR-0045,
	// Task 4 plumbing) for assertions in later resize-handler tests.
	resizeCharges []resizeChargeCall
	// balanceMicros simulates the store's insufficient-balance gate; nil =
	// unlimited balance (charge always succeeds).
	balanceMicros *int64

	// playerSamples and events back the public-status enrichment queries
	// (SEO Phase 1b, Task 3: PeakPlayersSince/ListServerEventsSince/
	// LastEventBefore), keyed by server ID. Tests populate these directly.
	playerSamples map[string][]fakePlayerSample
	events        map[string][]store.ServerEvent

	// buildUpdates records every RequestBuildUpdate call so the owner-start
	// tests can assert WHETHER the update window was opened, not just that the
	// start succeeded.
	buildUpdates []string
	// buildUpdatesCleared records every ClearBuildUpdate call (Task 4 review
	// finding: a router-call refusal must undo a marker THIS request opened).
	buildUpdatesCleared []string

	// nets backs SetServerNetwork/DeleteNetworkCascade (ADR-0050; task-6 fix
	// wave I1: these moved off NetworksStore onto Cache so attach/detach/
	// cascade-delete repush the affected server's spec in production). nil in
	// every test that doesn't exercise networks — newNetworksTestService (in
	// networks_test.go) wires this to the SAME map as fakeNetworks.nets, the
	// same "shared map" trick already used for f.m, mirroring production
	// where s.cache and s.networks both ultimately read/write the same
	// server_networks table through *store.Store.
	nets map[string]store.Network

	// repushed records every id RepushServerSpecs was called with, across
	// every call, in order (task 8: AttachProxy's post-write repush of
	// BackendsOnNode). Tests assert on this slice directly rather than on any
	// observable spec content — the fake has no real WatchServers event bus,
	// so "was this id repushed at all" is the only thing worth checking here.
	// ResendServerSpecs records here too: either way the id's spec went to
	// its node, which is what most tests ask about.
	repushed []string
	// resent records the ids ResendServerSpecs was called with — the re-send
	// that reads no row and carries no state (a mods change) — so a test can
	// tell it apart from the row-reloading RepushServerSpecs.
	resent []string

	// domains backs the custom-domains Cache methods, keyed by domain (the
	// real table's PRIMARY KEY — what makes AddServerDomain's conflict
	// detection fleet-wide, across every server, not just the one being
	// added to). Exercising real cross-server conflict behavior this way,
	// rather than a canned error field, is what lets
	// TestAddServerDomainRefusesTakenDomain claim the AlreadyExists mapping
	// is real and not merely wired to a stub.
	domains map[string]store.ServerDomain
}

// fakePlayerSample is one player-count observation seeded into fakeCache for
// PeakPlayersSince (public-status enrichment tests).
type fakePlayerSample struct {
	at      time.Time
	players int32
}

// resizeChargeCall captures one ResizeServerWithCharge invocation on
// fakeCache, mirroring store.ResizeServerWithCharge's argument order.
type resizeChargeCall struct {
	eventID, note, accountID, serverID string
	micros, listMicros                 int64
	ramMb                              int
}

func (f *fakeCache) CreateServer(_ context.Context, s store.Server) (store.Server, error) {
	if f.createErr != nil {
		return store.Server{}, f.createErr
	}
	if s.State == "" {
		s.State = "hibernated"
	}
	f.m[s.ID] = s
	return s, nil
}
func (f *fakeCache) DeleteServer(_ context.Context, id string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.m, id)
	return nil
}
func (f *fakeCache) ListServers(_ context.Context) ([]store.Server, error) {
	out := []store.Server{}
	for _, v := range f.m {
		out = append(out, v)
	}
	return out, nil
}
func (f *fakeCache) ListServersByAccount(_ context.Context, accountID string) ([]store.Server, error) {
	out := []store.Server{}
	for _, v := range f.m {
		if v.AccountID == accountID {
			out = append(out, v)
		}
	}
	return out, nil
}
func (f *fakeCache) GetServer(ctx context.Context, id string) (store.Server, bool) {
	if f.onCtx != nil {
		f.onCtx("get", id, ctx)
	}
	if f.deadCtxFailsReads && ctx.Err() != nil {
		return store.Server{}, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.getOverride[id]; ok {
		return v, true
	}
	v, ok := f.m[id]
	return v, ok
}

// ResolveByID is the in-memory routing entry: the row's node unless routed
// names another.
func (f *fakeCache) ResolveByID(id string) (registry.Backend, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[id]
	if !ok {
		return registry.Backend{}, false
	}
	node := v.NodeID
	if r, ok := f.routed[id]; ok {
		node = r
	}
	return registry.Backend{ID: id, NodeID: node}, true
}
func (f *fakeCache) SetServerPlan(_ context.Context, id, plan string) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.Plan = plan
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) SetServerRam(_ context.Context, id string, ramMb int) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.RamMB = ramMb
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) ResizeServerWithCharge(_ context.Context, eventID, note, accountID, serverID string, micros, listMicros int64, ramMb int) (store.Server, error) {
	if f.balanceMicros != nil && micros > 0 && *f.balanceMicros < micros {
		return store.Server{}, store.ErrInsufficientBalance
	}
	f.resizeCharges = append(f.resizeCharges, resizeChargeCall{eventID, note, accountID, serverID, micros, listMicros, ramMb})
	srv := f.m[serverID]
	srv.RamMB = ramMb
	f.m[serverID] = srv
	return srv, nil
}
func (f *fakeCache) SetServerAlertWebhook(_ context.Context, id, url string) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.AlertWebhookURL = url
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) SetServerMotd(_ context.Context, id, motd string) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.Motd = motd
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) SetPublicStatus(_ context.Context, id string, enabled, showAddress bool, slug string) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.PublicStatusEnabled = enabled
	v.PublicShowAddress = showAddress
	v.PublicSlug = slug
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) SetWakeOnJoin(_ context.Context, id string, enabled bool) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.WakeOnJoin = enabled
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) SetBedrockCrossplay(_ context.Context, id string, enabled bool) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.BedrockCrossplay = enabled
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) RequestBuildUpdate(_ context.Context, id string) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	now := time.Now()
	v.BuildUpdateRequestedAt = &now
	f.m[id] = v
	f.buildUpdates = append(f.buildUpdates, id)
	return v, nil
}
func (f *fakeCache) ClearBuildUpdate(_ context.Context, id string) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.BuildUpdateRequestedAt = nil
	f.m[id] = v
	f.buildUpdatesCleared = append(f.buildUpdatesCleared, id)
	return v, nil
}

func (f *fakeCache) GetServerBySlug(_ context.Context, slug string) (store.Server, bool) {
	for _, v := range f.m {
		if v.PublicSlug == slug && slug != "" {
			return v, true
		}
	}
	return store.Server{}, false
}

// PatchServerProperties applies the patch to the row as m holds it at call
// time, like the store's UPDATE: a fresh map, clear removed, set written over
// it, the idle timeout only when given. A row that is not there answers
// pgx.ErrNoRows, as the store's UPDATE ... RETURNING does
// (TestPatchServerPropertiesUnknownServerIsNoRows).
func (f *fakeCache) PatchServerProperties(_ context.Context, id string, set map[string]string, clear []string, idleTimeoutMinutes *int) (store.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setPropsErr != nil {
		return store.Server{}, f.setPropsErr
	}
	if f.beforePropsWrite != nil {
		f.beforePropsWrite(id)
	}
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, pgx.ErrNoRows
	}
	props := make(map[string]string, len(v.Properties)+len(set))
	for k, val := range v.Properties {
		props[k] = val
	}
	for _, k := range clear {
		delete(props, k)
	}
	for k, val := range set {
		props[k] = val
	}
	v.Properties = props
	if idleTimeoutMinutes != nil {
		v.IdleTimeoutMinutes = *idleTimeoutMinutes
	}
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) SetServerTypeVersion(_ context.Context, id, typ, version string) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.Type = typ
	v.Version = version
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) SetAddr(_ context.Context, id, addr string) error {
	if f.failSetAddr {
		return errors.New("setaddr failed")
	}
	if v, ok := f.m[id]; ok {
		v.Addr = addr
		f.m[id] = v
	}
	return nil
}

// Extra-port methods for fakeCache (extra-ports feature).
// Ports are stored directly on the store.Server.Ports slice so GetServer
// returns the updated list after Add/Delete without a round-trip.

func (f *fakeCache) AddServerPort(_ context.Context, p store.ServerPort) error {
	v, ok := f.m[p.ServerID]
	if !ok {
		return errors.New("not found")
	}
	v.Ports = append(v.Ports, p)
	f.m[p.ServerID] = v
	return nil
}

func (f *fakeCache) DeleteServerPort(_ context.Context, id string, slot int) (int64, error) {
	v, ok := f.m[id]
	if !ok {
		return 0, nil
	}
	n := int64(0)
	filtered := v.Ports[:0]
	for _, p := range v.Ports {
		if p.Slot == slot {
			n++
		} else {
			filtered = append(filtered, p)
		}
	}
	v.Ports = filtered
	f.m[id] = v
	return n, nil
}

func (f *fakeCache) CountServerPorts(_ context.Context, id string) (int64, error) {
	v, ok := f.m[id]
	if !ok {
		return 0, nil
	}
	return int64(len(v.Ports)), nil
}

func (f *fakeCache) ListServerPorts(_ context.Context, id string) ([]store.ServerPort, error) {
	v, ok := f.m[id]
	if !ok {
		return nil, nil
	}
	return v.Ports, nil
}

// Custom domains (spec 2026-09-08-custom-domains-design.md). Mirrors
// registry.Cache's real write-through contract closely enough for the RPC
// gate tests: AddServerDomain conflicts fleet-wide on the domain string
// (store.ErrDomainTaken), RemoveServerDomain is scoped to (id, domain), and a
// verified state is folded into f.m[id].CustomDomains the same way the real
// store's GetServer would report it — GetServer above (fakeCache) returns
// f.m[id] verbatim, so this is what makes ListServerDomains'/toPB's alias
// view observable to a test without a real registry.Cache in play.
//
// All six methods below take f.mu (the same lock GetServer/setNode already
// use to guard f.m) around both f.domains and f.m: Task 6 added the first
// caller that touches these from a goroutine that outlives the request that
// started it (AddServerDomain's detached first check, domains.go) racing a
// test goroutine that polls fc.domains/fc.m for the result — an honest
// `go test -race` finding otherwise, not a theoretical one, the same class
// noted on f.mu's own doc above.
func (f *fakeCache) AddServerDomain(_ context.Context, d store.ServerDomain) (store.ServerDomain, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.domains == nil {
		f.domains = map[string]store.ServerDomain{}
	}
	if _, ok := f.domains[d.Domain]; ok {
		return store.ServerDomain{}, store.ErrDomainTaken
	}
	f.domains[d.Domain] = d
	return d, nil
}

func (f *fakeCache) RemoveServerDomain(_ context.Context, id, domain string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.domains[domain]
	if !ok || d.ServerID != id {
		return nil // mirrors DELETE ... WHERE server_id=$1 AND domain=$2 (no-op)
	}
	delete(f.domains, domain)
	v := f.m[id]
	v.CustomDomains = removeFakeDomain(v.CustomDomains, domain)
	f.m[id] = v
	return nil
}

// SetServerDomainState is called once per domain per ReconcileDomains pass
// (Task 6) — including passes that leave the state unchanged (a still-verified
// domain, or a still-pending one that keeps failing), to freshen last_checked_at
// the same way the real store's SetServerDomainState always does. The
// membership check below before appending to CustomDomains is what makes a
// repeated "verified" write idempotent, matching the real store: there,
// CustomDomains is re-derived fresh from server_domains on every read
// (store.verifiedDomains), so a row can never appear twice; here, without
// the check, a second consecutive verified write would append a duplicate.
func (f *fakeCache) SetServerDomainState(_ context.Context, id, domain, state, lastError string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.domains[domain]
	if !ok {
		return nil
	}
	d.State = state
	d.LastError = lastError
	f.domains[domain] = d
	v := f.m[id]
	if state == store.DomainVerified {
		already := false
		for _, existing := range v.CustomDomains {
			if existing == domain {
				already = true
				break
			}
		}
		if !already {
			v.CustomDomains = append(v.CustomDomains, domain)
		}
	} else {
		v.CustomDomains = removeFakeDomain(v.CustomDomains, domain)
	}
	f.m[id] = v
	return nil
}

func (f *fakeCache) ListServerDomains(_ context.Context, id string) ([]store.ServerDomain, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.ServerDomain
	for _, d := range f.domains {
		if d.ServerID == id {
			out = append(out, d)
		}
	}
	return out, nil
}

func (f *fakeCache) CountServerDomains(_ context.Context, id string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := int64(0)
	for _, d := range f.domains {
		if d.ServerID == id {
			n++
		}
	}
	return n, nil
}

// ListAllServerDomains backs ReconcileDomains' sweep (Task 6): every claimed
// domain fleet-wide, sorted by domain for deterministic test output (the
// real store instead orders by server then creation time — irrelevant here,
// ReconcileDomains treats every row independently).
func (f *fakeCache) ListAllServerDomains(_ context.Context) ([]store.ServerDomain, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.ServerDomain, 0, len(f.domains))
	for _, d := range f.domains {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

func removeFakeDomain(list []string, domain string) []string {
	out := list[:0]
	for _, d := range list {
		if d != domain {
			out = append(out, d)
		}
	}
	return out
}

func (f *fakeCache) SetServerDiskQuota(_ context.Context, id string, mb int64) (store.Server, error) {
	if f.diskQuotaErr != nil {
		return store.Server{}, f.diskQuotaErr
	}
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.DiskQuotaMB = mb
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) SetServerSftp(_ context.Context, id string, enabled bool, passwordHash string) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.SftpEnabled = enabled
	v.SftpPasswordHash = passwordHash
	f.m[id] = v
	f.lastSftpEnabled = enabled
	f.lastSftpHash = passwordHash
	return v, nil
}
func (f *fakeCache) UpdateHostname(_ context.Context, id, hostname string, aliases []string) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.Hostname = hostname
	v.HostnameAliases = aliases
	f.m[id] = v
	return v, nil
}

// RenameServer mirrors registry.Cache.RenameServer's store commit closely
// enough for the RPC-layer tests: re-keys f.m from OldID to NewID and stamps
// RenamedAt (ADR-0083). Unlike the real store it does not touch a separate
// name-hold namespace or history tables — those have no fakeCache-visible
// side effect any test in this package asserts on.
func (f *fakeCache) RenameServer(ctx context.Context, p store.RenameParams) (store.Server, error) {
	if f.onCtx != nil {
		f.onCtx("rename", p.NewID, ctx)
	}
	// A cancelled context fails the commit the way pgx does (instantly) —
	// without this, TestRenameServerSurvivesACancelledRequest could not fail
	// on an orchestrator that commits on the request's own context.
	if err := ctx.Err(); err != nil {
		return store.Server{}, err
	}
	if f.renameErr != nil && !f.renameLands {
		return store.Server{}, f.renameErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[p.OldID]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	delete(f.m, p.OldID)
	// The store builds the aliases from the row it locked (final review C1).
	aliases := store.RenamedAliases(v, p.NewHostname)
	v.ID, v.Hostname, v.Container, v.HostnameAliases = p.NewID, p.NewHostname, "mc_"+p.NewID, aliases
	now := p.Now
	v.RenamedAt = &now
	f.m[p.NewID] = v
	if f.renameErr != nil {
		// renameLands: it landed, the caller heard an error — and the real
		// cache, whose re-index runs only on success, still indexes OldID.
		if f.indexLag == nil {
			f.indexLag = map[string]string{}
		}
		f.indexLag[p.NewID] = p.OldID
		return store.Server{}, f.renameErr
	}
	return v, nil
}

// ReleaseNameHold mirrors registry.Cache.ReleaseNameHold: a server that is
// not in m (renamed away, deleted) or refuseRelease releases nothing;
// otherwise the aliases whose first label is name go, in one step.
func (f *fakeCache) ReleaseNameHold(_ context.Context, name, serverID string) (bool, store.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[serverID]
	if !ok || f.refuseRelease {
		return false, store.Server{}, nil
	}
	keep, _ := store.SplitAliasesByLabel(v.HostnameAliases, name)
	v.HostnameAliases = keep
	f.m[serverID] = v
	f.released = append(f.released, name+"@"+serverID)
	return true, v, nil
}

// landRenameInStore moves the row oldID -> newID the way a commit that
// landed behind an erroring call would: the database says newID, the cache
// index still says oldID.
func (f *fakeCache) landRenameInStore(oldID, newID string, mutate func(*store.Server)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.m[oldID]
	delete(f.m, oldID)
	v.ID, v.Hostname, v.Container = newID, newID+".truetick.gg", "mc_"+newID
	if mutate != nil {
		mutate(&v)
	}
	f.m[newID] = v
	if f.indexLag == nil {
		f.indexLag = map[string]string{}
	}
	f.indexLag[newID] = oldID
}

// AdoptRename mirrors registry.Cache.AdoptRename: read the new row (m is the
// store too) and drop the old key, without renaming anything itself.
// alreadyKeyed is true when the index had nothing under oldID and already had
// newID — no lag recorded for this pair (see indexLag).
func (f *fakeCache) AdoptRename(ctx context.Context, oldID, newID string) (store.Server, bool, error) {
	if f.onCtx != nil {
		f.onCtx("adopt", newID, ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adopted = append(f.adopted, oldID+"->"+newID)
	v, ok := f.m[newID]
	if !ok {
		return store.Server{}, false, errors.New("not found")
	}
	_, hadOld := f.m[oldID]
	lagged := f.indexLag[newID] == oldID
	delete(f.indexLag, newID)
	delete(f.m, oldID)
	return v, !hadOld && !lagged, nil
}

// SetServerNetwork and DeleteNetworkCascade back the network RPCs (ADR-0050;
// task-6 fix wave I1 moved these off NetworksStore onto Cache — see the nets
// field doc above). DeleteNetworkCascade mirrors store.Store's real
// ownership-gated contract: a delete attempt for a network id this accountID
// does not own is a no-op (0 rows, nothing detached), never a side effect on
// the real owner's members.
func (f *fakeCache) SetServerNetwork(_ context.Context, id, networkID string, publicJoinDisabled bool) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	v.NetworkID = networkID
	v.PublicJoinDisabled = publicJoinDisabled
	if networkID == "" {
		// Mirrors the real store's SetServerNetwork CASE clause (task-2,
		// migration 0054): detaching releases the allocated port.
		v.NetworkPort = 0
	}
	f.m[id] = v
	return v, nil
}
func (f *fakeCache) DeleteNetworkCascade(_ context.Context, id, accountID string) (int64, error) {
	n, ok := f.nets[id]
	if !ok || n.AccountID != accountID {
		return 0, nil
	}
	delete(f.nets, id)
	for sid, srv := range f.m {
		if srv.NetworkID == id {
			srv.NetworkID = ""
			srv.PublicJoinDisabled = false
			srv.NetworkPort = 0
			f.m[sid] = srv
		}
	}
	return 1, nil
}

// AttachServerToNetwork mirrors registry.Cache.AttachServerToNetwork's
// contract for the network RPC tests (task-3, ADR-0050 phase 1b
// port-routing): allocates the lowest free port in [portFrom,portTo] not
// already used by ANY server in f.m (mirrors production's global partial
// unique index, migration 0054) and writes it onto the server row alongside
// network_id/public_join_disabled. Returns store.ErrNetworkPortsExhausted
// when the range is fully used, mirroring store.Store.AttachServerToNetwork.
func (f *fakeCache) AttachServerToNetwork(_ context.Context, id, networkID string, private bool, portFrom, portTo int) (int, error) {
	v, ok := f.m[id]
	if !ok {
		return 0, errors.New("not found")
	}
	used := map[int]bool{}
	for _, s := range f.m {
		if s.NetworkPort > 0 {
			used[s.NetworkPort] = true
		}
	}
	port := 0
	for p := portFrom; p <= portTo; p++ {
		if !used[p] {
			port = p
			break
		}
	}
	if port == 0 {
		return 0, store.ErrNetworkPortsExhausted
	}
	v.NetworkID = networkID
	v.PublicJoinDisabled = private
	v.NetworkPort = port
	f.m[id] = v
	return port, nil
}

// RepushServerSpecs mirrors registry.Cache.RepushServerSpecs (task 8): the
// fake doesn't project a real spec/event stream, so there's nothing to
// re-emit — it just records which ids were asked for, in order, so a test can
// assert AttachProxy repushed exactly the backends BackendsOnNode named (and
// none, when the node had no backends yet).
func (f *fakeCache) RepushServerSpecs(_ context.Context, ids []string) {
	f.repushed = append(f.repushed, ids...)
}

// ResendServerSpecs mirrors registry.Cache.ResendServerSpecs: recorded in
// resent, and in repushed like any other spec push.
func (f *fakeCache) ResendServerSpecs(ids []string) {
	f.resent = append(f.resent, ids...)
	f.repushed = append(f.repushed, ids...)
}

// SetExternalBackend mirrors registry.Cache.SetExternalBackend / the real
// store's contract (internal/store/externalbackend.go, Task 1): allocates
// the lowest free port in [portFrom,portTo] not already used by ANY server's
// external_backend_port in f.m — including the target server's OWN current
// port (the store's UsedExternalBackendPorts scan is `WHERE
// external_backend_port > 0` with no `id != serverID` exclusion, same shape
// as UsedNetworkPorts/AttachServerToNetwork), or clears it on disable. A
// second enable on an already-enabled server therefore is NOT guaranteed to
// return the SAME port — it re-scans with its own port counted as "used" and
// may land on a different free one. Do not "fix" this fake to exclude self;
// that would be a green test mocking a real (if surprising) production
// behavior, the class of bug this repo has hit before.
func (f *fakeCache) SetExternalBackend(_ context.Context, id string, enable bool, portFrom, portTo int) (store.Server, error) {
	v, ok := f.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	if !enable {
		v.ExternalBackendPort = 0
		f.m[id] = v
		return v, nil
	}
	used := map[int]bool{}
	for _, s := range f.m {
		if s.ExternalBackendPort > 0 {
			used[s.ExternalBackendPort] = true
		}
	}
	port := 0
	for p := portFrom; p <= portTo; p++ {
		if !used[p] {
			port = p
			break
		}
	}
	if port == 0 {
		return store.Server{}, store.ErrExternalPortsExhausted
	}
	v.ExternalBackendPort = port
	f.m[id] = v
	return v, nil
}

// PeakPlayersSince, ListServerEventsSince and LastEventBefore back the
// public-status enrichment tests (SEO Phase 1b, Task 3). They read from the
// playerSamples/events maps a test seeds directly — no store round-trip.
func (f *fakeCache) PeakPlayersSince(_ context.Context, id string, since time.Time) (int32, error) {
	var peak int32
	for _, s := range f.playerSamples[id] {
		if s.at.Before(since) {
			continue
		}
		if s.players > peak {
			peak = s.players
		}
	}
	return peak, nil
}

func (f *fakeCache) ListServerEventsSince(_ context.Context, id string, since time.Time) ([]store.ServerEvent, error) {
	var out []store.ServerEvent
	for _, e := range f.events[id] {
		if e.CreatedAt.Before(since) {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func (f *fakeCache) LastEventBefore(_ context.Context, id string, before time.Time) (store.ServerEvent, bool, error) {
	var best store.ServerEvent
	found := false
	for _, e := range f.events[id] {
		if e.CreatedAt.Before(before) && (!found || e.CreatedAt.After(best.CreatedAt)) {
			best = e
			found = true
		}
	}
	return best, found, nil
}

type fakeProv struct {
	provisioned, deprovisioned string
	addr                       string
	fail                       bool
	releasedPorts              []int
	resetWorld                 string
}

func (f *fakeProv) Provision(_ context.Context, srv store.Server, _ []int) (string, error) {
	if f.fail {
		return "", errors.New("provision failed")
	}
	f.provisioned = srv.ID
	f.addr = "127.0.0.1:25600"
	return f.addr, nil
}
func (f *fakeProv) Deprovision(_ context.Context, srv store.Server) error {
	f.deprovisioned = srv.ID
	return nil
}
func (f *fakeProv) ResetWorld(_ context.Context, srv store.Server) error {
	f.resetWorld = srv.ID
	return nil
}
func (f *fakeProv) ReleasePort(port int) { f.releasedPorts = append(f.releasedPorts, port) }

type fakeCtl struct {
	started, stopped string
	snap             lifecycle.CapacitySnapshot
	atCapacity       bool
	locked           []string // ids passed to WithServerLock
}

func (f *fakeCtl) WithServerLock(id string, fn func() error) error {
	f.locked = append(f.locked, id)
	return fn()
}

func (f *fakeCtl) EnsureRunning(_ context.Context, id string) (string, error) {
	if f.atCapacity {
		return "", lifecycle.ErrNodeAtCapacity
	}
	f.started = id
	return "127.0.0.1:25575", nil
}

// StartAsync mirrors EnsureRunning's synchronous admit (returns the same gate
// error) but skips the readiness blocking — the real controller runs it in the
// background.
func (f *fakeCtl) StartAsync(_ context.Context, id string) error {
	if f.atCapacity {
		return lifecycle.ErrNodeAtCapacity
	}
	f.started = id
	return nil
}
func (f *fakeCtl) Hibernate(_ context.Context, id string) error { f.stopped = id; return nil }
func (f *fakeCtl) CapacitySnapshot() lifecycle.CapacitySnapshot { return f.snap }

// fakeRouter satisfies RouterPort for tests. Records last started/stopped/restarted/provisioned ids.
//
// stopped/restarted are the panel-power-RPC capture fields: since Task 6
// (async-stop-restart), StopServer/RestartServer/AdminServerPower's
// stop|restart submit through HibernateAsync/RestartAsync, not the blocking
// Hibernate/Restart — so these two fields are now populated by the async
// methods below. That is a deliberate, reviewed re-pointing (not test
// weakening): every pre-existing assertion on stopped/restarted was written
// against those three RPCs, and stays byte-identical and true, because the
// RPC-level contract they were pinning ("the RPC routed a stop/restart for
// id X") is unchanged — only which router method carries it moved.
// stoppedBlocking/restartedBlocking are the true blocking-call captures, for
// the callers that still need to observe the actual stop/restart
// synchronously: AdminResizeServerRam, the AdminSetAccountFrozen freeze
// bulk-stop loop, and the owner ResizeServerRam (resize.go) — none of that
// changed in Task 6.
type fakeRouter struct {
	// capacityCalls counts CapacityForNode calls — see that method.
	capacityCalls atomic.Int64

	// RenameServerOnNode (ADR-0083, Task 16). renames records every call as
	// "node:old->new"; renameErr is returned by the FIRST call only (the
	// orchestrator's reverse then succeeds); renameErrs, when longer than the
	// call count, gives each call its own error (nil = success) — the shape
	// of a real leg whose reverse refuses too; onRename runs inside every
	// call (test hook).
	renames    []string
	renameErr  error
	renameErrs []error
	onRename   func()
	// renameCtxs records, per call, the context's deadline and its Err() AT
	// CALL TIME (a later read would see the orchestrator's own cancel).
	renameCtxs []renameCallCtx

	started, stopped, restarted        string
	stoppedBlocking, restartedBlocking string
	provisioned                        string
	deprovisioned                      string
	provisionedUsedPorts               []int
	provisionAddr                      string
	failProvision                      bool
	provisionErr                       error

	// provisionedFresh records ProvisionFresh — CreateServer's path, the one
	// that moves a leftover data dir aside on the node. ProvisionFresh also
	// records provisioned/provisionedUsedPorts and honors provisionErr/
	// failProvision exactly like Provision, so every create test written
	// against those means what it did; this field tells the two paths apart.
	provisionedFresh string

	// Database operation captures (Ф4).
	createDBServerID string
	createDBName     string
	createDBUser     string
	createDBPassword string
	createDBHost     string
	createDBPort     int32
	dropDBServerID   string
	dropDBName       string
	dropDBUser       string
	rotateDBServerID string
	rotateDBUser     string
	rotateDBPassword string

	// backupErrByID makes CreateBackup fail for specific server ids only
	// (free-tier reap tests, Task B5: a backup failure on one server must not
	// stop the reaper from processing the others).
	backupErrByID map[string]error

	// deprovisionedKeepBackup records the id passed to DeprovisionKeepBackup,
	// kept separate from `deprovisioned` (plain Deprovision) so reap tests can
	// prove the reaper calls the backup-preserving variant, never the
	// destructive one (Task B5 review fix: the old code called Deprovision and
	// wiped the backup it had just taken).
	deprovisionedKeepBackup  string
	deprovisionKeepBackupErr error // what DeprovisionKeepBackup answers

	// logLines/logCursor/logMissing back ServerLogs with a canned response
	// (admin forensics, Task 4: AdminGetServerLogs delegation test). Zero
	// values preserve the original stub behaviour (nil, "", false).
	logLines   []string
	logCursor  string
	logMissing bool

	// hibernateCalls records every Hibernate call's server id, in call order
	// (admin-ops, slice 3, Task 3: AdminSetAccountFrozen's freeze stop-loop
	// must attempt EVERY running server, not stop at the first error).
	// hibernateErrByID makes Hibernate fail for specific ids only, so tests
	// can prove the loop is best-effort (one failure doesn't skip the rest).
	hibernateCalls   []string
	hibernateErrByID map[string]error

	// restartCalls records every Restart call's server id, in call order
	// (admin-ops, slice 3, Task 4: AdminResizeServerRam's happy-path must
	// Restart exactly once for a running server, and never for a hibernated
	// one). Kept alongside the pre-existing single-value `restarted` field
	// used by other tests.
	restartCalls []string

	// capacitySnapshot/capacityOK back CapacityForNode with a canned response
	// (admin-ops, slice 3, Task 4: AdminResizeServerRam's honest capacity
	// admission). The zero value (empty snapshot, ok=false) preserves the
	// original stub behavior for every pre-existing caller.
	capacitySnapshot lifecycle.CapacitySnapshot
	// capacityByNode overrides capacitySnapshot for specific node ids.
	capacityByNode map[string]lifecycle.CapacitySnapshot
	capacityOK     bool
	// capacityUnknownByNode makes CapacityForNode report ok=false for
	// specific node ids, whatever capacityOK says (final fix wave, CRITICAL
	// 1a). capacityOK is one global switch, so before this field no test in
	// this package could express the shape that actually happens in
	// production — ONE node absent from the router (an agent box that has not
	// reconnected) while the rest of the region answers normally. That is the
	// exact shape the rescue-move gate used to launder into "your machine is
	// full".
	capacityUnknownByNode map[string]bool

	// mu guards the call counters below only. The move projection is read
	// concurrently by MoveServerToNodeWithRoom's background goroutine and the
	// test's own GetServer/ListServers calls, so a plain int++ here trips -race.
	mu sync.Mutex
	// dirSizeCalls counts DirSizeMB calls per server id (final fix wave,
	// IMPORTANT 3): the whole point of moving the move projection off the
	// list paths and memoising it is that this walk STOPS happening, and a
	// count is the only assertion that can see the difference.
	dirSizeCalls map[string]int

	// deprovisionErr makes Deprovision fail (final fix wave, IMPORTANT 5):
	// DeleteServer must surface a move-in-flight refusal rather than swallow
	// it as best-effort, and the real gate lives in cluster.Router, not here.
	deprovisionErr error

	// restartErr makes Restart fail (final whole-branch review Finding 9:
	// ResizeServerRam's charged-then-restart-failed branch was untested —
	// the ram write and the charge are committed before Restart runs, so a
	// restart failure must surface Internal without undoing either).
	restartErr error

	// startErr makes StartAsync fail (Task 4 review finding: a transient
	// admission gate — over-quota, node capacity, spend-cap — is only checked
	// inside admit(), which StartAsync runs synchronously and returns; the
	// caller must undo any jar-update marker it opened ahead of this call).
	startErr error

	// startErrOnceByID makes StartAsync fail with the given error on the
	// FIRST call for that server id only, then self-clears (deleted after
	// being returned once) — the same per-id-map convention as
	// hibernateErrByID/backupErrByID above, sized for exactly what task 13's
	// reactive-migration tests need: a real admission refusal (e.g.
	// lifecycle.ErrNodeAtCapacity) followed by a successful retry once the
	// migration has run. Checked BEFORE the always-fails startErr above, so
	// a test can combine both: one-shot capacity refusal, then a persistent
	// failure for every call after (proves a retry-start failure falls back
	// to the ORIGINAL refusal rather than surfacing the new error).
	startErrOnceByID map[string]error

	// serverBuild/serverBuildErr back GetServerBuild (Task 5): the jar the
	// fake node claims is installed on disk.
	serverBuild    cluster.ServerBuild
	serverBuildErr error

	// dirSizeMB backs DirSizeMB (task 13's live world-size check for the
	// never-started-server reactive migration), keyed by server id. A
	// missing id returns (0, false, nil) — "no data dir" — mirroring
	// provision.DirSizeMB's real answer for a server that was never baked;
	// tests that need a server to look like it HAS world data (seedWorld)
	// populate this explicitly.
	dirSizeMB map[string]int64

	// createBackup, when set, replaces the canned CreateBackup response below
	// entirely (detached-snapshot tests, Task 3): it lets a test control
	// timing — e.g. block on ctx.Done() to prove a snapshot outlives the
	// caller's cancelled context — which the fixed backupErrByID map cannot
	// express. Checked first; backupErrByID only applies when this is nil.
	createBackup func(ctx context.Context, id string) (cluster.BackupMeta, error)

	// restoreBackup, when set, replaces the no-op RestoreBackup below (Task 5,
	// detached-restore tests): same purpose as createBackup — lets a test
	// control timing (block on ctx.Done(), sleep past an audit bound) to prove
	// a restore outlives the caller's cancelled context and that its audit
	// write uses a context built at point of use.
	restoreBackup func(ctx context.Context, serverID, backupID string) error

	// listBackups, when set, backs ListBackups — the node-disk side of the
	// orphan-adoption sweep (backupadopt_test.go): lets a test hand back a
	// canned filesystem-scan result without a real agent node. nil returns
	// (nil, nil), i.e. "nothing on disk", which is what every pre-existing
	// fakeRouter caller wants (they never touch this RPC).
	listBackups func(ctx context.Context, id string) ([]cluster.BackupMeta, error)

	// diagnoseSnapshot/diagnoseErr back Diagnose (lag-diagnostics Task 9):
	// diagnoseErr, when set, makes every Diagnose call fail — Router.
	// Diagnose's error means "unknown", never an empty Snapshot — otherwise
	// the canned diagnoseSnapshot is returned. The zero value (empty
	// Snapshot, nil error) preserves the original stub behavior for every
	// fakeRouter caller that never touches this RPC.
	diagnoseSnapshot diagnose.Snapshot
	diagnoseErr      error

	// diagnoseStarted/diagnoseRelease, when both set, make Diagnose signal
	// diagnoseStarted (by closing it) then block on diagnoseRelease before
	// returning — used by TestRunServerDiagnosticSerializesConcurrentCalls
	// to force a second RunServerDiagnostic call to arrive while the first
	// is still mid-flight (the exact race review Important 1 found). nil
	// (the zero value) preserves the original non-blocking behavior for
	// every other caller.
	diagnoseStarted chan struct{}
	diagnoseRelease chan struct{}

	// runCommandCalledID/Cmd and runConsoleCommandCalledID/Cmd record what
	// RunCommand/RunConsoleCommand were last called with, kept in SEPARATE
	// fields so a caller of the base fakeRouter (not just the console_test.go
	// consoleRouter wrapper) can tell which delivery path the RunCommand RPC
	// actually took. Zero values preserve the original stub behavior.
	runCommandCalledID, runCommandCalledCmd               string
	runConsoleCommandCalledID, runConsoleCommandCalledCmd string
}

func (f *fakeRouter) StartAsync(_ context.Context, id string) error {
	f.started = id
	if f.startErrOnceByID != nil {
		if err, ok := f.startErrOnceByID[id]; ok {
			delete(f.startErrOnceByID, id)
			return err
		}
	}
	if f.startErr != nil {
		return f.startErr
	}
	return nil
}

func (f *fakeRouter) DirSizeMB(_ context.Context, id string) (int64, bool, error) {
	f.mu.Lock()
	if f.dirSizeCalls == nil {
		f.dirSizeCalls = map[string]int{}
	}
	f.dirSizeCalls[id]++
	f.mu.Unlock()
	mb, ok := f.dirSizeMB[id]
	return mb, ok, nil
}

// dirSizeCallCount reports how many times DirSizeMB was called for id.
func (f *fakeRouter) dirSizeCallCount(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dirSizeCalls[id]
}

// Diagnose backs RouterPort.Diagnose (lag-diagnostics Task 9) — see
// diagnoseSnapshot/diagnoseErr and diagnoseStarted/diagnoseRelease's doc
// comments.
func (f *fakeRouter) Diagnose(_ context.Context, _ string) (diagnose.Snapshot, error) {
	if f.diagnoseStarted != nil {
		close(f.diagnoseStarted)
	}
	if f.diagnoseRelease != nil {
		<-f.diagnoseRelease
	}
	if f.diagnoseErr != nil {
		return diagnose.Snapshot{}, f.diagnoseErr
	}
	return f.diagnoseSnapshot, nil
}
func (f *fakeRouter) StatPath(_ context.Context, serverID, path string) (cluster.StatResult, error) {
	return cluster.StatResult{}, nil
}
func (f *fakeRouter) Hibernate(_ context.Context, id string) error {
	f.stoppedBlocking = id
	f.hibernateCalls = append(f.hibernateCalls, id)
	if f.hibernateErrByID != nil {
		if err, ok := f.hibernateErrByID[id]; ok {
			return err
		}
	}
	return nil
}
func (f *fakeRouter) Restart(_ context.Context, id string) error {
	f.restartedBlocking = id
	f.restartCalls = append(f.restartCalls, id)
	if f.restartErr != nil {
		return f.restartErr
	}
	return nil
}

// HibernateAsync/RestartAsync back the panel-facing non-blocking submit path
// (Task 6) and populate stopped/restarted — see the fakeRouter doc comment
// for why the panel-RPC capture fields moved here rather than staying on the
// blocking methods above. RestartAsync shares the restartErr injection field
// with the blocking Restart — both represent "the router's restart call
// failed", just observed through different callers/tests — so a single field
// covers submit-failure assertions for both paths.
func (f *fakeRouter) HibernateAsync(_ context.Context, id string) error {
	f.stopped = id
	return nil
}
func (f *fakeRouter) RestartAsync(_ context.Context, id string) error {
	f.restarted = id
	if f.restartErr != nil {
		return f.restartErr
	}
	return nil
}
func (f *fakeRouter) Provision(_ context.Context, srv store.Server, usedPorts []int) (string, error) {
	if f.provisionErr != nil {
		return "", f.provisionErr
	}
	if f.failProvision {
		return "", errors.New("provision failed")
	}
	f.provisioned = srv.ID
	f.provisionedUsedPorts = usedPorts
	if f.provisionAddr == "" {
		return "127.0.0.1:25600", nil
	}
	return f.provisionAddr, nil
}
func (f *fakeRouter) ProvisionFresh(ctx context.Context, srv store.Server, usedPorts []int) (string, error) {
	addr, err := f.Provision(ctx, srv, usedPorts)
	if err == nil {
		f.provisionedFresh = srv.ID
	}
	return addr, err
}
func (f *fakeRouter) Deprovision(_ context.Context, serverID string) error {
	if f.deprovisionErr != nil {
		return f.deprovisionErr
	}
	f.deprovisioned = serverID
	return nil
}
func (f *fakeRouter) DeprovisionKeepBackup(_ context.Context, serverID string) error {
	f.deprovisionedKeepBackup = serverID
	return f.deprovisionKeepBackupErr
}
func (f *fakeRouter) ListFiles(_ context.Context, serverID, path string) ([]cluster.FileEntry, error) {
	return nil, nil
}
func (f *fakeRouter) GetServerBuild(_ context.Context, _ store.Server) (cluster.ServerBuild, error) {
	return f.serverBuild, f.serverBuildErr
}
func (f *fakeRouter) ReadFile(_ context.Context, serverID, path string) ([]byte, bool, error) {
	return nil, false, nil
}
func (f *fakeRouter) WriteFile(_ context.Context, serverID, path string, content []byte) error {
	return nil
}
func (f *fakeRouter) CreateFile(_ context.Context, serverID, path string, content []byte) error {
	return nil
}
func (f *fakeRouter) DeleteFile(_ context.Context, serverID, path string) error     { return nil }
func (f *fakeRouter) RenamePath(_ context.Context, serverID, from, to string) error { return nil }
func (f *fakeRouter) Mkdir(_ context.Context, serverID, path string) error          { return nil }
func (f *fakeRouter) CopyPath(_ context.Context, serverID, from, to string, maxBytes int64) (int64, error) {
	return 0, nil
}
func (f *fakeRouter) ExtractArchive(_ context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	return backup.Extracted{}, nil
}
func (f *fakeRouter) RunCommand(_ context.Context, serverID, cmd string) (string, error) {
	f.runCommandCalledID, f.runCommandCalledCmd = serverID, cmd
	return "", nil
}
func (f *fakeRouter) RunConsoleCommand(_ context.Context, serverID, cmd string) (string, string, error) {
	f.runConsoleCommandCalledID, f.runConsoleCommandCalledCmd = serverID, cmd
	return "", "", nil
}
func (f *fakeRouter) ServerLogs(_ context.Context, serverID, cursor string, tail int) ([]string, string, bool, error) {
	return f.logLines, f.logCursor, f.logMissing, nil
}
func (f *fakeRouter) ResetWorld(_ context.Context, serverID string) error { return nil }

// A world import's second phase (R-N4 B7b).
func (f *fakeRouter) CommitWorldImport(context.Context, string, string) error  { return nil }
func (f *fakeRouter) DiscardWorldImport(context.Context, string, string) error { return nil }
func (f *fakeRouter) BeginInstall(_ context.Context, serverID string) (bool, error) {
	return true, nil
}
func (f *fakeRouter) CreateBackup(ctx context.Context, serverID, _ string) (cluster.BackupMeta, error) {
	if f.createBackup != nil {
		return f.createBackup(ctx, serverID)
	}
	if err, ok := f.backupErrByID[serverID]; ok {
		return cluster.BackupMeta{}, err
	}
	return cluster.BackupMeta{ServerID: serverID}, nil
}
func (f *fakeRouter) ListBackups(ctx context.Context, id string) ([]cluster.BackupMeta, error) {
	if f.listBackups != nil {
		return f.listBackups(ctx, id)
	}
	return nil, nil
}
func (f *fakeRouter) RestoreBackup(ctx context.Context, serverID, backupID string) error {
	if f.restoreBackup != nil {
		return f.restoreBackup(ctx, serverID, backupID)
	}
	return nil
}
func (f *fakeRouter) DeleteBackup(_ context.Context, serverID, backupID string) error { return nil }

// CapacityForNode honours its nodeID argument: capacityByNode wins for a node
// a test gave its own snapshot, otherwise the shared default answers. Before
// the whole-branch review this ignored the id entirely, so no test in this
// package could catch a gate reading the wrong node's capacity
// (setNodeCapacity, admin_migrate_test.go).
func (f *fakeRouter) CapacityForNode(nodeID string) (lifecycle.CapacitySnapshot, bool) {
	// Counted (atomically — production callers reach this from background
	// goroutines) so a test can prove a caller stopped asking, not merely
	// that it still gets the right answer. ListServerMoveRegions' memoisation
	// is exactly that kind of property: invisible in the response, and the
	// whole point of the fix (whole-branch review, Important #8).
	f.capacityCalls.Add(1)
	if f.capacityUnknownByNode[nodeID] {
		// The node is absent from the router entirely — no snapshot to read,
		// not an empty one (cluster.Router.CapacityForNode's own !ok branch).
		return lifecycle.CapacitySnapshot{}, false
	}
	if snap, ok := f.capacityByNode[nodeID]; ok {
		return snap, f.capacityOK
	}
	return f.capacitySnapshot, f.capacityOK
}

// Database methods for fakeRouter (Ф4 MySQL feature).
func (f *fakeRouter) CreateDatabase(_ context.Context, serverID, dbName, dbUser, password string) (string, int32, error) {
	f.createDBServerID = serverID
	f.createDBName = dbName
	f.createDBUser = dbUser
	f.createDBPassword = password
	host := f.createDBHost
	if host == "" {
		host = "db.example.com"
	}
	port := f.createDBPort
	if port == 0 {
		port = 3306
	}
	return host, port, nil
}
func (f *fakeRouter) DropDatabase(_ context.Context, serverID, dbName, dbUser string) error {
	f.dropDBServerID = serverID
	f.dropDBName = dbName
	f.dropDBUser = dbUser
	return nil
}
func (f *fakeRouter) RotateDatabasePassword(_ context.Context, serverID, dbUser, password string) error {
	f.rotateDBServerID = serverID
	f.rotateDBUser = dbUser
	f.rotateDBPassword = password
	return nil
}

type renameCallCtx struct {
	deadline    time.Time
	hasDeadline bool
	err         error
}

func (f *fakeRouter) RenameServerOnNode(ctx context.Context, nodeID, oldID, newID string) error {
	dl, ok := ctx.Deadline()
	f.renameCtxs = append(f.renameCtxs, renameCallCtx{deadline: dl, hasDeadline: ok, err: ctx.Err()})
	f.renames = append(f.renames, nodeID+":"+oldID+"->"+newID)
	if f.onRename != nil {
		f.onRename()
	}
	n := len(f.renames)
	if n <= len(f.renameErrs) {
		return f.renameErrs[n-1]
	}
	if f.renameErr != nil && n == 1 {
		return f.renameErr
	}
	return nil
}

// fakeBackupStore satisfies BackupStore for tests. mu guards the mutable
// slices: the detached-snapshot tests (Task 3) write from a background
// goroutine (CreateBackup's now-detached CreateAndRecordBackup call) while
// the test goroutine polls via rows(), so plain slice access would race.
// Pre-existing single-goroutine tests still set `list` via struct literal
// before any call runs — that stays safe without the lock.
type fakeBackupStore struct {
	mu       sync.Mutex
	inserted []backup.Backup
	list     []backup.Backup
	deleted  []string
	pins     int   // SetBackupPinned writes that changed a row
	pinErr   error // SetBackupPinned's answer when set

	// onList, onDelete and onPin, when set, run at the start of every
	// ListBackups, DeleteBackup and SetBackupPinned, outside the fake's lock:
	// the Keep tests look at what else holds from inside a read or a write.
	onList   func(serverID string)
	onDelete func(id string)
	onPin    func(serverID string)
}

// newFakeBackupStore returns an empty fakeBackupStore, ready to record
// concurrent InsertBackup calls.
func newFakeBackupStore() *fakeBackupStore {
	return &fakeBackupStore{}
}

func (f *fakeBackupStore) InsertBackup(_ context.Context, b backup.Backup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inserted = append(f.inserted, b)
	return nil
}

// ListBackups returns the union of the pre-seeded `list` (tests that set it
// via struct literal to simulate rows already in the DB before the call under
// test runs) and `inserted` (rows written during the test through
// InsertBackup), filtered to serverID, deduped by ID (first occurrence wins —
// `list` is checked first, matching a real store where a pre-existing row and
// a same-ID insert are the same row), excluding anything in `deleted`, and
// sorted newest-first per the BackupStore contract.
//
// Before the orphan-adoption sweep (backupadopt_test.go), this returned bare
// `f.list` and ignored `inserted` entirely — every existing caller either
// never called InsertBackup then ListBackups in the same test, or (the prune
// tests below) pre-populated `list` with the POST-insert state by hand to
// compensate. The adoption sweep is the first caller that must see its own
// InsertBackup calls reflected back, so the fake now behaves like the real
// store instead of like a fixed fixture.
func (f *fakeBackupStore) ListBackups(ctx context.Context, serverID string) ([]backup.Backup, error) {
	if f.onList != nil {
		f.onList(serverID)
	}
	// An ended context fails the read, as pgx does: a caller that goes on
	// with a context it already cancelled must not pass here unseen.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	deleted := make(map[string]bool, len(f.deleted))
	for _, id := range f.deleted {
		deleted[id] = true
	}
	seen := make(map[string]bool)
	var out []backup.Backup
	for _, src := range [][]backup.Backup{f.list, f.inserted} {
		for _, b := range src {
			if b.ServerID != serverID || deleted[b.ID] || seen[b.ID] {
				continue
			}
			seen[b.ID] = true
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}
func (f *fakeBackupStore) DeleteBackup(ctx context.Context, id string) error {
	if f.onDelete != nil {
		f.onDelete(id)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	return nil
}

// SetBackupPinned sets PinnedAt on serverID's row id wherever the fake holds
// it (Keep, R-N4 B9) — backup.ErrNotFound when it holds none, deleted or
// another server's, as the store answers.
func (f *fakeBackupStore) SetBackupPinned(ctx context.Context, serverID, id string, at *time.Time) error {
	if f.onPin != nil {
		f.onPin(serverID)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pinErr != nil {
		return f.pinErr
	}
	for _, d := range f.deleted {
		if d == id {
			return backup.ErrNotFound
		}
	}
	found := false
	for _, rows := range [][]backup.Backup{f.list, f.inserted} {
		for i := range rows {
			if rows[i].ID == id && rows[i].ServerID == serverID {
				rows[i].PinnedAt = at
				found = true
			}
		}
	}
	if !found {
		return backup.ErrNotFound
	}
	f.pins++
	return nil
}

// rows returns the inserted backups for serverID, filtered from `inserted`
// (test helper for the detached-snapshot regression test, Task 3: the row
// lands asynchronously after the RPC has already returned to its — possibly
// cancelled — caller, so assertions must poll the store rather than read the
// RPC's own return value).
func (f *fakeBackupStore) rows(serverID string) []backup.Backup {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []backup.Backup
	for _, b := range f.inserted {
		if b.ServerID == serverID {
			out = append(out, b)
		}
	}
	return out
}

// fakeApiKeys is an in-memory implementation of the ApiKeys interface for tests.
type fakeApiKeys struct {
	keys       []store.ApiKey
	nextID     int
	lastScopes []string // captured from the most recent CreateApiKey call
	lastSecret string   // the secret returned by the most recent CreateApiKey call
	forceErr   error    // if non-nil, CreateApiKey returns this error immediately
}

func (f *fakeApiKeys) CreateApiKey(_ context.Context, accountID, name string, scopes []string) (id, secret, prefix string, err error) {
	if f.forceErr != nil {
		return "", "", "", f.forceErr
	}
	f.nextID++
	id = "key-" + name
	secret = "ttk_fakesecret_" + name
	prefix = secret[:12]
	f.lastScopes = scopes
	f.lastSecret = secret
	f.keys = append(f.keys, store.ApiKey{ID: id, AccountID: accountID, Name: name, Prefix: prefix, Scopes: scopes})
	return id, secret, prefix, nil
}

func (f *fakeApiKeys) ListApiKeys(_ context.Context, accountID string) ([]store.ApiKey, error) {
	var out []store.ApiKey
	for _, k := range f.keys {
		if k.AccountID == accountID {
			out = append(out, k)
		}
	}
	return out, nil
}

func (f *fakeApiKeys) RevokeApiKey(_ context.Context, accountID, id string) error {
	for i, k := range f.keys {
		if k.ID == id && k.AccountID == accountID {
			f.keys[i].Revoked = true
			return nil
		}
	}
	return store.ErrApiKeyNotFound
}

func TestServiceCreateGetStartStop(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	ctl := &fakeCtl{}
	fr := &fakeRouter{}
	// Funded wallet so StartServer clears the balance gate (ADR-0020).
	svc := NewService(fc, ctl, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	ctx := ownerCtx("acme")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25575", AccountId: "acme", RamMb: 2048}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetServer(ctx, &pb.GetServerRequest{Id: "s1"})
	if err != nil || got.Hostname != "a.host" {
		t.Fatalf("get: %+v %v", got, err)
	}
	if got.AccountId != "acme" || got.RamMb != 2048 {
		t.Fatalf("toPB dropped account/ram: account=%q ram=%d", got.AccountId, got.RamMb)
	}
	if _, err := svc.StartServer(ctx, &pb.StartServerRequest{Id: "s1"}); err != nil || fr.started != "s1" {
		t.Fatalf("start: started=%q err=%v", fr.started, err)
	}
	if _, err := svc.StopServer(ctx, &pb.StopServerRequest{Id: "s1"}); err != nil || fr.stopped != "s1" {
		t.Fatalf("stop: stopped=%q err=%v", fr.stopped, err)
	}
	if fr.stoppedBlocking != "" {
		t.Fatalf("stop: want async-only submit, blocking Hibernate was also called: %q", fr.stoppedBlocking)
	}
	if _, err := svc.GetServer(ctx, &pb.GetServerRequest{Id: "missing"}); status.Code(err) != codes.NotFound {
		t.Fatalf("get missing: want NotFound, got %v", err)
	}
	if _, err := svc.StartServer(ctx, &pb.StartServerRequest{Id: "missing"}); status.Code(err) != codes.NotFound {
		t.Fatalf("start missing: want NotFound, got %v", err)
	}
	if _, err := svc.StopServer(ctx, &pb.StopServerRequest{Id: "missing"}); status.Code(err) != codes.NotFound {
		t.Fatalf("stop missing: want NotFound, got %v", err)
	}
	if _, err := svc.DeleteServer(ctx, &pb.DeleteServerRequest{Id: "missing"}); status.Code(err) != codes.NotFound {
		t.Fatalf("delete missing: want NotFound, got %v", err)
	}
}

func TestCreateServerProvisions(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fp := &fakeProv{}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, fp, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	ctx := ownerCtx("a")
	got, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, AccountId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	// Provision now goes through the router (not s.prov.Provision directly).
	if fr.provisioned != "s1" || got.Addr != "127.0.0.1:25600" {
		t.Fatalf("provisioned=%q addr=%q", fr.provisioned, got.Addr)
	}
	// The in-flight port reservation must be released once the addr is committed
	// (it is now covered by future `used` snapshots).
	// router.Provision returned "127.0.0.1:25600", so HostPort = 25600.
	if len(fp.releasedPorts) != 1 || fp.releasedPorts[0] != 25600 {
		t.Fatalf("releasedPorts = %v, want [25600]", fp.releasedPorts)
	}
}

// An empty container name must default to mc_<id>: Docker would otherwise
// assign a random name that Deprovision can never find again (orphan container).
func TestCreateServerDefaultsContainerName(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	got, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: "s1", Hostname: "h1", RamMb: 4096, AccountId: "a"})
	if err != nil || got.Container != "mc_s1" {
		t.Fatalf("container = %q err = %v (want mc_s1)", got.GetContainer(), err)
	}
}

func TestCreateServerTypeVersion(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("a")
	got, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h", Container: "mc_s1", RamMb: 4096, Type: "PURPUR", Version: "1.21.1", AccountId: "a"})
	if err != nil || got.Type != "PURPUR" || got.Version != "1.21.1" {
		t.Fatalf("create: %+v %v", got, err)
	}
	// invalid type -> InvalidArgument
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s2", Hostname: "h2", Container: "mc_s2", RamMb: 4096, Type: "BEDROCK", AccountId: "a"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid type code = %v", status.Code(err))
	}
}

// VELOCITY (ADR-0050, network-of-servers phase 1a) is a proxy core, not a
// mod-loader — validServerTypes must accept it and the type must round-trip
// to the store like any other core.
func TestCreateServerVelocity(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("a")
	got, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h", Container: "mc_s1", RamMb: 2048, Type: "VELOCITY", AccountId: "a"})
	if err != nil || got.Type != "VELOCITY" {
		t.Fatalf("create velocity: %+v %v", got, err)
	}
}

// VELOCITY is not modded, so the 4096MB modded-RAM floor does not apply to
// it — but nothing else on the CreateServer path enforces any RAM minimum
// for a paid, non-modded, non-free server either (grep confirms the only
// RamMb gates are the modded floor, the free-tier fixed 2048, and the
// account/tier ceilings). Left alone, a 512MB VELOCITY request would reach
// provision.proxyHeapMB(512, DefaultMemoryMB=512), which floors the JVM heap
// at 512 — equal to the container's cgroup memory limit, the ADR-0040 OOM
// class, the moment the proxy started. errProxyRAM closes that hole here,
// before the request ever reaches provisioning.
func TestCreateServerVelocityRejectsLowRAM(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h", Container: "mc_s1", RamMb: 512, Type: "VELOCITY", AccountId: "a"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("512MB velocity code = %v, want InvalidArgument", status.Code(err))
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("rejected create must not persist a server row")
	}
}

// PUMPKIN is a hidden server type (task-4, pumpkin-community-server): valid
// for provisioning, but creatable only by an allowlisted account. Without
// this gate the type would leak into the public REST/CLI/MCP surface and the
// generated OpenAPI schema the moment it's added to validServerTypes.
func TestCreateServerPumpkinRequiresAllowlist(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetExperimentalTypes(map[string][]string{"PUMPKIN": {"acc-internal"}})

	_, err := svc.CreateServer(ownerCtx("acc-other"), &pb.CreateServerRequest{
		Id: "pk1", Hostname: "h", Container: "mc_pk1", RamMb: 4096, Type: "PUMPKIN", AccountId: "acc-other",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument for a non-allowlisted account", err)
	}
}

func TestCreateServerPumpkinAllowedForListedAccount(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetExperimentalTypes(map[string][]string{"PUMPKIN": {"acc-internal"}})

	got, err := svc.CreateServer(ownerCtx("acc-internal"), &pb.CreateServerRequest{
		Id: "pk1", Hostname: "h", Container: "mc_pk1", RamMb: 4096, Type: "PUMPKIN", AccountId: "acc-internal",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got.Type != "PUMPKIN" {
		t.Fatalf("type = %q, want PUMPKIN", got.Type)
	}
}

// An empty/unset allowlist must close the type to everyone: a forgotten
// config entry should never silently open an experimental type to the world.
func TestCreateServerPumpkinClosedByDefault(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	_, err := svc.CreateServer(ownerCtx("acc-internal"), &pb.CreateServerRequest{
		Id: "pk1", Hostname: "h", Container: "mc_pk1", RamMb: 4096, Type: "PUMPKIN", AccountId: "acc-internal",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument when no allowlist is configured", err)
	}
}

// New servers on any JVM core are stamped with the v2 perf preset, including
// modpacks (they resolve to a JVM loader — FABRIC via fakeCatalog here —
// unlike under v1, which excluded every modpack outright). A non-JVM core
// (PUMPKIN) gets no stamp at all — perf-preset-v2 design.
func TestCreateServerStampsPerfPreset(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetExperimentalTypes(map[string][]string{"PUMPKIN": {"a"}})
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Type: "PAPER", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	if got := fc.m["s1"].PerfPreset; got != provision.PresetV2 {
		t.Fatalf("PAPER PerfPreset = %q, want %q", got, provision.PresetV2)
	}
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s2", Hostname: "h2", Container: "mc_s2", RamMb: 8192, ModpackPlatform: "MODRINTH", ModpackRef: "adrenaline", ModpackVersion: "v1", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	if got := fc.m["s2"].PerfPreset; got != provision.PresetV2 {
		t.Fatalf("modpack (FABRIC loader) PerfPreset = %q, want %q", got, provision.PresetV2)
	}
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s3", Hostname: "h3", Container: "mc_s3", RamMb: 4096, Type: "PUMPKIN", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	if got := fc.m["s3"].PerfPreset; got != "" {
		t.Fatalf("PUMPKIN PerfPreset = %q, want ''", got)
	}
}

// Новый сервер рождается с дефолтами пресета, а явно запрошенное значение их
// перекрывает. Второе важнее первого: клиент, который в форме создания выбрал
// simulation-distance 12, должен получить 12, а не наш дефолт.
func TestCreateServerAppliesPresetPropsAndRespectsRequest(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Type: "FABRIC", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	got := fc.m["s1"].Properties
	if got["simulation-distance"] != "6" || got["sync-chunk-writes"] != "false" {
		t.Fatalf("дефолты пресета не применились: %v", got)
	}
	if _, ok := got["view-distance"]; ok {
		t.Errorf("view-distance выставлен, а не должен: %v", got)
	}

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s2", Hostname: "h2", Container: "mc_s2", RamMb: 4096, Type: "FABRIC", AccountId: "a",
		Properties: map[string]string{"simulation-distance": "12"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := fc.m["s2"].Properties["simulation-distance"]; got != "12" {
		t.Fatalf("явный выбор клиента перезатёрт дефолтом: simulation-distance = %q, want 12", got)
	}
	if got := fc.m["s2"].Properties["sync-chunk-writes"]; got != "false" {
		t.Fatalf("остальные дефолты должны остаться: sync-chunk-writes = %q", got)
	}
}

// PUMPKIN — не JVM: ни стампа, ни пропсов. Properties несёт явный ключ, а не
// пусто: PresetProps("") возвращает nil, и только заполненный r.Properties
// заставляет мёрж-цикл реально писать в props — иначе тест не отличает
// «nil-guard снят» от «в него никто не пишет» (mutation-проверка задачи 4).
func TestCreateServerLeavesPumpkinAlone(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetExperimentalTypes(map[string][]string{"PUMPKIN": {"a"}})
	if _, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "p1", Hostname: "hp", Container: "mc_p1", RamMb: 4096, Type: "PUMPKIN", AccountId: "a",
		Properties: map[string]string{"simulation-distance": "8"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := fc.m["p1"].PerfPreset; got != "" {
		t.Errorf("PUMPKIN PerfPreset = %q, want empty", got)
	}
	// Explicit request value still lands — CreateServer merges r.Properties
	// regardless of type, it's the PRESET half that must stay out.
	if got := fc.m["p1"].Properties["simulation-distance"]; got != "8" {
		t.Errorf("явное значение не сохранилось: simulation-distance = %q, want 8", got)
	}
	if got, ok := fc.m["p1"].Properties["sync-chunk-writes"]; ok {
		t.Errorf("PUMPKIN получил пропсы пресета: sync-chunk-writes = %q", got)
	}
}

func TestCreateServerRejectsTraversalID(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fp := &fakeProv{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, fp, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("a")
	// A traversal id would escape filepath.Join(dataRoot, id) in provision/backup.
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "../evil", Hostname: "h", Container: "c", RamMb: 4096, AccountId: "a"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("traversal id: want InvalidArgument, got %v", err)
	}
	// Nothing should have been persisted or provisioned.
	if _, ok := fc.m["../evil"]; ok {
		t.Fatal("traversal id was persisted")
	}
	if fp.provisioned != "" {
		t.Fatalf("traversal id was provisioned: %q", fp.provisioned)
	}
	// A normal id still succeeds.
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h", Container: "c", RamMb: 4096, AccountId: "a"}); err != nil {
		t.Fatalf("normal id: %v", err)
	}
}

// TestCreateServerRejectsMixedCaseID verifies the hostname-case-insensitivity
// fix's follow-on gate (final-review finding 1): byHost keys are now
// case-folded (registry.hostKey / clustersvc.hostKey), so two ids differing
// only by case would collide on one join hostname and start clobbering each
// other's proxy route. A mixed-case or all-caps id must be refused with
// InvalidArgument before anything is persisted or provisioned — not silently
// lower-cased, which would hand the caller back a server whose id is not the
// one they asked for.
func TestCreateServerRejectsMixedCaseID(t *testing.T) {
	cases := []string{"Cedarffa", "CEDARFFA", "myServer"}
	for _, id := range cases {
		t.Run(id, func(t *testing.T) {
			fc := &fakeCache{m: map[string]store.Server{}}
			fp := &fakeProv{}
			svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, fp, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
			ctx := ownerCtx("a")
			if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: id, Hostname: "h", Container: "c", RamMb: 4096, AccountId: "a"}); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("mixed-case id %q: want InvalidArgument, got %v", id, err)
			}
			if _, ok := fc.m[id]; ok {
				t.Fatalf("mixed-case id %q was persisted", id)
			}
			if fp.provisioned != "" {
				t.Fatalf("mixed-case id %q was provisioned: %q", id, fp.provisioned)
			}
		})
	}
}

// TestCreateServerAllowsLowerCaseID is the no-regression counterpart to
// TestCreateServerRejectsMixedCaseID: an already-lower-case id must still
// succeed.
func TestCreateServerAllowsLowerCaseID(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "cedarffa", Hostname: "h", Container: "c", RamMb: 4096, AccountId: "a"}); err != nil {
		t.Fatalf("lower-case id: %v", err)
	}
	if _, ok := fc.m["cedarffa"]; !ok {
		t.Fatal("lower-case id was not persisted")
	}
}

// TestCreateServerRejectsMixedCaseLegacyHostname covers the second path into
// byHost the finding called out: with regionlessEnabled off (the default)
// and a node that has no PublicHost, CreateServer falls back to the
// client-supplied r.Hostname verbatim (see TestCreateServerPublicHostFallback
// for the same setup without a mixed-case hostname). That value must be
// refused the same way when it is not already lower-case, so the legacy/dev
// path cannot mint a mixed-case hostname either.
func TestCreateServerRejectsMixedCaseLegacyHostname(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: ""}, // no public_host -> legacy falls to r.Hostname
	})
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "Legacy.Host", Name: "test", Region: "na",
		RamMb: 2048, AccountId: "a",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("mixed-case r.Hostname: want InvalidArgument, got %v", err)
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("mixed-case r.Hostname was persisted")
	}
}

// Fix-round 1 review finding (Task 4): PresetProps(v2) is non-empty for
// almost every JVM create now, so SetServerProperties runs on nearly every
// call instead of only when the client sent explicit Properties. A transient
// store error there must not leave an orphan server row behind — mirrors
// TestCreateServerRollsBackOnProvisionFailure below, same rollback contract.
func TestCreateServerRollsBackOnSetPropertiesFailure(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}, setPropsErr: errors.New("db unavailable")}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	if _, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Type: "FABRIC", AccountId: "a"}); err == nil {
		t.Fatal("expected error on SetServerProperties failure")
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("record not rolled back after SetServerProperties failure")
	}
}

func TestCreateServerRollsBackOnProvisionFailure(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fp := &fakeProv{}
	fr := &fakeRouter{failProvision: true}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, fp, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	if _, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, AccountId: "a"}); err == nil {
		t.Fatal("expected error on provision failure")
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("record not rolled back after provision failure")
	}
}

// A CF modpack create on a node without CF_API_KEY must surface as
// FailedPrecondition (HTTP 400 via the gateway) with a message the panel can
// recognize — not a generic Internal that the panel mislabels "name is taken".
// The error arrives two ways: a gRPC status from a remote agent, or the raw
// wrapped sentinel from the in-process local node.
func TestCreateServerCurseForgeDisabledMapsToFailedPrecondition(t *testing.T) {
	cases := map[string]error{
		"remote status":  status.Errorf(codes.FailedPrecondition, "provision s1: %v", provision.ErrCurseForgeDisabled),
		"local sentinel": fmt.Errorf("spec s1: %w", provision.ErrCurseForgeDisabled),
	}
	for name, provErr := range cases {
		t.Run(name, func(t *testing.T) {
			fc := &fakeCache{m: map[string]store.Server{}}
			fr := &fakeRouter{provisionErr: provErr}
			// cfEnabled: the CONTROL box has CF_API_KEY (catalog resolves fine);
			// the failure comes from the provisioning NODE missing the key.
			svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, &fakeCatalog{cfEnabled: true}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
			_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, AccountId: "a", ModpackPlatform: "CURSEFORGE", ModpackRef: "adrenaline", ModpackVersion: "v1"})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("code = %v (err %v), want FailedPrecondition", status.Code(err), err)
			}
			if msg := status.Convert(err).Message(); !strings.Contains(msg, "modpack") {
				t.Errorf("message should name the modpack rail for the panel, got %q", msg)
			}
			if _, ok := fc.m["s1"]; ok {
				t.Fatal("record not rolled back after CF-disabled provision failure")
			}
		})
	}
}

// A duplicate server id (name collision) must map to AlreadyExists (HTTP 409),
// so the panel can say "name is taken" ONLY when the name is actually taken.
func TestCreateServerDuplicateIDMapsToAlreadyExists(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}, createErr: store.ErrDuplicateID}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, AccountId: "a"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("code = %v (err %v), want AlreadyExists", status.Code(err), err)
	}
}

// A per-account override raises the cap for one account without weakening
// ADR-0020's global anti-abuse default for everyone else. A multi-region
// server network eats 4 of the global 5 slots (task-9 brief), so the account
// that owns it needs a point raise, not a global default hike.
func TestPerAccountServerCapOverridesConfig(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{count: 5, maxServers: map[string]int32{"acc-net": 8}}
	svc, _ := newGateSvc(fc, fb, &fakeCtl{}, 5, 0, nil)
	ctx := ownerCtx("acc-net")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s6", Hostname: "h6", Container: "mc_s6", RamMb: 2048, AccountId: "acc-net"}); err != nil {
		t.Fatalf("6th server under an 8-server override: %v", err)
	}
	if _, ok := fc.m["s6"]; !ok {
		t.Fatal("server not created despite the override")
	}
}

// The override is per-account: an account with no override entry still faces
// the global config default even though the fake's global count would allow
// it (the count is shared in fakeBilling, but the limit check runs first).
func TestPerAccountServerCapWithoutOverrideUsesConfig(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{count: 5, maxServers: map[string]int32{"acc-net": 8}}
	svc, _ := newGateSvc(fc, fb, &fakeCtl{}, 5, 0, nil)
	ctx := ownerCtx("acc-other")

	_, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s6", Hostname: "h6", Container: "mc_s6", RamMb: 2048, AccountId: "acc-other"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("no override, at global cap: want ResourceExhausted, got %v", err)
	}
}

// Create and delete must run under the per-server lifecycle lock so a
// reconciler tick cannot interleave with a half-created/half-deleted server
// (it would reprovision a container the API is about to create or remove).
func TestCreateDeleteRunUnderServerLock(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	ctl := &fakeCtl{}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("acme")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h", Container: "mc_s1", RamMb: 2048, AccountId: "acme"}); err != nil {
		t.Fatal(err)
	}
	if len(ctl.locked) != 1 || ctl.locked[0] != "s1" {
		t.Fatalf("create locked = %v, want [s1]", ctl.locked)
	}
	if _, err := svc.DeleteServer(ctx, &pb.DeleteServerRequest{Id: "s1"}); err != nil {
		t.Fatal(err)
	}
	if len(ctl.locked) != 2 || ctl.locked[1] != "s1" {
		t.Fatalf("delete locked = %v, want [s1 s1]", ctl.locked)
	}
	// An invalid create (bad type) must fail BEFORE taking the lock.
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s2", Hostname: "h2", Container: "c2", RamMb: 2048, Type: "BEDROCK"}); err == nil {
		t.Fatal("expected invalid type error")
	}
	if len(ctl.locked) != 2 {
		t.Fatalf("validation failure took the lock: %v", ctl.locked)
	}
}

type fakeStartup struct {
	p  startup.Progress
	ok bool
}

func (f fakeStartup) Get(_ string) (startup.Progress, bool) { return f.p, f.ok }

func TestGetServerCarriesStartupProgress(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetStartupCache(fakeStartup{p: startup.Progress{Phase: "generating_world", Percent: 53}, ok: true})
	ctx := ownerCtx("acme")

	// seed s1 in state "starting"
	fc.m["s1"] = store.Server{ID: "s1", State: "starting", AccountID: "acme"}

	out, err := svc.GetServer(ctx, &pb.GetServerRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.StartupPhase != "generating_world" || out.StartupPercent != 53 {
		t.Fatalf("startup = {%q, %d}, want {\"generating_world\", 53}", out.StartupPhase, out.StartupPercent)
	}

	// seed s2 in state "running" — startup fields must be empty/zero
	fc.m["s2"] = store.Server{ID: "s2", State: "running", AccountID: "acme"}

	out2, err := svc.GetServer(ctx, &pb.GetServerRequest{Id: "s2"})
	if err != nil {
		t.Fatal(err)
	}
	if out2.StartupPhase != "" || out2.StartupPercent != 0 {
		t.Fatalf("running server must have empty startup, got {%q, %d}", out2.StartupPhase, out2.StartupPercent)
	}
}

// TestCreateServerAssignsNodeAndHostname verifies that CreateServer:
//   - picks the active node for the requested region,
//   - sets NodeID on the stored server,
//   - builds hostname = <slug(name)>.<node.PublicHost> when PublicHost != "".
func TestCreateServerAssignsNodeAndHostname(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: "na.truetick.gg"},
	})
	ctx := ownerCtx("acct-1")

	resp, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Name: "myserver", Region: "na", RamMb: 2048,
		Type: "PAPER", Version: "1.21", AccountId: "acct-1",
	})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if resp.Hostname != "myserver.na.truetick.gg" {
		t.Fatalf("hostname = %q, want myserver.na.truetick.gg", resp.Hostname)
	}
	// NodeID must be persisted in the cache row.
	stored, ok := fc.m["s1"]
	if !ok {
		t.Fatal("server not in cache")
	}
	if stored.NodeID != "na-1" {
		t.Fatalf("NodeID = %q, want na-1", stored.NodeID)
	}
}

// TestPickNodeForCreateBurstAware verifies burst-node placement (multi-node
// region spec §2.3 / strategy W2, task 5): burst nodes are overflow-only —
// paid create prefers baseline (spread by least provisioned RAM) whenever a
// baseline node exists in the region; only when every node in the pool is
// burst does it pick the most-provisioned ("packed") burst node so the rest
// stay empty for auto-drain.
func TestPickNodeForCreateBurstAware(t *testing.T) {
	svc, _ := newAlertSvc()
	fb := svc.billing.(*fakeBilling)
	fb.ramByNode = map[string]int64{"na-1": 30000, "na-burst-1": 100, "na-burst-2": 8000}
	nodes := []store.Node{
		{ID: "na-burst-1", Region: "na", State: "active", Role: "burst"},
		{ID: "na-1", Region: "na", State: "active", Role: "baseline"},
		{ID: "na-burst-2", Region: "na", State: "active", Role: "burst"},
	}

	got, err := svc.pickNodeForCreate(context.Background(), nodes, "metered")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "na-1" {
		t.Fatalf("baseline must win while present, got %s", got.ID)
	}

	// Only burst: packed = the largest provisioned RAM (fullest wins).
	onlyBurst := []store.Node{nodes[0], nodes[2]}
	got, err = svc.pickNodeForCreate(context.Background(), onlyBurst, "metered")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "na-burst-2" {
		t.Fatalf("packed among burst must pick fullest, got %s", got.ID)
	}
}

// TestCreateServerUnknownRegion verifies that an unknown or unavailable region
// returns FailedPrecondition.
func TestCreateServerUnknownRegion(t *testing.T) {
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: "na.truetick.gg"},
	})
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Name: "x", Region: "eu", RamMb: 2048, AccountId: "a",
	})
	if got := status.Code(err); got != codes.FailedPrecondition {
		t.Fatalf("unknown region: want FailedPrecondition, got %v", got)
	}
}

// TestCreateServerRegionDefaultNA verifies that an empty region defaults to "na".
func TestCreateServerRegionDefaultNA(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: "na.truetick.gg"},
	})
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Name: "test", RamMb: 2048, AccountId: "a",
		// Region intentionally omitted — must default to "na".
	})
	if err != nil {
		t.Fatalf("empty region defaulting to na: %v", err)
	}
}

// TestCreateServerPublicHostFallback verifies that when a node has no PublicHost,
// the hostname falls back to r.Hostname (legacy behaviour). Region-less hostnames
// keep this path intact: with regionlessEnabled off — the default, and the state
// until DNS management is fully configured — CreateServer reproduces the
// pre-feature derivation exactly. Only the enabled path derives <id>.<domain>.
func TestCreateServerPublicHostFallback(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: ""}, // no public_host
	})
	resp, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "legacy.host", Name: "test", Region: "na",
		RamMb: 2048, AccountId: "a",
	})
	if err != nil {
		t.Fatalf("fallback hostname: %v", err)
	}
	if resp.Hostname != "legacy.host" {
		t.Fatalf("hostname = %q, want legacy.host", resp.Hostname)
	}
}

// TestCreateServerRegionLessHostname verifies the region-less primary
// hostname ("<id>.<domain>") is stored as Hostname, the legacy per-node form
// ("<localpart>.<node.PublicHost>") is stored as the sole HostnameAliases
// entry, and the primary name is best-effort upserted to the node's public IP
// via the wired clouddns.Client.
func TestCreateServerRegionLessHostname(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")
	svc.SetRegionlessHostnames(true)
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", PublicHost: "eu.truetick.gg", PublicIP: "5.6.7.8"},
	})

	resp, err := svc.CreateServer(ownerCtx("acc1"), &pb.CreateServerRequest{
		Id: "mybest", AccountId: "acc1", RamMb: 4096, Type: "PAPER", Region: "eu",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	srv, ok := fc.m["mybest"]
	if !ok {
		t.Fatal("server not found in cache")
	}
	if srv.Hostname != "mybest.truetick.gg" {
		t.Fatalf("primary hostname = %q, want mybest.truetick.gg", srv.Hostname)
	}
	if len(srv.HostnameAliases) != 1 || srv.HostnameAliases[0] != "mybest.eu.truetick.gg" {
		t.Fatalf("aliases = %+v, want [mybest.eu.truetick.gg]", srv.HostnameAliases)
	}
	if dns.Records["mybest.truetick.gg"] != "5.6.7.8" {
		t.Fatalf("DNS not upserted to node IP: %+v", dns.Records)
	}
	_ = resp
}

// TestCreateServerReservedLabelRejected verifies that a server id colliding
// with a reserved apex first-label (IsReservedLabel) is rejected with
// InvalidArgument before any store/DNS side effect.
func TestCreateServerReservedLabelRejected(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetCloudDNS(clouddns.NewFake(clouddns.MarkerFor("truetick.gg")))
	svc.SetDomain("truetick.gg")
	svc.SetRegionlessHostnames(true)
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: "na.truetick.gg", PublicIP: "1.2.3.4"},
	})
	_, err := svc.CreateServer(ownerCtx("acc1"), &pb.CreateServerRequest{
		Id: "api", AccountId: "acc1", RamMb: 4096, Type: "PAPER", Region: "na",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("reserved id must be rejected with InvalidArgument, got %v", err)
	}
	if _, ok := fc.m["api"]; ok {
		t.Fatal("reserved-id create must not persist a server row")
	}
}

// TestCreateServerSucceedsWhenDNSFails verifies the best-effort UpsertA never
// blocks create: a DNS client that fails every call must not stop the server
// from being created with its correct region-less hostname.
func TestCreateServerSucceedsWhenDNSFails(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	dns.FailAll = true
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")
	svc.SetRegionlessHostnames(true)
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: "na.truetick.gg", PublicIP: "1.2.3.4"},
	})
	if _, err := svc.CreateServer(ownerCtx("acc1"), &pb.CreateServerRequest{
		Id: "resilient", AccountId: "acc1", RamMb: 4096, Type: "PAPER", Region: "na",
	}); err != nil {
		t.Fatalf("create must succeed despite DNS failure: %v", err)
	}
	srv, ok := fc.m["resilient"]
	if !ok {
		t.Fatal("server not found in cache")
	}
	if srv.Hostname != "resilient.truetick.gg" {
		t.Fatalf("hostname = %q, want resilient.truetick.gg", srv.Hostname)
	}
}

// TestDeleteServerRemovesDNS verifies that deleting a server best-effort
// removes its primary region-less DNS record ("<id>.<domain>") via the wired
// clouddns.Client, mirroring the CreateServer upsert from Task 5.
func TestDeleteServerRemovesDNS(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")
	svc.SetRegionlessHostnames(true)
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: "na.truetick.gg", PublicIP: "1.2.3.4"},
	})

	if _, err := svc.CreateServer(ownerCtx("acc1"), &pb.CreateServerRequest{
		Id: "gone", AccountId: "acc1", RamMb: 4096, Type: "PAPER", Region: "na",
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, ok := dns.Records["gone.truetick.gg"]; !ok {
		t.Fatal("precondition: DNS record must exist after create")
	}

	if _, err := svc.DeleteServer(ownerCtx("acc1"), &pb.DeleteServerRequest{Id: "gone"}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok := dns.Records["gone.truetick.gg"]; ok {
		t.Fatal("DNS record not removed on delete")
	}
	if len(dns.Deletes) == 0 || dns.Deletes[len(dns.Deletes)-1] != "gone.truetick.gg" {
		t.Fatalf("DeleteA not called for primary: %+v", dns.Deletes)
	}
}

// TestCreateServerLegacyFormWhenRegionlessDisabled verifies the Task 11
// hardening: even with a domain set AND a (fake, non-Noop) DNS client wired,
// CreateServer must keep the legacy per-node hostname and create NO DNS
// record when SetRegionlessHostnames(false) (the default) — i.e. the primary
// address form only switches to <id>.<domain> when DNS management is fully
// configured. Without this gate, a server on a non-home-node (EU/NA-2) would
// show a region-less address that resolves via the apex wildcard to the
// WRONG box, because no A-record backs it.
func TestCreateServerLegacyFormWhenRegionlessDisabled(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")      // apex domain configured...
	svc.SetRegionlessHostnames(false) // ...but region-less addressing NOT enabled
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", PublicHost: "eu.truetick.gg", PublicIP: "5.6.7.8"},
	})

	if _, err := svc.CreateServer(ownerCtx("acc1"), &pb.CreateServerRequest{
		Id: "notrouted", AccountId: "acc1", RamMb: 4096, Type: "PAPER", Region: "eu",
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	srv, ok := fc.m["notrouted"]
	if !ok {
		t.Fatal("server not found in cache")
	}
	if srv.Hostname != "notrouted.eu.truetick.gg" {
		t.Fatalf("hostname = %q, want legacy form notrouted.eu.truetick.gg", srv.Hostname)
	}
	if len(srv.HostnameAliases) != 0 {
		t.Fatalf("aliases = %+v, want none (legacy IS the primary, no alias)", srv.HostnameAliases)
	}
	if len(dns.Upserts) != 0 {
		t.Fatalf("no DNS record should be created when region-less addressing is disabled: %+v", dns.Upserts)
	}
}

// TestStartServerRoutesToRouter verifies that StartServer delegates to router.StartAsync.
func TestStartServerRoutesToRouter(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "hibernated"},
	}}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	if fr.started != "s1" {
		t.Fatalf("router.started = %q, want s1", fr.started)
	}
}

// probeFunc is a BuildProbe made from a func, so a test can swap the vendor's
// answer between calls. Both interface methods delegate to the same func:
// tests in this file exercise LatestFresh (the requestBuildUpdateIfVendorUp
// gate), tests in files_test.go exercise Latest (the GetServerBuild display
// path), and neither needs the two to diverge — a fake has no cache to be
// warm or stale, so "the vendor answers X" or "the vendor is down" means the
// same thing regardless of which method the code under test happens to call.
type probeFunc func(ctx context.Context, typ, version string) (string, bool)

func (f probeFunc) Latest(ctx context.Context, typ, version string) (string, bool) {
	return f(ctx, typ, version)
}

func (f probeFunc) LatestFresh(ctx context.Context, typ, version string) (string, bool) {
	return f(ctx, typ, version)
}

// TestStartServerOpensBuildWindowOnlyWhenVendorAnswers verifies the Task 4
// wiring: an owner-initiated start may take the networked install path — but
// ONLY when LatestFresh's OWN fetch just answered. When it didn't (vendor down,
// or merely a fetch that didn't land in this call) we must not open the
// window, so the boot falls back to the on-disk jar and the owner's start
// still works. That is the fail-open property, and it comes from ordering
// plus LatestFresh's no-cache-shortcut contract, not from a retry
// (2026-07-16: fill.papermc.io outage blocked a paying customer's wake
// twice). probeFunc has no cache of its own, so ("", false) below models
// LatestFresh's OWN fetch failing directly — it is not standing in for a mere
// cache miss the way it would be if this exercised Latest's cache-and-
// fallback behavior instead (see mcbuilds.Service.Latest vs .LatestFresh).
func TestStartServerOpensBuildWindowOnlyWhenVendorAnswers(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", RamMB: 4096},
	}}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)

	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "132", true
	}))
	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if len(fc.buildUpdates) != 1 {
		t.Fatalf("vendor answered: want the update window opened, got %v", fc.buildUpdates)
	}

	fc.buildUpdates = nil
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "", false // LatestFresh's own fetch fails — exactly the 2026-07-16 case, and NOT masked by a warm cache the way Latest would be
	}))
	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start must still succeed while the vendor is down: %v", err)
	}
	if len(fc.buildUpdates) != 0 {
		t.Fatalf("vendor down: opening the window would send the boot to a dead API, got %v", fc.buildUpdates)
	}
}

// TestStartServerWithoutProbeNeverOpensBuildWindow verifies a nil probe (the
// zero value — SetBuildProbe never called, e.g. an older deployment or a test
// that doesn't wire one) behaves like "vendor unknown": never open the window.
func TestStartServerWithoutProbeNeverOpensBuildWindow(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", RamMB: 4096},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if len(fc.buildUpdates) != 0 {
		t.Fatalf("want no window without a probe, got %v", fc.buildUpdates)
	}
}

// TestStartServerOverQuotaNeverOpensBuildWindow verifies the ordering
// constraint at the gate that IS checked before the marker is set: when the
// wallet is empty (a gate refusing the start) the window must never open,
// even though the vendor is reachable. Without this, a rejected owner-start
// would still leave a live window for the next unrelated start (e.g. a
// player's wake) within the 2-minute box.
func TestStartServerRefusedGateNeverOpensBuildWindow(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", RamMB: 4096},
	}}
	// walletPos defaults to false: WalletPositive gate refuses the start before
	// requestBuildUpdateIfVendorUp is ever reached.
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "132", true
	}))
	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err == nil {
		t.Fatal("expected the empty-wallet gate to refuse the start")
	}
	if len(fc.buildUpdates) != 0 {
		t.Fatalf("gate refused the start: want no window opened, got %v", fc.buildUpdates)
	}
}

// TestStartServerRouterRefusalClearsBuildWindow is the Task 4 review finding:
// the marker is set at the API layer, after every gate checked THERE — but
// router.StartAsync funnels into lifecycle.controller.admit(), which checks
// its OWN gates (over-quota, node capacity, spend-cap, ...) for the first time
// in the request, synchronously, and returns their error to StartAsync's
// caller before any boot happens. Those admit() gates are transient (disk
// sweep clears over-quota, node capacity frees as other servers idle out), so
// if the marker is left open, a LATER unrelated start within the 2-minute
// window (e.g. a player's wake) would consume it and take the networked
// install path — exactly the vendor dependency this whole branch removes.
// Probe answers (window opens) AND the router refuses the start: the marker
// must end up cleared, and the RPC must still return the gate's proper error.
func TestStartServerRouterRefusalClearsBuildWindow(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", RamMB: 4096},
	}}
	fr := &fakeRouter{startErr: lifecycle.ErrOverQuota}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "132", true
	}))

	_, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"})
	if err == nil {
		t.Fatal("expected the over-quota gate to refuse the start")
	}
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition (over-quota mapped), got %v", err)
	}
	if len(fc.buildUpdates) != 1 {
		t.Fatalf("vendor answered: want the window opened first, got %v", fc.buildUpdates)
	}
	if len(fc.buildUpdatesCleared) != 1 || fc.buildUpdatesCleared[0] != "s1" {
		t.Fatalf("router refused the start: want the just-opened window cleared, got %v", fc.buildUpdatesCleared)
	}
	if fc.m["s1"].BuildUpdateRequestedAt != nil {
		t.Fatal("marker must be nil after the clear — no boot happened, so it must not survive the 2-minute window")
	}
}

// TestStartServerRouterSuccessKeepsBuildWindow is the success-path mirror of
// TestStartServerRouterRefusalClearsBuildWindow: when the router call actually
// succeeds, the marker must NOT be cleared — provision.installedFor reads it
// synchronously inside that same call, so this boot needs it to still be
// there.
func TestStartServerRouterSuccessKeepsBuildWindow(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", RamMB: 4096},
	}}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "132", true
	}))

	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if len(fc.buildUpdatesCleared) != 0 {
		t.Fatalf("start succeeded: want the window left open for the boot, got cleared %v", fc.buildUpdatesCleared)
	}
	if fc.m["s1"].BuildUpdateRequestedAt == nil {
		t.Fatal("marker must still be set — the boot that just happened needs it")
	}
}

// TestRestartServerOpensBuildWindowOnlyWhenVendorAnswers mirrors the Start
// test for RestartServer, which the brief wires the same way: after
// RestartServer's own gates (running-state check, frozen precheck) and
// immediately before router.Restart.
func TestRestartServerOpensBuildWindowOnlyWhenVendorAnswers(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "running", RamMB: 4096},
	}}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)

	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "132", true
	}))
	if _, err := svc.RestartServer(ownerCtx("a"), &pb.RestartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if len(fc.buildUpdates) != 1 {
		t.Fatalf("vendor answered: want the update window opened, got %v", fc.buildUpdates)
	}

	fc.buildUpdates = nil
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "", false
	}))
	if _, err := svc.RestartServer(ownerCtx("a"), &pb.RestartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("restart must still succeed while the vendor is down: %v", err)
	}
	if len(fc.buildUpdates) != 0 {
		t.Fatalf("vendor down: opening the window would send the boot to a dead API, got %v", fc.buildUpdates)
	}
}

// TestRestartServerRouterRefusalClearsBuildWindow mirrors
// TestStartServerRouterRefusalClearsBuildWindow for RestartServer: the marker
// is set right before router.Restart, but router.Restart internally re-runs
// admit()'s full transient-gate cascade (Hibernate+StartAsync) and can refuse
// after the marker is already open. Uses ErrNodeAtCapacity — a different named
// errors.Is branch than the Start test's ErrOverQuota — so the placement is
// proven independent of which specific gate fires.
func TestRestartServerRouterRefusalClearsBuildWindow(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "running", RamMB: 4096},
	}}
	fr := &fakeRouter{restartErr: lifecycle.ErrNodeAtCapacity}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "132", true
	}))

	_, err := svc.RestartServer(ownerCtx("a"), &pb.RestartServerRequest{Id: "s1"})
	if err == nil {
		t.Fatal("expected the node-at-capacity gate to refuse the restart")
	}
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want ResourceExhausted (node-at-capacity mapped), got %v", err)
	}
	if len(fc.buildUpdates) != 1 {
		t.Fatalf("vendor answered: want the window opened first, got %v", fc.buildUpdates)
	}
	if len(fc.buildUpdatesCleared) != 1 || fc.buildUpdatesCleared[0] != "s1" {
		t.Fatalf("router refused the restart: want the just-opened window cleared, got %v", fc.buildUpdatesCleared)
	}
	if fc.m["s1"].BuildUpdateRequestedAt != nil {
		t.Fatal("marker must be nil after the clear")
	}
}

// TestCreateServerSetAddrFailureDeprovisionsThroughRouter verifies that when
// provision succeeds but the subsequent SetAddr fails, the rollback calls
// router.Deprovision (not the local s.prov.Deprovision), so a server on a
// remote node (NodeID "eu-1") is correctly deprovisioned on that node.
func TestCreateServerSetAddrFailureDeprovisionsThroughRouter(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}, failSetAddr: true}
	fp := &fakeProv{}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, fp, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	// Simulate a server assigned to a remote node so the distinction matters.
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", PublicHost: "eu.truetick.gg"},
	})
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Name: "test", Region: "eu", RamMb: 2048, AccountId: "a",
	})
	if err == nil {
		t.Fatal("expected error when SetAddr fails")
	}
	// The rollback must have gone through the router, not the local provisioner.
	if fr.deprovisioned != "s1" {
		t.Fatalf("router.deprovisioned = %q, want s1", fr.deprovisioned)
	}
	if fp.deprovisioned != "" {
		t.Fatalf("local prov.deprovisioned = %q, want empty (must not be called)", fp.deprovisioned)
	}
}

// TestDeleteServerDeprovisionsThroughRouter verifies that DeleteServer calls
// router.Deprovision (not the local s.prov.Deprovision) so servers on remote
// nodes are cleanly removed.
func TestDeleteServerDeprovisionsThroughRouter(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "hibernated", NodeID: "eu-1"},
	}}
	fp := &fakeProv{}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, fp, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	if _, err := svc.DeleteServer(ownerCtx("a"), &pb.DeleteServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	if fr.deprovisioned != "s1" {
		t.Fatalf("router.deprovisioned = %q, want s1", fr.deprovisioned)
	}
	if fp.deprovisioned != "" {
		t.Fatalf("local prov.deprovisioned = %q, want empty (must not be called)", fp.deprovisioned)
	}
}

// TestDeleteServerInvokesOnServerDeletedHook verifies that DeleteServer fires the
// onServerDeleted callback (wired via SetOnServerDeleted) with the correct server
// ID. This is the hook used in main.go to compose mon.Forget + statsCache.Delete.
func TestDeleteServerInvokesOnServerDeletedHook(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "hibernated"},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	var gotID string
	svc.SetOnServerDeleted(func(id string) { gotID = id })

	if _, err := svc.DeleteServer(ownerCtx("a"), &pb.DeleteServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	if gotID != "s1" {
		t.Fatalf("onServerDeleted called with %q, want s1", gotID)
	}
}

// TestStopServerRoutesToRouter verifies that StopServer delegates to
// router.HibernateAsync (the panel-facing non-blocking submit, Task 6), never
// the blocking Hibernate.
func TestStopServerRoutesToRouter(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "running"},
	}}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	if _, err := svc.StopServer(ownerCtx("a"), &pb.StopServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("StopServer: %v", err)
	}
	if fr.stopped != "s1" {
		t.Fatalf("router.stopped = %q, want s1", fr.stopped)
	}
	if fr.stoppedBlocking != "" {
		t.Fatalf("router.stoppedBlocking = %q, want empty (blocking Hibernate must not be called)", fr.stoppedBlocking)
	}
}

// TestStopAndRestartUseAsyncRouter is Task 6's RED test: the panel-facing
// power RPCs must submit through the async router methods — the blocking
// Hibernate/Restart calls freeze the panel tab for the full 30s
// container-stop grace (user complaint 2026-07-23: "can't do 2 buttons
// without refreshing").
func TestStopAndRestartUseAsyncRouter(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "running"},
	}}
	fr := &fakeRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	ctx := ownerCtx("a")

	if _, err := svc.StopServer(ctx, &pb.StopServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("StopServer: %v", err)
	}
	if fr.stopped != "s1" || fr.stoppedBlocking != "" {
		t.Fatalf("stop: async=%q blocking=%q — want async-only", fr.stopped, fr.stoppedBlocking)
	}
	if _, err := svc.RestartServer(ctx, &pb.RestartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("RestartServer: %v", err)
	}
	if fr.restarted != "s1" || fr.restartedBlocking != "" {
		t.Fatalf("restart: async=%q blocking=%q — want async-only", fr.restarted, fr.restartedBlocking)
	}
}

func TestToPBRunsDiagOnStartError(t *testing.T) {
	svc := &Service{}
	out := svc.toPB(context.Background(), store.Server{
		ID: "s1", State: "start_failed", Type: "fabric", Version: "1.21",
		StartError: "Mod 'X' requires version 0.92.0 or later of fabric-api, which is missing!",
	})
	if out.StartError == "" {
		t.Fatal("start_error not passed through")
	}
	if out.StartErrorCode != "missing_dependency" {
		t.Fatalf("start_error_code = %q, want missing_dependency", out.StartErrorCode)
	}
	if out.StartErrorSummary == "" || out.StartErrorSuggestion == "" {
		t.Fatal("summary/suggestion empty")
	}
}

func TestToPBEmptyStartErrorYieldsEmptyDiag(t *testing.T) {
	// A hibernated server now runs toPB through ownerMoveTarget's
	// migrateCapacityGate (owner-move-on-capacity-refusal, task 4), which
	// calls svc.router.CapacityForNode — a bare &Service{} leaves that nil and
	// panics. A bare &fakeRouter{} (capacityOK defaults false) keeps this test
	// on the same "no move offered" outcome as before task 4 existed: the
	// gate answers "capacity unavailable" instead of a real snapshot, and
	// ownerMoveTarget falls through to its s.mover == nil check (also unset
	// here) and returns "" — this test cares about start-error diag only.
	out := (&Service{router: &fakeRouter{}}).toPB(context.Background(), store.Server{ID: "s1", State: "hibernated"})
	if out.StartErrorCode != "" || out.StartErrorSummary != "" {
		t.Fatalf("expected empty diag, got code=%q summary=%q", out.StartErrorCode, out.StartErrorSummary)
	}
}
