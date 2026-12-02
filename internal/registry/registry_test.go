package registry

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// memStore is an in-memory fake of the store dependency.
type memStore struct {
	m map[string]store.Server
	// networkProxyByNode backs NetworkProxyForNode: network id -> node id ->
	// proxy server id on that node (multi-region networks, Task 5).
	networkProxyByNode map[string]map[string]string
	failSetServerNode  bool // TestSetServerNodeKeepsCacheOnStoreError: force SetServerNode to fail
	failGetServer      bool // TestSetServerNodeFlipAppliedWhenVerifyReadFails: force the post-write re-read to fail
	// failSetServerNetwork forces the store-level SetServerNetwork WRITE to
	// fail (TestSetServerNetworkKeepsCacheOnWriteError, task 14 review
	// fix-round 1) — distinct from failGetServer, which forces only the
	// verify-READ that follows a successful write.
	failSetServerNetwork bool
	// networkAuthModes backs NetworkAuthMode: network id -> auth mode
	// (network-config-ownership Task 6).
	networkAuthModes map[string]string
	// domains backs the custom-domains store methods, keyed by domain (the
	// real table's PRIMARY KEY, which is what makes AddServerDomain's
	// conflict detection fleet-wide rather than per-server).
	domains map[string]store.ServerDomain
	// refuseRelease makes ReleaseNameHold answer "not released" (the hold's
	// server was renamed away, or the hold is no longer expired).
	refuseRelease bool
}

func (s *memStore) ListServers(_ context.Context) ([]store.Server, error) {
	out := []store.Server{}
	for _, v := range s.m {
		out = append(out, v)
	}
	return out, nil
}
func (s *memStore) ListServersByAccount(_ context.Context, accountID string) ([]store.Server, error) {
	out := []store.Server{}
	for _, v := range s.m {
		if v.AccountID == accountID {
			out = append(out, v)
		}
	}
	return out, nil
}
func (s *memStore) GetServer(_ context.Context, id string) (store.Server, error) {
	if s.failGetServer {
		return store.Server{}, errors.New("get server failed")
	}
	v, ok := s.m[id]
	if !ok {
		return store.Server{}, errors.New("no rows")
	}
	return v, nil
}
func (s *memStore) CreateServer(_ context.Context, srv store.Server) (store.Server, error) {
	srv.State = "hibernated"
	s.m[srv.ID] = srv
	return srv, nil
}
func (s *memStore) DeleteServer(_ context.Context, id string) (int64, error) {
	delete(s.m, id)
	return 1, nil
}
func (s *memStore) SetServerState(_ context.Context, id, st string) (store.Server, error) {
	v := s.m[id]
	v.State = st
	if st == "running" && v.BakedAt == nil {
		now := time.Now()
		v.BakedAt = &now
	}
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetServerAddr(_ context.Context, id, addr string) (store.Server, error) {
	v := s.m[id]
	v.Addr = addr
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetServerPlan(_ context.Context, id, plan string) (store.Server, error) {
	v := s.m[id]
	v.Plan = plan
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetServerRam(_ context.Context, id string, ramMb int) (store.Server, error) {
	v := s.m[id]
	v.RamMB = ramMb
	s.m[id] = v
	return v, nil
}
func (s *memStore) ResizeServerWithCharge(_ context.Context, eventID, note, accountID, serverID string, micros, listMicros int64, ramMb int) (store.Server, error) {
	v := s.m[serverID]
	v.RamMB = ramMb
	s.m[serverID] = v
	return v, nil
}
func (s *memStore) SetServerAlertWebhook(_ context.Context, id, url string) (store.Server, error) {
	v := s.m[id]
	v.AlertWebhookURL = url
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetServerMotd(_ context.Context, id, motd string) (store.Server, error) {
	v := s.m[id]
	v.Motd = motd
	s.m[id] = v
	return v, nil
}
func (s *memStore) UpdateServerHostname(_ context.Context, id, hostname string, aliases []string) (store.Server, error) {
	v := s.m[id]
	v.Hostname = hostname
	v.HostnameAliases = aliases
	s.m[id] = v
	// The real store.Store.UpdateServerHostname returns toServer(r) straight
	// from the UPDATE...RETURNING row, which never carries CustomDomains — a
	// computed join over server_domains, not a real column; only
	// GetServer/ListServers attach it (store.go). Returning v verbatim here
	// (with CustomDomains still set from s.m[id]) would silently hide I2
	// (whole-branch review): Cache.UpdateHostname is required to re-read via
	// GetServer BEFORE indexing, and a fake that already hands back
	// CustomDomains on THIS call could never catch a regression that skips
	// that re-read. Strip it from the RETURNED copy only — s.m[id]'s own
	// CustomDomains (and GetServer's next read of it) stay untouched.
	ret := v
	ret.CustomDomains = nil
	return ret, nil
}

// RenameServer mirrors the real store.Store.RenameServer's row re-key
// (ADR-0083) closely enough for the cache tests: it moves the row from
// OldID to NewID in s.m, AND — mirroring the server_domains_server_id_fkey
// ON UPDATE CASCADE FK (migration 0079) — re-keys any s.domains entry whose
// ServerID was OldID to NewID, so a subsequent GetServer(NewID) (Cache.
// RenameServer's post-commit re-read, same reason UpdateHostname re-reads)
// sees the custom domain under the new id exactly like the real join would.
func (s *memStore) RenameServer(_ context.Context, p store.RenameParams) (store.Server, error) {
	v, ok := s.m[p.OldID]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	delete(s.m, p.OldID)
	aliases := store.RenamedAliases(v, p.NewHostname)
	v.ID, v.Hostname, v.Container, v.HostnameAliases = p.NewID, p.NewHostname, "mc_"+p.NewID, aliases
	s.m[p.NewID] = v
	for domain, d := range s.domains {
		if d.ServerID == p.OldID {
			d.ServerID = p.NewID
			s.domains[domain] = d
		}
	}
	return v, nil
}

// ReleaseNameHold mirrors store.Store.ReleaseNameHold closely enough for the
// cache: an absent server (or refuseRelease) releases nothing; otherwise the
// aliases whose first label is name go. Like the real one it returns the row
// WITHOUT CustomDomains, so a cache that indexes it directly (instead of
// re-reading) loses the domain's host key.
func (s *memStore) ReleaseNameHold(_ context.Context, name, serverID string) (bool, store.Server, error) {
	v, ok := s.m[serverID]
	if !ok || s.refuseRelease {
		return false, store.Server{}, nil
	}
	keep, _ := store.SplitAliasesByLabel(v.HostnameAliases, name)
	v.HostnameAliases = keep
	s.m[serverID] = v
	ret := v
	ret.CustomDomains = nil
	return true, ret, nil
}
func (s *memStore) SetServerProperties(_ context.Context, id string, props map[string]string, idleTimeoutMinutes int) (store.Server, error) {
	v := s.m[id]
	v.Properties = props
	v.IdleTimeoutMinutes = idleTimeoutMinutes
	s.m[id] = v
	return v, nil
}

// PatchServerProperties mirrors the store's key-level UPDATE on the in-memory
// row: a fresh map, clear removed, set written over it, idle only when given.
func (s *memStore) PatchServerProperties(_ context.Context, id string, set map[string]string, clear []string, idleTimeoutMinutes *int) (store.Server, error) {
	v := s.m[id]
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
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetServerTypeVersion(_ context.Context, id, typ, version string) (store.Server, error) {
	v := s.m[id]
	v.Type = typ
	v.Version = version
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetQuotaExceeded(_ context.Context, id string, exceeded bool) error {
	v := s.m[id]
	v.QuotaExceeded = exceeded
	s.m[id] = v
	return nil
}
func (s *memStore) SetServerDiskQuota(_ context.Context, id string, mb int64) (store.Server, error) {
	v := s.m[id]
	v.DiskQuotaMB = mb
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetServerDiskUsage(_ context.Context, id string, mb int64) error {
	v := s.m[id]
	v.DiskUsageMB = &mb
	s.m[id] = v
	return nil
}
func (s *memStore) SetServerSftp(_ context.Context, id string, enabled bool, passwordHash string) (store.Server, error) {
	v := s.m[id]
	v.SftpEnabled = enabled
	v.SftpPasswordHash = passwordHash
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetWakeOnJoin(_ context.Context, id string, enabled bool) (store.Server, error) {
	v := s.m[id]
	v.WakeOnJoin = enabled
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetBedrockCrossplay(_ context.Context, id string, enabled bool) (store.Server, error) {
	v := s.m[id]
	v.BedrockCrossplay = enabled
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetServerNode(_ context.Context, id, nodeID string) error {
	if s.failSetServerNode {
		return errors.New("set server node failed")
	}
	v := s.m[id]
	v.NodeID = nodeID
	s.m[id] = v
	return nil
}
func (s *memStore) RequestBuildUpdate(_ context.Context, id string) (store.Server, error) {
	v := s.m[id]
	now := time.Now()
	v.BuildUpdateRequestedAt = &now
	s.m[id] = v
	return v, nil
}
func (s *memStore) ClearBuildUpdate(_ context.Context, id string) (store.Server, error) {
	v := s.m[id]
	v.BuildUpdateRequestedAt = nil
	s.m[id] = v
	return v, nil
}
func (s *memStore) SetPublicStatus(_ context.Context, id string, enabled, showAddress bool, slug string) (store.Server, error) {
	v := s.m[id]
	v.PublicStatusEnabled = enabled
	v.PublicShowAddress = showAddress
	v.PublicSlug = slug
	s.m[id] = v
	return v, nil
}
func (s *memStore) GetServerByPublicSlug(_ context.Context, slug string) (store.Server, error) {
	for _, v := range s.m {
		if v.PublicSlug == slug && slug != "" {
			return v, nil
		}
	}
	return store.Server{}, errors.New("not found")
}

// Server-networks (ADR-0050; task-6 fix wave I1). memStore models no
// server_networks rows at all (registry-level tests exercise cache mechanics
// — the write-through + repush plumbing — not network-row ownership, which
// is covered at the store and api-package levels). DeleteNetworkCascade here
// always "deletes" (returns 1) and detaches every server carrying networkID,
// mirroring DetachAllFromNetwork below.
func (s *memStore) SetServerNetwork(_ context.Context, id, networkID string, publicJoinDisabled bool) error {
	if s.failSetServerNetwork {
		return errors.New("set server network failed")
	}
	v, ok := s.m[id]
	if !ok {
		return errors.New("not found")
	}
	v.NetworkID = networkID
	v.PublicJoinDisabled = publicJoinDisabled
	if networkID == "" {
		// Mirrors the real SetServerNetwork query's CASE clause (task-2,
		// migration 0054): detaching releases the allocated port back to the
		// pool.
		v.NetworkPort = 0
	}
	s.m[id] = v
	return nil
}
func (s *memStore) DetachAllFromNetwork(_ context.Context, networkID string) ([]string, error) {
	var ids []string
	for id, v := range s.m {
		if v.NetworkID == networkID {
			v.NetworkID = ""
			v.PublicJoinDisabled = false
			v.NetworkPort = 0
			s.m[id] = v
			ids = append(ids, id)
		}
	}
	return ids, nil
}
func (s *memStore) DeleteNetworkCascade(_ context.Context, id, _ string) (int64, []string, error) {
	ids, _ := s.DetachAllFromNetwork(context.Background(), id)
	return 1, ids, nil
}

// NetworkProxyForNode mirrors store.Store.NetworkProxyForNode: looks up
// s.networkProxyByNode (set directly by tests that need it) and returns ""
// with a nil error when the network has no proxy on nodeID — matching the
// real query's ":many, LIMIT 1, zero rows is not an error" behavior, not
// the old anchor lookup's pgx.ErrNoRows.
func (s *memStore) NetworkProxyForNode(_ context.Context, networkID, nodeID string) (string, error) {
	return s.networkProxyByNode[networkID][nodeID], nil
}

// BackendsOnNode mirrors store.Store.BackendsOnNode's predicate: every
// non-VELOCITY member of networkID whose node_id is nodeID, ordered by id
// (network-config-ownership Task 3, same technique as fakeNetworks.BackendsOnNode
// in internal/api/networks_test.go).
func (s *memStore) BackendsOnNode(_ context.Context, networkID, nodeID string) ([]string, error) {
	var out []string
	for id, v := range s.m {
		if v.Type != "VELOCITY" && v.NetworkID == networkID && v.NodeID == nodeID {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// NetworkAuthMode mirrors store.Store.NetworkAuthMode: looks up
// s.networkAuthModes (set directly by a test that needs it), "" default —
// same not-exercised-by-default convention NetworkProxyForNode/
// BackendsOnNode already use above (network-config-ownership Task 6).
func (s *memStore) NetworkAuthMode(_ context.Context, networkID string) (string, error) {
	return s.networkAuthModes[networkID], nil
}

// ListNetworkProxies mirrors store.Store.ListNetworkProxies: every VELOCITY
// member of networkID, on any node, ordered by id. Cache.repushNetworkProxies
// is its only caller here (whole-branch review C4).
func (s *memStore) ListNetworkProxies(_ context.Context, networkID string) ([]string, error) {
	var out []string
	for id, v := range s.m {
		if v.Type == "VELOCITY" && v.NetworkID == networkID {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// AttachServerToNetwork mirrors store.Store.AttachServerToNetwork's
// contract (task-3, ADR-0050 phase 1b): allocates the lowest free port in
// [portFrom,portTo] not already used by any server in s.m (mirrors
// production's global partial unique index, migration 0054) and writes it
// onto the target server alongside network_id/public_join_disabled. Returns
// store.ErrNetworkPortsExhausted when the range is fully used.
func (s *memStore) AttachServerToNetwork(_ context.Context, id, networkID string, private bool, portFrom, portTo int) (int, error) {
	v, ok := s.m[id]
	if !ok {
		return 0, errors.New("not found")
	}
	used := map[int]bool{}
	for _, o := range s.m {
		if o.NetworkPort > 0 {
			used[o.NetworkPort] = true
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
	s.m[id] = v
	return port, nil
}

// SetExternalBackend mirrors store.Store.SetExternalBackend's contract
// (external-backend-port work, Task 1): allocates the lowest free port in
// [portFrom,portTo] not already used by any server's external_backend_port in
// s.m (mirrors production's global partial unique index, migration 0056 —
// including, like the real UsedExternalBackendPorts query, the target
// server's OWN current port, so it is not self-excluded), or clears it on
// disable. Returns store.ErrExternalPortsExhausted when the range is fully
// used.
func (s *memStore) SetExternalBackend(_ context.Context, id string, enable bool, portFrom, portTo int) (int, error) {
	v, ok := s.m[id]
	if !ok {
		return 0, errors.New("not found")
	}
	if !enable {
		v.ExternalBackendPort = 0
		s.m[id] = v
		return 0, nil
	}
	used := map[int]bool{}
	for _, o := range s.m {
		if o.ExternalBackendPort > 0 {
			used[o.ExternalBackendPort] = true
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
		return 0, store.ErrExternalPortsExhausted
	}
	v.ExternalBackendPort = port
	s.m[id] = v
	return port, nil
}

// Extra-port methods for memStore (extra-ports feature).
// Ports are stored on the store.Server.Ports slice so GetServer returns them.
func (s *memStore) AddServerPort(_ context.Context, p store.ServerPort) error {
	v := s.m[p.ServerID]
	v.Ports = append(v.Ports, p)
	s.m[p.ServerID] = v
	return nil
}
func (s *memStore) DeleteServerPort(_ context.Context, id string, slot int) (int64, error) {
	v, ok := s.m[id]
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
	s.m[id] = v
	return n, nil
}
func (s *memStore) CountServerPorts(_ context.Context, id string) (int64, error) {
	return int64(len(s.m[id].Ports)), nil
}
func (s *memStore) ListServerPorts(_ context.Context, id string) ([]store.ServerPort, error) {
	return s.m[id].Ports, nil
}

// Custom domains (spec 2026-09-08-custom-domains-design.md). memStore.GetServer
// returns s.m[id] verbatim (no computed enrichment the way the real store's
// GetServer folds verifiedDomains(domains) into CustomDomains), so these
// mutators maintain v.CustomDomains directly — mirroring exactly what
// store.Store would hand back on the next read.
func (s *memStore) AddServerDomain(_ context.Context, d store.ServerDomain) (store.ServerDomain, error) {
	if s.domains == nil {
		s.domains = map[string]store.ServerDomain{}
	}
	if _, ok := s.domains[d.Domain]; ok {
		return store.ServerDomain{}, store.ErrDomainTaken
	}
	s.domains[d.Domain] = d
	return d, nil
}

func (s *memStore) RemoveServerDomain(_ context.Context, serverID, domain string) error {
	d, ok := s.domains[domain]
	if !ok || d.ServerID != serverID {
		return nil // mirrors the real DELETE ... WHERE server_id=$1 AND domain=$2 (no-op)
	}
	delete(s.domains, domain)
	v := s.m[serverID]
	v.CustomDomains = removeDomain(v.CustomDomains, domain)
	s.m[serverID] = v
	return nil
}

// SetServerDomainState mirrors the real store's WHERE domain=$1 AND
// server_id=$4 guard (task 6 review, finding 2): a caller passing a
// serverID that no longer matches the row's actual owner (a release/
// re-claim race) gets a silent no-op, exactly like the real query matching
// zero rows.
func (s *memStore) SetServerDomainState(_ context.Context, domain, serverID, state, lastError string) error {
	d, ok := s.domains[domain]
	if !ok || d.ServerID != serverID {
		return nil
	}
	d.State = state
	d.LastError = lastError
	s.domains[domain] = d
	v := s.m[d.ServerID]
	if state == store.DomainVerified {
		if !containsDomain(v.CustomDomains, domain) {
			v.CustomDomains = append(v.CustomDomains, domain)
		}
	} else {
		v.CustomDomains = removeDomain(v.CustomDomains, domain)
	}
	s.m[d.ServerID] = v
	return nil
}

func (s *memStore) ListServerDomains(_ context.Context, serverID string) ([]store.ServerDomain, error) {
	var out []store.ServerDomain
	for _, d := range s.domains {
		if d.ServerID == serverID {
			out = append(out, d)
		}
	}
	return out, nil
}

func (s *memStore) CountServerDomains(_ context.Context, serverID string) (int64, error) {
	n := int64(0)
	for _, d := range s.domains {
		if d.ServerID == serverID {
			n++
		}
	}
	return n, nil
}

// ListAllServerDomains backs the Task 6 re-verification sweep
// (internal/api's ReconcileDomains) — every claimed domain fleet-wide, not
// scoped to one server.
func (s *memStore) ListAllServerDomains(_ context.Context) ([]store.ServerDomain, error) {
	out := make([]store.ServerDomain, 0, len(s.domains))
	for _, d := range s.domains {
		out = append(out, d)
	}
	return out, nil
}

func removeDomain(list []string, domain string) []string {
	out := list[:0]
	for _, d := range list {
		if d != domain {
			out = append(out, d)
		}
	}
	return out
}

func containsDomain(list []string, domain string) bool {
	for _, d := range list {
		if d == domain {
			return true
		}
	}
	return false
}

// Public-status enrichment (SEO Phase 1b, Task 3): memStore tracks no
// player-sample/event history, so these honestly report "no data" — the
// registry-level tests exercise cache mechanics, not enrichment content
// (that's covered in internal/api's fakeCache-backed tests).
func (s *memStore) PeakPlayersSince(_ context.Context, id string, since time.Time) (int32, error) {
	return 0, nil
}
func (s *memStore) ListServerEventsSince(_ context.Context, id string, since time.Time) ([]store.ServerEvent, error) {
	return nil, nil
}
func (s *memStore) LastEventBefore(_ context.Context, id string, before time.Time) (store.ServerEvent, bool, error) {
	return store.ServerEvent{}, false, nil
}

// countStore counts ListServers calls to prove GetServer is a point lookup.
type countStore struct {
	memStore
	listCalls int
}

func (s *countStore) ListServers(ctx context.Context) ([]store.Server, error) {
	s.listCalls++
	return s.memStore.ListServers(ctx)
}

// TestGetServerIsPointLookup proves Cache.GetServer reads a single row via the
// store's point query instead of scanning the full ListServers result on every
// server-scoped RPC (ownServer's hot path, #6).
func TestGetServerIsPointLookup(t *testing.T) {
	ctx := context.Background()
	ms := &countStore{memStore: memStore{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1", State: "hibernated"},
	}}}
	c, err := New(ctx, &ms.memStore) // New seeds from ListServers once...
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// ...but the Cache holds the seed store, not the counter. Rebind to count.
	c.st = ms
	before := ms.listCalls

	srv, ok := c.GetServer(ctx, "s1")
	if !ok || srv.ID != "s1" {
		t.Fatalf("GetServer = %+v, %v; want s1, true", srv, ok)
	}
	if ms.listCalls != before {
		t.Fatalf("GetServer triggered %d ListServers call(s); want a point lookup", ms.listCalls-before)
	}

	if _, ok := c.GetServer(ctx, "missing"); ok {
		t.Fatal("GetServer(missing) = true; want false")
	}
}

// SetQuotaExceeded must write through to the store and refresh the cached
// Backend.QuotaExceeded flag so the start/bake gate sees it immediately
// (mirrors SetServerPlan write-through; closes the staleness window).
func TestSetQuotaExceededWritesThrough(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateServer(ctx, store.Server{ID: "s1", Hostname: "h1", Container: "mc_s1"}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Get("s1"); rec.QuotaExceeded {
		t.Fatal("new server cached as quota-exceeded")
	}
	if err := c.SetQuotaExceeded(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if !ms.m["s1"].QuotaExceeded {
		t.Fatal("store not written through: quota_exceeded still false")
	}
	if rec, _ := c.Get("s1"); !rec.QuotaExceeded {
		t.Fatal("cached QuotaExceeded not refreshed after SetQuotaExceeded(true)")
	}
	// clearing the flag must write through both layers too
	if err := c.SetQuotaExceeded(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if ms.m["s1"].QuotaExceeded {
		t.Fatal("store flag not cleared")
	}
	if rec, _ := c.Get("s1"); rec.QuotaExceeded {
		t.Fatal("cached QuotaExceeded not cleared")
	}
}

// SetServerTypeVersion must write through to the store and refresh the cached
// Modded flag (the only Backend field derived from the core type) — mirrors
// TestPlanCarriedThroughCache.
func TestTypeVersionCarriedThroughCache(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateServer(ctx, store.Server{ID: "s1", Hostname: "h1", Container: "mc_s1", Type: "PAPER", Version: "1.20.6"}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Get("s1"); rec.Modded {
		t.Fatal("PAPER server cached as modded")
	}
	r, err := c.SetServerTypeVersion(ctx, "s1", "FABRIC", "1.21.4")
	if err != nil {
		t.Fatal(err)
	}
	if r.Type != "FABRIC" || r.Version != "1.21.4" {
		t.Fatalf("returned row = %q %q, want FABRIC 1.21.4", r.Type, r.Version)
	}
	if ms.m["s1"].Type != "FABRIC" || ms.m["s1"].Version != "1.21.4" {
		t.Fatalf("store = %q %q, want FABRIC 1.21.4", ms.m["s1"].Type, ms.m["s1"].Version)
	}
	if rec, _ := c.Get("s1"); !rec.Modded {
		t.Fatal("cached Modded not refreshed after switching to FABRIC")
	}
	if b, ok := c.ResolveByID("s1"); !ok || b.ProxyProtoCapable {
		t.Fatal("ProxyProtoCapable must be false after switching PAPER→FABRIC")
	}
}

func TestCacheLoadsResolvesAndWritesThrough(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25575", State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if b, ok := c.Resolve("a.host"); !ok || b.ID != "s1" {
		t.Fatalf("resolve: %+v ok=%v", b, ok)
	}
	// write-through SetState (lifecycle.ServerStore)
	c.SetState("s1", lifecycle.StateRunning)
	if r, _ := c.Get("s1"); r.State != lifecycle.StateRunning {
		t.Fatalf("cache state = %v", r.State)
	}
	if ms.m["s1"].State != "running" {
		t.Fatalf("store not written through: %v", ms.m["s1"].State)
	}
	// the update must also be visible via the hostname path (both maps share one *Backend)
	if rb, _ := c.Resolve("a.host"); rb.State != lifecycle.StateRunning {
		t.Fatalf("state via Resolve not updated: %v", rb.State)
	}
	// create + delete
	if _, err := c.CreateServer(ctx, store.Server{ID: "s2", Hostname: "b.host", Container: "mc_s2", Addr: "127.0.0.1:25576"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Resolve("b.host"); !ok {
		t.Fatal("s2 not resolvable after create")
	}
	if err := c.DeleteServer(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Resolve("b.host"); ok {
		t.Fatal("s2 still resolvable after delete")
	}
}

func TestRunningAllocationAndSetAddr(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{}}
	c, _ := New(ctx, ms)
	if _, err := c.CreateServer(ctx, store.Server{ID: "s1", Hostname: "h1", Container: "mc_s1", RamMB: 4096}); err != nil {
		t.Fatal(err)
	}
	// hibernated by default -> 0 active
	if n, ram := c.RunningAllocation(); n != 0 || ram != 0 {
		t.Fatalf("alloc before running = %d/%d", n, ram)
	}
	c.SetState("s1", lifecycle.StateRunning)
	if n, ram := c.RunningAllocation(); n != 1 || ram != 4096 {
		t.Fatalf("alloc running = %d/%d, want 1/4096", n, ram)
	}
	if err := c.SetAddr(ctx, "s1", "127.0.0.1:25600"); err != nil {
		t.Fatal(err)
	}
	if b, _ := c.Get("s1"); b.Addr != "127.0.0.1:25600" {
		t.Fatalf("addr not set: %q", b.Addr)
	}
}

// failStateStore fails SetServerState; the cache must still update (anti-oversell:
// capacity accounting reads the cache, so the reservation must be reflected even
// when the store write transiently fails — the reconciler repairs DB drift).
type failStateStore struct{ memStore }

func (s *failStateStore) SetServerState(context.Context, string, string) (store.Server, error) {
	return store.Server{}, errors.New("store down")
}

// SetState must update the in-memory cache even when the store write fails, so
// capacity admission (RunningAllocation/RunningCPUs read the cache) sees the
// just-admitted server immediately. Otherwise a transient DB hiccup leaves the
// server counted as hibernated and a concurrent admit over-commits the node —
// the hidden CPU oversell the architecture forbids (anti-oversell invariant).
func TestSetStateUpdatesCacheEvenWhenStoreWriteFails(t *testing.T) {
	ctx := context.Background()
	ms := &failStateStore{memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25575", State: "hibernated", RamMB: 4096},
	}}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	c.SetState("s1", lifecycle.StateStarting)
	if r, _ := c.Get("s1"); r.State != lifecycle.StateStarting {
		t.Fatalf("cache not updated despite store error: %v (capacity accounting would miss the reservation)", r.State)
	}
	// the reservation must now show up in capacity accounting
	if n, ram := c.RunningAllocation(); n != 1 || ram != 4096 {
		t.Fatalf("RunningAllocation = %d/%d after admit, want 1/4096 (over-commit window open)", n, ram)
	}
	// The store write never landed — this must be visible so a caller
	// (Heartbeat's write-on-change comparison) can force a retry even when
	// the in-memory projection already matches the reported state.
	if !c.NeedsPersist("s1") {
		t.Fatal("NeedsPersist(s1) = false after a failed store write, want true")
	}
}

// onceFailStateStore fails the first SetServerState call for a given id, then
// succeeds on every call after — models a transient store hiccup that clears
// on retry (as opposed to failStateStore above, which fails forever).
type onceFailStateStore struct {
	memStore
	failedOnce map[string]bool
}

func (s *onceFailStateStore) SetServerState(ctx context.Context, id, st string) (store.Server, error) {
	if !s.failedOnce[id] {
		if s.failedOnce == nil {
			s.failedOnce = map[string]bool{}
		}
		s.failedOnce[id] = true
		return store.Server{}, errors.New("store down (transient)")
	}
	return s.memStore.SetServerState(ctx, id, st)
}

// TestNeedsPersistClearsOnceTheWriteLands verifies the other half of the
// write-on-change fix: NeedsPersist must go back to false once a subsequent
// SetState call actually reaches the store, so a caller stops force-retrying
// forever after the DB has genuinely caught up.
func TestNeedsPersistClearsOnceTheWriteLands(t *testing.T) {
	ctx := context.Background()
	ms := &onceFailStateStore{memStore: memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "a.host", Container: "mc_s1", State: "running", RamMB: 2048},
	}}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}

	c.SetState("s1", lifecycle.StateHibernated) // first write fails
	if !c.NeedsPersist("s1") {
		t.Fatal("NeedsPersist(s1) = false after the first (failed) write, want true")
	}

	c.SetState("s1", lifecycle.StateHibernated) // retry lands
	if c.NeedsPersist("s1") {
		t.Fatal("NeedsPersist(s1) = true after the write landed, want false")
	}
}

// TestRemoveClearsNeedsPersist verifies a needs-persist flag left by a failed
// SetState write does not outlive the server: Remove evicts byID/byHost but
// must also clear needsPersist, or a deleted id keeps an entry in that set
// for the process lifetime (internal/memwatch/memwatch.go:157-163 is the
// in-repo precedent for dropping such per-id state on delete).
func TestRemoveClearsNeedsPersist(t *testing.T) {
	ctx := context.Background()
	ms := &failStateStore{memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "a.host", Container: "mc_s1", State: "hibernated", RamMB: 2048},
	}}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}

	c.SetState("s1", lifecycle.StateRunning) // write fails, marks needs-persist
	if !c.NeedsPersist("s1") {
		t.Fatal("setup: NeedsPersist(s1) = false after a failed write, want true")
	}

	c.Remove("s1")
	if c.NeedsPersist("s1") {
		t.Fatal("NeedsPersist(s1) = true after Remove, want false (no DB row left to catch up)")
	}
}

func TestRunningAllocationCountsInstallingNotFailed(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "installing", RamMB: 4096},
		"s2": {ID: "s2", Hostname: "h2", Container: "mc_s2", State: "install_failed", RamMB: 4096},
		"s3": {ID: "s3", Hostname: "h3", Container: "mc_s3", State: "hibernated", RamMB: 4096},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	count, ramMB := c.RunningAllocation()
	if count != 1 || ramMB != 4096 {
		t.Errorf("RunningAllocation() = (%d, %d), want (1, 4096): installing counts, install_failed and hibernated don't", count, ramMB)
	}
}

func TestFromStoreModdedFlag(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s-modrinth": {ID: "s-modrinth", Hostname: "h1", Container: "mc_s1", State: "hibernated", Type: "PAPER", ModpackPlatform: "MODRINTH"},
		"s-forge":    {ID: "s-forge", Hostname: "h2", Container: "mc_s2", State: "hibernated", Type: "FORGE"},
		"s-neoforge": {ID: "s-neoforge", Hostname: "h3", Container: "mc_s3", State: "hibernated", Type: "NEOFORGE"},
		"s-fabric":   {ID: "s-fabric", Hostname: "h4", Container: "mc_s4", State: "hibernated", Type: "FABRIC"},
		"s-paper":    {ID: "s-paper", Hostname: "h5", Container: "mc_s5", State: "hibernated", Type: "PAPER"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s-modrinth", "s-forge", "s-neoforge", "s-fabric"} {
		rec, ok := c.Get(id)
		if !ok {
			t.Fatalf("%s not found", id)
		}
		if !rec.Modded {
			t.Errorf("%s: Modded = false, want true", id)
		}
	}
	rec, ok := c.Get("s-paper")
	if !ok {
		t.Fatal("s-paper not found")
	}
	if rec.Modded {
		t.Error("s-paper: Modded = true, want false (vanilla PAPER with no modpack)")
	}
}

func TestListReturnsAllServers(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"a": {ID: "a", Hostname: "a.local", Container: "mc_a", Addr: "127.0.0.1:25600", State: "running", RamMB: 2048},
		"b": {ID: "b", Hostname: "b.local", Container: "mc_b", Addr: "127.0.0.1:25601", State: "starting", RamMB: 4096},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	got := c.List()
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	byID := map[string]lifecycle.ServerRecord{}
	for _, r := range got {
		byID[r.ID] = r
	}
	if byID["b"].State != lifecycle.StateStarting || byID["b"].Container != "mc_b" || byID["b"].RamMB != 4096 {
		t.Fatalf("record b = %+v", byID["b"])
	}
}

// Plan must survive the CreateServer -> Get/List round-trip through the
// cache, and SetServerPlan must update both the store and the cached view.
func TestPlanCarriedThroughCache(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateServer(ctx, store.Server{ID: "s1", Hostname: "h1", Container: "mc_s1", Plan: "flat", AccountID: "acc-1"}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Get("s1"); rec.Plan != "flat" {
		t.Fatalf("Get plan = %q, want flat", rec.Plan)
	}
	// AccountID must also survive the round-trip (bake balance gate, ADR-0020).
	if rec, _ := c.Get("s1"); rec.AccountID != "acc-1" {
		t.Fatalf("Get accountID = %q, want acc-1", rec.AccountID)
	}
	var found, foundAccount bool
	for _, r := range c.List() {
		if r.ID == "s1" && r.Plan == "flat" {
			found = true
		}
		if r.ID == "s1" && r.AccountID == "acc-1" {
			foundAccount = true
		}
	}
	if !found {
		t.Fatal("List does not carry Plan")
	}
	if !foundAccount {
		t.Fatal("List does not carry AccountID")
	}
	// SetServerPlan writes through and refreshes the cached record.
	if _, err := c.SetServerPlan(ctx, "s1", "metered"); err != nil {
		t.Fatal(err)
	}
	if ms.m["s1"].Plan != "metered" {
		t.Fatalf("store plan = %q, want metered", ms.m["s1"].Plan)
	}
	if rec, _ := c.Get("s1"); rec.Plan != "metered" {
		t.Fatalf("cached plan after SetServerPlan = %q, want metered", rec.Plan)
	}
}

// QuotaExceeded must survive the store -> fromStore -> Get/List round-trip
// through the cache (the quota sweep sets it in the store; the start/bake gate
// reads it from the cached record). Mirrors TestPlanCarriedThroughCache; the
// flag has no setter on the cache, so we seed it in the store fake.
func TestQuotaExceededCarriedThroughCache(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", QuotaExceeded: true},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Get("s1"); !rec.QuotaExceeded {
		t.Fatal("Get does not carry QuotaExceeded")
	}
	var found bool
	for _, r := range c.List() {
		if r.ID == "s1" && r.QuotaExceeded {
			found = true
		}
	}
	if !found {
		t.Fatal("List does not carry QuotaExceeded")
	}
}

// AlertWebhookURL must survive the CreateServer -> Get/List round-trip through
// the cache, and SetServerAlertWebhook must update both the store and the
// cached view (mirrors TestPlanCarriedThroughCache).
func TestAlertWebhookCarriedThroughCache(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://discord.com/api/webhooks/1/a"
	if _, err := c.CreateServer(ctx, store.Server{ID: "s1", Hostname: "h1", Container: "mc_s1", AlertWebhookURL: url}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Get("s1"); rec.AlertWebhookURL != url {
		t.Fatalf("Get webhook = %q, want %q", rec.AlertWebhookURL, url)
	}
	var found bool
	for _, r := range c.List() {
		if r.ID == "s1" && r.AlertWebhookURL == url {
			found = true
		}
	}
	if !found {
		t.Fatal("List does not carry AlertWebhookURL")
	}
	// SetServerAlertWebhook writes through and refreshes the cached record.
	const next = "https://discordapp.com/api/webhooks/2/b"
	if _, err := c.SetServerAlertWebhook(ctx, "s1", next); err != nil {
		t.Fatal(err)
	}
	if ms.m["s1"].AlertWebhookURL != next {
		t.Fatalf("store webhook = %q, want %q", ms.m["s1"].AlertWebhookURL, next)
	}
	if rec, _ := c.Get("s1"); rec.AlertWebhookURL != next {
		t.Fatalf("cached webhook after set = %q, want %q", rec.AlertWebhookURL, next)
	}
	// Clearing round-trips too.
	if _, err := c.SetServerAlertWebhook(ctx, "s1", ""); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Get("s1"); rec.AlertWebhookURL != "" {
		t.Fatalf("cached webhook after clear = %q, want empty", rec.AlertWebhookURL)
	}
}

// SetState to running must flip Baked in the cached view (the SQL stamps
// baked_at; the cache must not stay stale until reload).
func TestSetStateRunningMarksBakedInCache(t *testing.T) {
	ms := &memStore{m: map[string]store.Server{}}
	c, err := New(context.Background(), ms)
	if err != nil {
		t.Fatal(err)
	}
	created, err := c.CreateServer(context.Background(), store.Server{ID: "s1", Hostname: "h", Container: "mc_s1"})
	if err != nil {
		t.Fatal(err)
	}
	_ = created
	if rec, _ := c.Get("s1"); rec.Baked {
		t.Fatal("new server must be unbaked in cache")
	}
	c.SetState("s1", lifecycle.StateRunning)
	if rec, _ := c.Get("s1"); !rec.Baked {
		t.Fatal("cache Baked not updated after SetState(running)")
	}
	var found bool
	for _, r := range c.List() {
		if r.ID == "s1" && r.Baked {
			found = true
		}
	}
	if !found {
		t.Fatal("List does not carry Baked")
	}
}

func TestRunningCPUsSumsPerTier(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "running", RamMB: 2048},
		"s2": {ID: "s2", Hostname: "h2", Container: "mc_s2", State: "running", RamMB: 8192},
		"s3": {ID: "s3", Hostname: "h3", Container: "mc_s3", State: "hibernated", RamMB: 8192}, // excluded
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	cpusForRAM := func(ram int) float64 {
		if ram <= 2048 {
			return 0.5
		}
		return 1.0
	}
	// 0.5 (s1) + 1.0 (s2); s3 hibernated → excluded
	if got := c.RunningCPUs(cpusForRAM); got != 1.5 {
		t.Errorf("RunningCPUs=%v want 1.5", got)
	}
}

// TestRunningCPUsForNodePlanSeparatesFreeAndPaid is the registry half of the
// free-pool moat (spec §5a): free-plan and paid-plan CPU usage must be summed
// into two entirely separate totals so a bug in one pool's accounting can never
// leak into the other's admission math.
func TestRunningCPUsForNodePlanSeparatesFreeAndPaid(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"free1":   {ID: "free1", Hostname: "f1", Container: "mc_free1", State: "running", RamMB: 2048, Plan: "free"},
		"paid1":   {ID: "paid1", Hostname: "p1", Container: "mc_paid1", State: "running", RamMB: 4096, Plan: "metered"},
		"freehib": {ID: "freehib", Hostname: "fh", Container: "mc_freehib", State: "hibernated", RamMB: 2048, Plan: "free"}, // excluded (not active)
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	cpusForRAM := func(ram int) float64 {
		if ram <= 2048 {
			return 0.5
		}
		return 1.0
	}
	if got := c.RunningCPUsForNodePlan("", true, cpusForRAM); got != 0.5 {
		t.Errorf("free sum = %v, want 0.5 (free1 only; hibernated freehib excluded)", got)
	}
	if got := c.RunningCPUsForNodePlan("", false, cpusForRAM); got != 1.0 {
		t.Errorf("paid sum = %v, want 1.0 (paid1 only; free1 must be excluded)", got)
	}
}

// SetServerMotd must write through to the store and refresh the cached
// Backend.MOTD field so the sleeping ping responder sees the change immediately
// (mirrors TestAlertWebhookCarriedThroughCache).
// Also covers the fromStore load path: a preset motd in the store must be
// visible via Resolve before any SetServerMotd call.
func TestSetServerMotdWritesThrough(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "a.host", Container: "mc_s1", State: "hibernated", Motd: "preset"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	// fromStore load path: preset motd must be visible immediately after cache init
	if b, ok := c.Resolve("a.host"); !ok || b.MOTD != "preset" {
		t.Fatalf("Resolve after New (fromStore): got MOTD=%q ok=%v, want \"preset\"", b.MOTD, ok)
	}
	if _, err := c.SetServerMotd(ctx, "s1", "My cool server"); err != nil {
		t.Fatal(err)
	}
	// store must be written through
	if ms.m["s1"].Motd != "My cool server" {
		t.Fatalf("store motd = %q, want \"My cool server\"", ms.m["s1"].Motd)
	}
	// visible on the proxy hot path immediately
	if b, ok := c.Resolve("a.host"); !ok || b.MOTD != "My cool server" {
		t.Fatalf("Resolve after SetServerMotd: %+v %v", b, ok)
	}
}

func TestPaperFamilyTypeProxyProtoCapable(t *testing.T) {
	cases := map[string]bool{"PAPER": true, "PURPUR": true, "": true, "paper": true, "FABRIC": false, "FORGE": false, "NEOFORGE": false, "VANILLA": false}
	for typ, want := range cases {
		if got := paperFamilyType(store.Server{Type: typ}); got != want {
			t.Errorf("paperFamilyType(Type=%q) = %v, want %v", typ, got, want)
		}
	}
	if paperFamilyType(store.Server{Type: "PAPER", ModpackPlatform: "MODRINTH"}) {
		t.Error("modpack-managed Paper must not be proxy-proto capable")
	}
}

// ResolveByID must return the cached backend for a known server id.
func TestResolveByID(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "a.host", Container: "mc_s1", State: "hibernated", Type: "PAPER"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	b, ok := c.ResolveByID("s1")
	if !ok {
		t.Fatal("ResolveByID: not found for known id")
	}
	if b.ID != "s1" {
		t.Fatalf("ResolveByID: ID = %q, want s1", b.ID)
	}
	if !b.ProxyProtoCapable {
		t.Fatal("ResolveByID: ProxyProtoCapable = false for PAPER, want true")
	}
	if _, ok := c.ResolveByID("unknown"); ok {
		t.Fatal("ResolveByID: found unknown id")
	}
}

func TestRunningAllocationForNodeFiltersByNode(t *testing.T) {
	c := &Cache{byID: map[string]*Backend{}, byHost: map[string]*Backend{}}
	c.put(Backend{ID: "a", Hostname: "a", NodeID: "na-1", State: lifecycle.StateRunning, RamMB: 1024})
	c.put(Backend{ID: "b", Hostname: "b", NodeID: "eu-1", State: lifecycle.StateRunning, RamMB: 2048})
	c.put(Backend{ID: "c", Hostname: "c", NodeID: "na-1", State: lifecycle.StateHibernated, RamMB: 4096})

	count, ram := c.RunningAllocationForNode("na-1")
	if count != 1 || ram != 1024 {
		t.Fatalf("na-1 alloc = (%d,%d), want (1,1024)", count, ram)
	}
	count, ram = c.RunningAllocationForNode("eu-1")
	if count != 1 || ram != 2048 {
		t.Fatalf("eu-1 alloc = (%d,%d), want (1,2048)", count, ram)
	}
}

func TestListForNodeFilters(t *testing.T) {
	c := &Cache{byID: map[string]*Backend{}, byHost: map[string]*Backend{}}
	c.put(Backend{ID: "a", Hostname: "a", NodeID: "na-1"})
	c.put(Backend{ID: "b", Hostname: "b", NodeID: "eu-1"})
	if got := c.ListForNode("eu-1"); len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("ListForNode(eu-1) = %+v, want [b]", got)
	}
	if got := c.ListForNode(""); len(got) != 2 {
		t.Fatalf("ListForNode(\"\") = %d, want 2", len(got))
	}
}

// TestResolveByAlias proves an alias hostname resolves to the same backend as
// the primary hostname, and both keys are cleaned up on Remove (region-less
// hostnames: the apex hostname and any legacy region alias must both route to
// the server until the alias is retired).
func TestResolveByAlias(t *testing.T) {
	c := &Cache{byID: map[string]*Backend{}, byHost: map[string]*Backend{}}
	c.put(Backend{ID: "s1", Hostname: "s1.truetick.gg", Aliases: []string{"s1.eu.truetick.gg"}})
	if b, ok := c.Resolve("s1.truetick.gg"); !ok || b.ID != "s1" {
		t.Fatalf("primary resolve failed: %+v %v", b, ok)
	}
	if b, ok := c.Resolve("s1.eu.truetick.gg"); !ok || b.ID != "s1" {
		t.Fatalf("alias resolve failed: %+v %v", b, ok)
	}
	c.Remove("s1")
	if _, ok := c.Resolve("s1.eu.truetick.gg"); ok {
		t.Fatal("alias key not cleaned on Remove")
	}
}

// TestVerifiedCustomDomainResolves proves a verified custom domain resolves to
// the same backend as the primary hostname - through the alias index that
// already exists, which is why the proxy, the edges and the agent nodes need
// no change at all.
func TestVerifiedCustomDomainResolves(t *testing.T) {
	c := newTestCache(t)
	c.put(fromStore(store.Server{
		ID:            "oaksmp",
		Hostname:      "oaksmp.truetick.gg",
		CustomDomains: []string{"oaksmp.example"},
	}))

	b, ok := c.Resolve("oaksmp.example")
	if !ok || b.ID != "oaksmp" {
		t.Fatalf("Resolve(oaksmp.example) = %q, %v; want oaksmp, true", b.ID, ok)
	}
}

// TestUpdateHostnameWriteThrough proves Cache.UpdateHostname persists the new
// primary hostname + alias list through the store, then rebuilds the byHost
// index so both the new primary and the alias resolve (mirrors
// TestSetServerMotdWritesThrough's write-through contract).
func TestUpdateHostnameWriteThrough(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "s1.eu.truetick.gg", NodeID: "eu-1"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpdateHostname(ctx, "s1", "s1.truetick.gg", []string{"s1.eu.truetick.gg"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Resolve("s1.truetick.gg"); !ok {
		t.Fatal("primary not resolvable after UpdateHostname")
	}
	if _, ok := c.Resolve("s1.eu.truetick.gg"); !ok {
		t.Fatal("alias not resolvable after UpdateHostname")
	}
	// old primary hostname key must be dropped from the index (it's now an alias).
	if ms.m["s1"].Hostname != "s1.truetick.gg" {
		t.Fatalf("store hostname = %q, want s1.truetick.gg", ms.m["s1"].Hostname)
	}
	if len(ms.m["s1"].HostnameAliases) != 1 || ms.m["s1"].HostnameAliases[0] != "s1.eu.truetick.gg" {
		t.Fatalf("store aliases = %+v, want [s1.eu.truetick.gg]", ms.m["s1"].HostnameAliases)
	}
}

func TestSubscribeReceivesNodeScopedEvents(t *testing.T) {
	c := &Cache{byID: map[string]*Backend{}, byHost: map[string]*Backend{}}
	ch, cancel := c.Subscribe("eu-1")
	defer cancel()
	c.put(Backend{ID: "b", Hostname: "b", NodeID: "eu-1"})
	c.put(Backend{ID: "a", Hostname: "a", NodeID: "na-1"}) // other node — must NOT arrive
	select {
	case ev := <-ch:
		if ev.ID != "b" || ev.Kind != "put" {
			t.Fatalf("event = %+v, want put/b", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no event for eu-1 put")
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event for other node: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestAddDeleteServerPortEmitsPut verifies that AddServerPort and DeleteServerPort
// both re-emit a "put" cache event for the affected server so that remote (DB-less)
// agents subscribed via WatchServers receive the freshly-hydrated spec — closing
// the stop→add-port→join-wake staleness gap (EU honesty-invariant fix).
func TestAddDeleteServerPortEmitsPut(t *testing.T) {
	ctx := context.Background()
	const nodeID = "eu-1"
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1.eu", Container: "mc_s1", NodeID: nodeID, State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	// AddServerPort must emit a "put" event for s1.
	if err := c.AddServerPort(ctx, store.ServerPort{ServerID: "s1", Slot: 1, Proto: "tcp", ContainerPort: 25566}); err != nil {
		t.Fatalf("AddServerPort: %v", err)
	}
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("AddServerPort emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("AddServerPort: no put event received within 1s")
	}

	// DeleteServerPort must also emit a "put" event for s1.
	if _, err := c.DeleteServerPort(ctx, "s1", 1); err != nil {
		t.Fatalf("DeleteServerPort: %v", err)
	}
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("DeleteServerPort emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("DeleteServerPort: no put event received within 1s")
	}
}

func TestDiskQuotaAndUsageWriteThrough(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", RamMB: 8192},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetServerDiskQuota(ctx, "s1", 30720); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Get("s1"); rec.DiskQuotaMB != 30720 {
		t.Fatalf("cached DiskQuotaMB not refreshed: %d", rec.DiskQuotaMB)
	}
	if err := c.SetServerDiskUsage(ctx, "s1", 12345); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Get("s1"); rec.DiskUsageMB == nil || *rec.DiskUsageMB != 12345 {
		t.Fatalf("cached DiskUsageMB not refreshed: %v", rec.DiskUsageMB)
	}
}

func TestMaxPlayersFromProps(t *testing.T) {
	cases := []struct {
		name  string
		props map[string]string
		want  int
	}{
		{"explicit valid", map[string]string{"max-players": "24"}, 24},
		{"absent", nil, defaultMaxPlayers},
		{"empty value", map[string]string{"max-players": ""}, defaultMaxPlayers},
		{"non-numeric", map[string]string{"max-players": "lots"}, defaultMaxPlayers},
		{"zero", map[string]string{"max-players": "0"}, defaultMaxPlayers},
		{"negative", map[string]string{"max-players": "-5"}, defaultMaxPlayers},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := maxPlayersFromProps(tc.props); got != tc.want {
				t.Fatalf("maxPlayersFromProps(%v) = %d, want %d", tc.props, got, tc.want)
			}
		})
	}
}

// TestCacheSetServerSftpRepushes verifies that Cache.SetServerSftp writes
// through to the store (enabled flag + password hash) and re-emits a "put"
// spec event so a remote node's SFTP daemon picks up the new credential live
// (mirrors TestAddDeleteServerPortEmitsPut: store write + repushSpec pattern).
func TestCacheSetServerSftpRepushes(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1.na", Container: "mc_s1", NodeID: nodeID, State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	if _, err := c.SetServerSftp(ctx, "s1", true, "argon2-hash"); err != nil {
		t.Fatal(err)
	}

	// store must be written through
	if got := ms.m["s1"]; !got.SftpEnabled || got.SftpPasswordHash != "argon2-hash" {
		t.Fatalf("store not updated: enabled=%v hash=%q", got.SftpEnabled, got.SftpPasswordHash)
	}

	// a "put" event must be emitted (spec re-pushed to subscribers)
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("SetServerSftp emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("SetServerSftp: no put event received within 1s")
	}
}

// TestCacheSetServerNetworkRepushes verifies that Cache.SetServerNetwork
// writes network_id/public_join_disabled through to the store and re-emits a
// "put" spec event so a DB-less agent (eu-1, na-2) learns about the
// attach/detach without waiting for a reconnect (task-6 fix wave I1 — the
// region-less-hostnames-class bug: network mutations went store-direct,
// bypassing this exact repush). Mirrors TestCacheSetServerSftpRepushes.
func TestCacheSetServerNetworkRepushes(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1.na", Container: "mc_s1", NodeID: nodeID, State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	got, err := c.SetServerNetwork(ctx, "s1", "net-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if got.NetworkID != "net-1" || !got.PublicJoinDisabled {
		t.Fatalf("SetServerNetwork returned %+v, want NetworkID=net-1 PublicJoinDisabled=true", got)
	}

	// store must be written through
	if row := ms.m["s1"]; row.NetworkID != "net-1" || !row.PublicJoinDisabled {
		t.Fatalf("store not updated: %+v", row)
	}

	// a "put" event must be emitted (spec re-pushed to subscribers)
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("SetServerNetwork emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("SetServerNetwork: no put event received within 1s")
	}

	// Detach (networkID="") must ALSO repush.
	if _, err := c.SetServerNetwork(ctx, "s1", "", false); err != nil {
		t.Fatal(err)
	}
	if row := ms.m["s1"]; row.NetworkID != "" || row.PublicJoinDisabled {
		t.Fatalf("store not detached: %+v", row)
	}
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("detach emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("detach: no put event received within 1s")
	}
}

// TestCacheSetBedrockCrossplayRepushes verifies that Cache.SetBedrockCrossplay
// writes bedrock_crossplay through to the store and re-emits a "put" spec
// event, mirroring TestCacheSetServerNetworkRepushes — without this a
// DB-less agent (eu-1, na-2) would only learn about the flag flip on its next
// reconnect, and provision.BuildEnv on that agent would keep installing (or
// keep omitting) the Geyser+Floodgate bundle based on stale state.
func TestCacheSetBedrockCrossplayRepushes(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1.na", Container: "mc_s1", NodeID: nodeID, State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	got, err := c.SetBedrockCrossplay(ctx, "s1", true)
	if err != nil {
		t.Fatal(err)
	}
	if !got.BedrockCrossplay {
		t.Fatalf("SetBedrockCrossplay returned %+v, want BedrockCrossplay=true", got)
	}

	// store must be written through
	if row := ms.m["s1"]; !row.BedrockCrossplay {
		t.Fatalf("store not updated: %+v", row)
	}

	// a "put" event must be emitted (spec re-pushed to subscribers)
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("SetBedrockCrossplay emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("SetBedrockCrossplay: no put event received within 1s")
	}

	// Disable must ALSO repush.
	if _, err := c.SetBedrockCrossplay(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if row := ms.m["s1"]; row.BedrockCrossplay {
		t.Fatalf("store not cleared: %+v", row)
	}
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("disable emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("disable: no put event received within 1s")
	}
}

// TestCacheSetExternalBackendRepushes mirrors TestCacheSetBedrockCrossplayRepushes:
// enable write-through-persists the allocated port and emits exactly ONE
// "put" event (not two — see Cache.SetExternalBackend's doc for why it does
// not also call repushSpec), and disable clears the port and repushes again.
func TestCacheSetExternalBackendRepushes(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1.na", Container: "mc_s1", NodeID: nodeID, State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	got, err := c.SetExternalBackend(ctx, "s1", true, 33000, 33511)
	if err != nil {
		t.Fatal(err)
	}
	if got.ExternalBackendPort < 33000 || got.ExternalBackendPort > 33511 {
		t.Fatalf("SetExternalBackend returned %+v, want a port in [33000,33511]", got)
	}

	// store must be written through
	if row := ms.m["s1"]; row.ExternalBackendPort != got.ExternalBackendPort {
		t.Fatalf("store not updated: %+v", row)
	}

	// exactly one "put" event must be emitted (spec re-pushed to subscribers)
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("SetExternalBackend emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("SetExternalBackend: no put event received within 1s")
	}
	select {
	case ev := <-ch:
		t.Fatalf("SetExternalBackend emitted a SECOND event (double repush): %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}

	// Disable must ALSO repush and clear the port.
	if _, err := c.SetExternalBackend(ctx, "s1", false, 33000, 33511); err != nil {
		t.Fatal(err)
	}
	if row := ms.m["s1"]; row.ExternalBackendPort != 0 {
		t.Fatalf("store not cleared: %+v", row)
	}
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("disable emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("disable: no put event received within 1s")
	}
}

// TestCacheSetExternalBackendExhaustedDoesNotRepush mirrors
// TestCacheAttachServerToNetworkExhaustedDoesNotRepush: when the range is
// fully allocated, nothing is written and no repush fires.
func TestCacheSetExternalBackendExhaustedDoesNotRepush(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"taken": {ID: "taken", Hostname: "t.na", Container: "mc_taken", NodeID: nodeID, State: "hibernated", ExternalBackendPort: 33000},
		"s1":    {ID: "s1", Hostname: "h1.na", Container: "mc_s1", NodeID: nodeID, State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	_, err = c.SetExternalBackend(ctx, "s1", true, 33000, 33000)
	if !errors.Is(err, store.ErrExternalPortsExhausted) {
		t.Fatalf("SetExternalBackend (range full) = %v, want ErrExternalPortsExhausted", err)
	}
	if row := ms.m["s1"]; row.ExternalBackendPort != 0 {
		t.Fatalf("s1 was mutated despite exhaustion: %+v", row)
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected repush on exhaustion: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestCacheDetachAllFromNetworkRepushesEach verifies that
// Cache.DetachAllFromNetwork repushes a spec for EVERY server it detaches
// (task-6 fix wave I1) — not just one, and not the whole node's slice. Two
// servers on the target network on the SAME node get one "put" each; a third
// server on a different network is untouched and must NOT be repushed.
func TestCacheDetachAllFromNetworkRepushesEach(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"a":         {ID: "a", Hostname: "a.na", Container: "mc_a", NodeID: nodeID, State: "hibernated", NetworkID: "net-1", PublicJoinDisabled: true},
		"b":         {ID: "b", Hostname: "b.na", Container: "mc_b", NodeID: nodeID, State: "hibernated", NetworkID: "net-1", PublicJoinDisabled: true},
		"elsewhere": {ID: "elsewhere", Hostname: "e.na", Container: "mc_e", NodeID: nodeID, State: "hibernated", NetworkID: "net-2", PublicJoinDisabled: true},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	n, err := c.DetachAllFromNetwork(ctx, "net-1")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("DetachAllFromNetwork = %d, want 2", n)
	}
	if row := ms.m["a"]; row.NetworkID != "" || row.PublicJoinDisabled {
		t.Fatalf("a not detached: %+v", row)
	}
	if row := ms.m["b"]; row.NetworkID != "" || row.PublicJoinDisabled {
		t.Fatalf("b not detached: %+v", row)
	}
	if row := ms.m["elsewhere"]; row.NetworkID != "net-2" || !row.PublicJoinDisabled {
		t.Fatalf("elsewhere (different network) was touched: %+v", row)
	}

	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case ev := <-ch:
			if ev.Kind != "put" {
				t.Fatalf("event %d = %+v, want kind=put", i, ev)
			}
			seen[ev.ID] = true
		case <-time.After(time.Second):
			t.Fatalf("only %d/2 put events received within 1s", i)
		}
	}
	if !seen["a"] || !seen["b"] {
		t.Fatalf("put events seen = %+v, want both a and b", seen)
	}
	// elsewhere must NOT have been repushed.
	select {
	case ev := <-ch:
		t.Fatalf("unexpected extra event %+v; elsewhere must not be repushed", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestCacheDeleteNetworkCascadeRepushesEach verifies that
// Cache.DeleteNetworkCascade repushes every server the underlying store
// transaction detached (task-6 fix wave I1), using the ids the store now
// returns from DetachAllFromNetwork/DeleteNetworkCascade.
func TestCacheDeleteNetworkCascadeRepushesEach(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"backend": {ID: "backend", Hostname: "backend.na", Container: "mc_backend", NodeID: nodeID, State: "hibernated", NetworkID: "net-1", PublicJoinDisabled: true},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	n, err := c.DeleteNetworkCascade(ctx, "net-1", "acc-1")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("DeleteNetworkCascade = %d, want 1", n)
	}
	if row := ms.m["backend"]; row.NetworkID != "" || row.PublicJoinDisabled {
		t.Fatalf("backend not detached by cascade: %+v", row)
	}

	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "backend" {
			t.Fatalf("DeleteNetworkCascade emitted %+v, want put/backend", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("DeleteNetworkCascade: no put event received within 1s")
	}
}

// TestCacheAttachServerToNetworkRepushes verifies that
// Cache.AttachServerToNetwork (task-3, ADR-0050 phase 1b port-routing)
// writes network_id/public_join_disabled/network_port through to the store
// and re-emits a "put" spec event so a DB-less agent (eu-1, na-2) learns the
// allocated port without waiting for a reconnect — mirrors
// TestCacheSetServerNetworkRepushes, plus the allocated-port return value.
func TestCacheAttachServerToNetworkRepushes(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1.na", Container: "mc_s1", NodeID: nodeID, State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	port, err := c.AttachServerToNetwork(ctx, "s1", "net-1", true, 33000, 33099)
	if err != nil {
		t.Fatal(err)
	}
	if port != 33000 {
		t.Fatalf("AttachServerToNetwork port = %d, want 33000 (lowest free)", port)
	}

	// store must be written through
	if row := ms.m["s1"]; row.NetworkID != "net-1" || !row.PublicJoinDisabled || row.NetworkPort != 33000 {
		t.Fatalf("store not updated: %+v", row)
	}

	// a "put" event must be emitted (spec re-pushed to subscribers)
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("AttachServerToNetwork emitted %+v, want put/s1", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("AttachServerToNetwork: no put event received within 1s")
	}
}

// TestCacheAttachServerToNetworkExhaustedDoesNotRepush verifies that a range
// with no free port propagates store.ErrNetworkPortsExhausted unchanged and
// never repushes a spec (nothing was written).
func TestCacheAttachServerToNetworkExhaustedDoesNotRepush(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"taken": {ID: "taken", Hostname: "t.na", Container: "mc_taken", NodeID: nodeID, State: "hibernated", NetworkPort: 33000},
		"s1":    {ID: "s1", Hostname: "h1.na", Container: "mc_s1", NodeID: nodeID, State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	_, err = c.AttachServerToNetwork(ctx, "s1", "net-1", true, 33000, 33000)
	if !errors.Is(err, store.ErrNetworkPortsExhausted) {
		t.Fatalf("AttachServerToNetwork (range full) = %v, want ErrNetworkPortsExhausted", err)
	}
	if row := ms.m["s1"]; row.NetworkID != "" || row.NetworkPort != 0 {
		t.Fatalf("s1 was mutated despite exhaustion: %+v", row)
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected repush on exhaustion: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestLookupRefusesPrivateBackend proves Cache.Resolve answers a private
// backend's public hostname exactly like a missing server (spec §5:
// network-topology-scoped fix wave, phase 1b task 1) — no leak of the
// server's existence/state to a caller who only knows the public hostname.
// A neighboring public server on the same cache must keep resolving
// (regression against the private-backend change accidentally gating the
// whole lookup path).
func TestLookupRefusesPrivateBackend(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"priv": {ID: "priv", Hostname: "priv.truetick.gg", Container: "mc_priv", State: "hibernated", NetworkID: "net-1", PublicJoinDisabled: true},
		"pub":  {ID: "pub", Hostname: "pub.truetick.gg", Container: "mc_pub", State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 1) private backend: answer exactly like a missing server.
	if _, ok := c.Resolve("priv.truetick.gg"); ok {
		t.Fatal("Resolve(priv.truetick.gg) = ok, want not-found (private backend)")
	}

	// 2) control: same server with PublicJoinDisabled=false resolves.
	if _, err := c.SetServerNetwork(ctx, "priv", "net-1", false); err != nil {
		t.Fatal(err)
	}
	if b, ok := c.Resolve("priv.truetick.gg"); !ok || b.ID != "priv" {
		t.Fatalf("Resolve(priv.truetick.gg) after PublicJoinDisabled=false = %+v,%v, want ok/priv", b, ok)
	}

	// 3) regression: a neighboring public server still resolves.
	if b, ok := c.Resolve("pub.truetick.gg"); !ok || b.ID != "pub" {
		t.Fatalf("Resolve(pub.truetick.gg) = %+v,%v, want ok/pub", b, ok)
	}
}

// TestCacheNetworkProxyForNodeDelegates proves Cache.NetworkProxyForNode is a
// pure read-through to the store (multi-region networks, Task 5) — both the
// WatchServers spec-push path (clustersvc/controlserver.go's specForWatch)
// and the control node's own resolveID enrichment (cmd/controlplane/
// main.go's enrichBackend) rely on this to resolve a network-member
// backend's OWN-NODE proxy id, replacing the single-anchor
// ProxyServerIDForNetwork which cannot tell one region's proxy from
// another's.
func TestCacheNetworkProxyForNodeDelegates(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{
		m:                  map[string]store.Server{},
		networkProxyByNode: map[string]map[string]string{"net-1": {"eu-1": "proxy-eu", "na-1": "proxy-na"}},
	}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := c.NetworkProxyForNode(ctx, "net-1", "eu-1")
	if err != nil {
		t.Fatalf("NetworkProxyForNode: %v", err)
	}
	if got != "proxy-eu" {
		t.Fatalf("NetworkProxyForNode(net-1, eu-1) = %q, want %q", got, "proxy-eu")
	}
}

// TestCacheNetworkProxyForNodeAbsentIsEmptyNotError proves a network with no
// proxy on the given node returns ("", nil) — not an error — matching
// store.Store.NetworkProxyForNode's contract (§4.2): the caller (AttachServer,
// specForWatch, enrichBackend) turns "" into "no proxy in this region yet",
// never a failure.
func TestCacheNetworkProxyForNodeAbsentIsEmptyNotError(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := c.NetworkProxyForNode(ctx, "net-unknown", "eu-1")
	if err != nil {
		t.Fatalf("NetworkProxyForNode: unexpected error %v", err)
	}
	if got != "" {
		t.Fatalf("NetworkProxyForNode(net-unknown, eu-1) = %q, want \"\"", got)
	}
}

// newTestCache is a helper that creates a Cache over a fake in-memory store.
func newTestCache(t *testing.T) *Cache {
	t.Helper()
	c, err := New(context.Background(), &memStore{m: map[string]store.Server{}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestResolveIsCaseInsensitive: DNS is case-insensitive and the Minecraft
// client puts into the handshake exactly what the player typed, so a player
// who capitalises the address must reach the same backend. Measured
// 2026-09-08: 53 180 joins refused on na-1 and 53 597 on eu-2 differed from a
// live hostname by case alone.
func TestResolveIsCaseInsensitive(t *testing.T) {
	c := newTestCache(t)
	c.put(Backend{ID: "cedarffa", Hostname: "cedarffa.truetick.gg", Aliases: []string{"cedarffa.eu2.truetick.gg"}})

	for _, host := range []string{
		"cedarffa.truetick.gg",
		"Cedarffa.truetick.gg",
		"CEDARFFA.TRUETICK.GG",
		"Cedarffa.eu2.Truetick.gg",
	} {
		b, ok := c.Resolve(host)
		if !ok {
			t.Fatalf("Resolve(%q): not found", host)
		}
		if b.ID != "cedarffa" {
			t.Fatalf("Resolve(%q) = %q, want cedarffa", host, b.ID)
		}
	}
}

// TestResolveCaseInsensitiveForStoredUppercase is the other direction: a
// hostname that arrives from the store with capitals must still be found by
// the lower-case form a player normally types. Normalising only on read would
// pass the test above and fail this one.
func TestResolveCaseInsensitiveForStoredUppercase(t *testing.T) {
	c := newTestCache(t)
	c.put(Backend{ID: "mixed", Hostname: "Mixed.TrueTick.gg", Aliases: []string{"Alias.TrueTick.gg"}})

	for _, host := range []string{"mixed.truetick.gg", "alias.truetick.gg"} {
		if _, ok := c.Resolve(host); !ok {
			t.Fatalf("Resolve(%q): not found", host)
		}
	}
}

// TestRemoveDropsCaseInsensitiveKeys verifies that Remove() clears the index
// completely after a case-insensitive insert. This test does NOT fail against
// the pre-fix code: before the fix, both putLocked and Remove keyed off the
// same raw-case strings, so the deletes always found what the writes created.
// The test exists to catch a *future partial fix* where normalisation is added
// to putLocked/Resolve but forgotten in Remove, leaving keys under a different
// case unreachable yet still present in the index. It asserts the index itself
// (len(c.byHost)==0) rather than only calling Resolve, which catches leftovers
// under ANY spelling, not just the three tested spellings. Measured at
// 2026-09-08: the Remove path was missed entirely in the original bug report.
func TestRemoveDropsCaseInsensitiveKeys(t *testing.T) {
	c := newTestCache(t)
	c.put(Backend{ID: "gone", Hostname: "Gone.TrueTick.gg", Aliases: []string{"Old.TrueTick.gg"}})
	c.Remove("gone")

	// Assert the index itself is empty — catches leftovers under any spelling.
	c.mu.RLock()
	remaining := len(c.byHost)
	c.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("after Remove, c.byHost has %d entries, want 0", remaining)
	}

	// Also verify via Resolve: documents intent that the specific tested
	// spellings should not answer.
	for _, host := range []string{"gone.truetick.gg", "Gone.TrueTick.gg", "old.truetick.gg"} {
		if _, ok := c.Resolve(host); ok {
			t.Fatalf("Resolve(%q) after Remove: still found", host)
		}
	}
}

// TestResolveTrimsSRVTrailingDot (wake-02): a join through an SRV record
// carries the record's target in FQDN form, trailing dot included
// ("oaksmp.truetick.gg."). The edge trims it since B19, but edges are
// redeployed by hand while this cache ships with every deploy — keying by
// protocol.RoutingHost here routes an SRV join from an edge that predates
// the trim too.
func TestResolveTrimsSRVTrailingDot(t *testing.T) {
	c := newTestCache(t)
	c.put(Backend{ID: "oaksmp", Hostname: "oaksmp.truetick.gg", Aliases: []string{"oaksmp.eu2.truetick.gg"}})

	for _, host := range []string{"oaksmp.truetick.gg.", "Oaksmp.TrueTick.gg.", "oaksmp.eu2.truetick.gg."} {
		b, ok := c.Resolve(host)
		if !ok {
			t.Fatalf("Resolve(%q): not found", host)
		}
		if b.ID != "oaksmp" {
			t.Fatalf("Resolve(%q) = %q, want oaksmp", host, b.ID)
		}
	}
}

// After a rename the cache must answer for the new id and BOTH names, forget
// the old id, and tell the node REMOVE(old) before PUT(new): REMOVE lifts the
// agent's tombstone, PUT brings the new hostnames to the entry that kept its
// runtime addr (ADR-0083).
func TestRenameServerReindexesAndNotifiesTheNode(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"maple": {ID: "maple", Hostname: "maple.truetick.gg", Container: "mc_maple", NodeID: "eu-5", State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := c.Subscribe("eu-5")
	defer cancel()

	if _, err := c.RenameServer(ctx, store.RenameParams{
		OldID: "maple", NewID: "quince",
		NewHostname: "quince.truetick.gg",
		HoldUntil:   time.Now().Add(time.Hour), Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.ResolveByID("maple"); ok {
		t.Fatal("old id still in the cache")
	}
	for _, host := range []string{"quince.truetick.gg", "maple.truetick.gg"} {
		if b, ok := c.Resolve(host); !ok || b.ID != "quince" {
			t.Fatalf("Resolve(%s) = %+v, %v — want quince", host, b, ok)
		}
	}
	first, second := <-events, <-events
	if first.Kind != "remove" || first.ID != "maple" || second.Kind != "put" || second.ID != "quince" {
		t.Fatalf("node events = %s(%s), %s(%s); want remove(maple), put(quince)", first.Kind, first.ID, second.Kind, second.ID)
	}
}

// ReleaseNameHold is the sweep's write-through (ADR-0083, final review C1):
// the store drops the released name's aliases and its hold in one commit, and
// the cache follows — the released names stop resolving here at once, the
// server keeps every other name (a custom domain included: the store row
// carries none, so the cache must re-read), and the node hears PUT with the
// new spec so the agent stops answering too. A release the store refused
// changes nothing and tells nobody.
func TestReleaseNameHoldReindexesAndNotifiesTheNode(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"quince": {ID: "quince", Hostname: "quince.truetick.gg", Container: "mc_quince", NodeID: "eu-5", State: "hibernated",
			HostnameAliases: []string{"maple.truetick.gg", "maple.eu2.truetick.gg", "keepme.eu2.truetick.gg"},
			CustomDomains:   []string{"play.example.com"}},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := c.Subscribe("eu-5")
	defer cancel()

	ms.refuseRelease = true
	if released, _, err := c.ReleaseNameHold(ctx, "maple", "quince"); err != nil || released {
		t.Fatalf("refused release = %v, %v", released, err)
	}
	if b, ok := c.Resolve("maple.truetick.gg"); !ok || b.ID != "quince" {
		t.Fatal("a refused release must leave the held name resolving")
	}
	select {
	case ev := <-events:
		t.Fatalf("a refused release emitted %s(%s)", ev.Kind, ev.ID)
	default:
	}

	ms.refuseRelease = false
	released, srv, err := c.ReleaseNameHold(ctx, "maple", "quince")
	if err != nil || !released {
		t.Fatalf("release = %v, %v", released, err)
	}
	if len(srv.HostnameAliases) != 1 || srv.HostnameAliases[0] != "keepme.eu2.truetick.gg" {
		t.Fatalf("returned aliases = %v", srv.HostnameAliases)
	}
	for _, host := range []string{"maple.truetick.gg", "maple.eu2.truetick.gg"} {
		if b, ok := c.Resolve(host); ok {
			t.Fatalf("Resolve(%s) = %s after the release — the name still answers", host, b.ID)
		}
	}
	for _, host := range []string{"quince.truetick.gg", "keepme.eu2.truetick.gg", "play.example.com"} {
		if b, ok := c.Resolve(host); !ok || b.ID != "quince" {
			t.Fatalf("Resolve(%s) = %+v, %v — want quince", host, b, ok)
		}
	}
	ev := <-events
	if ev.Kind != "put" || ev.ID != "quince" {
		t.Fatalf("node event = %s(%s), want put(quince)", ev.Kind, ev.ID)
	}
	for _, a := range ev.Backend.Aliases {
		if strings.HasPrefix(a, "maple.") {
			t.Fatalf("the PUT still carries %s", a)
		}
	}
}

// AdoptRename is the re-index half of RenameServer for a commit that LANDED
// although the call that made it reported an error (ADR-0083, Task 16 ruling
// R5): the store row is already under the new id, the cache still holds the
// old one. After AdoptRename the cache must look exactly as it does after a
// clean RenameServer — new id and both names answer, old id forgotten,
// runtime State carried over, REMOVE(old) then PUT(new) to the node — and the
// store must NOT be asked to rename a second time.
func TestAdoptRenameReindexesFromTheStoreWithoutRenamingAgain(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"maple": {ID: "maple", Hostname: "maple.truetick.gg", Container: "mc_maple", NodeID: "eu-5", State: "hibernated", AccountID: "acc-1"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	// The cache's runtime State can be ahead of the row it was loaded from.
	c.mu.Lock()
	c.byID["maple"].State = lifecycle.StateStartFailed
	c.mu.Unlock()
	events, cancel := c.Subscribe("eu-5")
	defer cancel()

	// The commit landed "by other means": straight into the store, the cache
	// never heard of it.
	if _, err := ms.RenameServer(ctx, store.RenameParams{
		OldID: "maple", NewID: "quince",
		NewHostname: "quince.truetick.gg",
		HoldUntil:   time.Now().Add(time.Hour), Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	got, alreadyKeyed, err := c.AdoptRename(ctx, "maple", "quince")
	if err != nil {
		t.Fatalf("AdoptRename: %v", err)
	}
	if alreadyKeyed {
		t.Fatal("alreadyKeyed = true, but the cache still held maple")
	}
	if got.ID != "quince" || got.Hostname != "quince.truetick.gg" {
		t.Fatalf("AdoptRename returned %s / %s, want the store's quince row", got.ID, got.Hostname)
	}
	if _, ok := c.ResolveByID("maple"); ok {
		t.Fatal("old id still in the cache")
	}
	b, ok := c.ResolveByID("quince")
	if !ok {
		t.Fatal("new id not in the cache")
	}
	if b.State != lifecycle.StateStartFailed {
		t.Fatalf("runtime State = %v, want the old entry's StartFailed carried over", b.State)
	}
	for _, host := range []string{"quince.truetick.gg", "maple.truetick.gg"} {
		if b, ok := c.Resolve(host); !ok || b.ID != "quince" {
			t.Fatalf("Resolve(%s) = %+v, %v — want quince", host, b, ok)
		}
	}
	first, second := <-events, <-events
	if first.Kind != "remove" || first.ID != "maple" || second.Kind != "put" || second.ID != "quince" {
		t.Fatalf("node events = %s(%s), %s(%s); want remove(maple), put(quince)", first.Kind, first.ID, second.Kind, second.ID)
	}
	if len(ms.m) != 1 {
		t.Fatalf("store rows = %v — AdoptRename must not write the store", ms.m)
	}
}

// AdoptRename must leave the cache untouched when it cannot read the new row:
// dropping the old entry with nothing to replace it would make the server
// unreachable by every name.
func TestAdoptRenameWithoutANewRowKeepsTheOldEntry(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"maple": {ID: "maple", Hostname: "maple.truetick.gg", Container: "mc_maple", NodeID: "eu-5", State: "hibernated", AccountID: "acc-1"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.AdoptRename(ctx, "maple", "quince"); err == nil {
		t.Fatal("AdoptRename with no quince row in the store: want an error")
	}
	if b, ok := c.Resolve("maple.truetick.gg"); !ok || b.ID != "maple" {
		t.Fatalf("Resolve(maple.truetick.gg) = %+v, %v — the old entry must survive a failed adopt", b, ok)
	}
}

// AdoptRename refuses a row owned by a different account than the entry it
// would replace: the new id then names somebody else's server, and adopting
// it would hand that server the old entry's names (belt-and-braces under the
// API's own committed-check).
func TestAdoptRenameRefusesAnotherAccountsRow(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"maple": {ID: "maple", Hostname: "maple.truetick.gg", Container: "mc_maple", NodeID: "eu-5", State: "hibernated", AccountID: "acc-1"},
		"quince":  {ID: "quince", Hostname: "quince.truetick.gg", Container: "mc_quince", NodeID: "na-1", State: "hibernated", AccountID: "acc-2"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.AdoptRename(ctx, "maple", "quince"); err == nil {
		t.Fatal("AdoptRename onto another account's row: want an error")
	}
	if b, ok := c.Resolve("maple.truetick.gg"); !ok || b.ID != "maple" {
		t.Fatalf("Resolve(maple.truetick.gg) = %+v, %v — want maple untouched", b, ok)
	}
}

// TestRenameServerReindexesCustomDomainHostKey extends the case above with a
// verified custom domain on the OLD id (task-15 review extension, point 3):
// production re-keys server_domains.server_id to the NEW id via the
// ON UPDATE CASCADE FK (migration 0079), so the post-commit GetServer(NewID)
// re-read RenameServer does (the same re-read UpdateHostname relies on, for
// the same reason — see fromStore/store.AliasesWithDomains) must see the
// domain under the new id and re-index its byHost key to the renamed
// backend. memStore.RenameServer mirrors the cascade by moving the
// s.domains entry's ServerID alongside the row.
func TestRenameServerReindexesCustomDomainHostKey(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{
		m: map[string]store.Server{
			"maple": {ID: "maple", Hostname: "maple.truetick.gg", Container: "mc_maple", NodeID: "eu-5", State: "hibernated", CustomDomains: []string{"oaksmp.example"}},
		},
		domains: map[string]store.ServerDomain{
			"oaksmp.example": {Domain: "oaksmp.example", ServerID: "maple", State: store.DomainVerified},
		},
	}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if b, ok := c.Resolve("oaksmp.example"); !ok || b.ID != "maple" {
		t.Fatalf("precondition: Resolve(oaksmp.example) = %+v, %v — want maple", b, ok)
	}

	if _, err := c.RenameServer(ctx, store.RenameParams{
		OldID: "maple", NewID: "quince",
		NewHostname: "quince.truetick.gg",
		HoldUntil:   time.Now().Add(time.Hour), Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if b, ok := c.Resolve("oaksmp.example"); !ok || b.ID != "quince" {
		t.Fatalf("Resolve(oaksmp.example) after rename = %+v, %v — want quince", b, ok)
	}
	// RemoveServerDomain scopes on (domain, serverID) together (task 6 review,
	// finding 2) — if the fake's s.domains entry had NOT followed the row to
	// the new id, this would silently no-op and leave the byHost key dangling
	// forever, exactly the staleness refreshDomainAliasesAndEmit exists to
	// prevent on the ordinary (non-rename) domain-removal path.
	if err := c.RemoveServerDomain(ctx, "quince", "oaksmp.example"); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Resolve("oaksmp.example"); ok {
		t.Fatal("oaksmp.example still resolves after RemoveServerDomain(quince, ...) — domain's ServerID was not re-keyed to the new id")
	}
}

// Task 16b fix round 1, M2: re-adopting a rename the cache is already keyed at
// (a leftover intent re-settled) keeps the live entry's runtime State and says
// so — the API then skips a second server.rename audit row.
func TestAdoptRenameOfAnAlreadyKeyedRenameKeepsTheLiveState(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"quince": {ID: "quince", Hostname: "quince.truetick.gg", Container: "mc_quince", NodeID: "eu-5", State: "hibernated", AccountID: "acc-1",
			HostnameAliases: []string{"maple.truetick.gg"}},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.byID["quince"].State = lifecycle.StateRunning // live, ahead of the row
	c.mu.Unlock()

	got, alreadyKeyed, err := c.AdoptRename(ctx, "maple", "quince")
	if err != nil {
		t.Fatalf("AdoptRename: %v", err)
	}
	if !alreadyKeyed || got.ID != "quince" {
		t.Fatalf("AdoptRename = %s, alreadyKeyed=%v — want quince, already keyed", got.ID, alreadyKeyed)
	}
	b, ok := c.ResolveByID("quince")
	if !ok || b.State != lifecycle.StateRunning {
		t.Fatalf("quince = %+v, %v — the live Running state must survive a re-adoption", b, ok)
	}
	if b, ok := c.Resolve("maple.truetick.gg"); !ok || b.ID != "quince" {
		t.Fatalf("Resolve(maple.truetick.gg) = %+v, %v — the held alias must still resolve", b, ok)
	}
}
