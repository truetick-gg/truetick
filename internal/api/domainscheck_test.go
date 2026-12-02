package api

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeDomainResolver is this file's own domainverify.Resolver fake — same
// shape as domainverify's internal test fake (internal/domainverify/domainverify_test.go),
// which lives in a different package and is unexported, so it can't be
// reused directly. Verify() never touches live DNS in any of these tests.
type fakeDomainResolver struct {
	hosts map[string][]string
	cname map[string]string
	srv   map[string][]*net.SRV
	err   error
}

func (f *fakeDomainResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	v, ok := f.hosts[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return v, nil
}

func (f *fakeDomainResolver) LookupCNAME(_ context.Context, host string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if v, ok := f.cname[host]; ok {
		return v, nil
	}
	return host + ".", nil // stdlib returns the queried name itself when there is no CNAME
}

func (f *fakeDomainResolver) LookupSRV(_ context.Context, _, _, name string) (string, []*net.SRV, error) {
	if f.err != nil {
		return "", nil, f.err
	}
	return "", f.srv[name], nil
}

// blockingResolver blocks its first call until test code closes block, after
// signaling entry on enter exactly once. Used only by
// TestReconcileDomainsReleasesNodeLockBeforeDNSCall and
// TestAddServerDomainDetachedCheckDoesNotBlockTheRequest, to observe state
// WHILE a DNS call is in flight.
type blockingResolver struct {
	enter chan struct{}
	block chan struct{}
	once  sync.Once
}

func (b *blockingResolver) LookupCNAME(_ context.Context, host string) (string, error) {
	b.once.Do(func() { close(b.enter) })
	<-b.block
	return host + ".", nil
}
func (b *blockingResolver) LookupSRV(_ context.Context, _, _, _ string) (string, []*net.SRV, error) {
	return "", nil, nil
}
func (b *blockingResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

// seedDomainRow inserts a server_domains row directly into fc.domains,
// bypassing AddServerDomain's whole RPC gate stack — ReconcileDomains's own
// tests only care about state transitions on a row that already exists, not
// how the row got there (that is domains_test.go's job).
func seedDomainRow(fc *fakeCache, d store.ServerDomain) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if fc.domains == nil {
		fc.domains = map[string]store.ServerDomain{}
	}
	fc.domains[d.Domain] = d
	if d.State == store.DomainVerified {
		v := fc.m[d.ServerID]
		if !slices.Contains(v.CustomDomains, d.Domain) {
			v.CustomDomains = append(v.CustomDomains, d.Domain)
		}
		fc.m[d.ServerID] = v
	}
}

func domainRow(fc *fakeCache, domain string) store.ServerDomain {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.domains[domain]
}

// domainCount returns len(fc.domains) under fc.mu — same reasoning as
// domainRow: a test that calls AddServerDomain and then asserts on
// fc.domains directly races kickDomainCheck's detached first-look goroutine
// (domainscheck.go), which writes through the SAME lock. Used by
// domains_test.go's gate tests (I3, whole-branch review — this only became a
// reliably-reproducing race once newDomainSvc started using a fast in-memory
// fake resolver instead of the real net.Resolver, which used to make the
// detached goroutine's write arrive well after the test itself returned).
func domainCount(fc *fakeCache) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return len(fc.domains)
}

// serverRow returns fc.m[id] under fc.mu — same reasoning as domainRow,
// for tests that read a server's CustomDomains right after AddServerDomain.
func serverRow(fc *fakeCache, id string) store.Server {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.m[id]
}

// seedDomainOwner registers the account's email with fakeAuth, so
// sendDomainFailedLetter can resolve a recipient, and wires a fakeMailer,
// returning it for assertions.
func seedDomainOwner(svc *Service, accountID, email string) *fakeMailer {
	svc.auth.(*fakeAuth).users[email] = store.User{ID: "u-" + accountID, Email: email, AccountID: accountID}
	fm := &fakeMailer{}
	svc.mailer = fm
	return fm
}

// --- TestReconcileDomainsPromotesPending ---
//
// A pending domain that now points at us becomes verified, and only then
// becomes an address (store.AliasesWithDomains/fakeCache.CustomDomains only
// fold in VERIFIED domains — TestAddServerDomainStartsPending pins the same
// invariant from the other side).
func TestReconcileDomainsPromotesPending(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	svc.SetCustomDomainConfig(10, 3, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "mc.oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainPending})
	svc.domainResolver = &fakeDomainResolver{cname: map[string]string{"mc.oaksmp.example": "s1.truetick.gg."}}

	if err := svc.ReconcileDomains(context.Background()); err != nil {
		t.Fatalf("ReconcileDomains: %v", err)
	}
	got := domainRow(fc, "mc.oaksmp.example")
	if got.State != store.DomainVerified {
		t.Fatalf("state = %q, want %q", got.State, store.DomainVerified)
	}
	if !slices.Contains(fc.m["s1"].CustomDomains, "mc.oaksmp.example") {
		t.Fatalf("promoted domain not projected as an alias: %+v", fc.m["s1"].CustomDomains)
	}
}

// Review finding: a platform-initiated change to a customer's public
// address wrote no audit row at all. A pending -> verified TRANSITION must.
func TestReconcileDomainsAuditsPromotion(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	svc.SetCustomDomainConfig(10, 3, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "mc.oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainPending})
	svc.domainResolver = &fakeDomainResolver{cname: map[string]string{"mc.oaksmp.example": "s1.truetick.gg."}}
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if err := svc.ReconcileDomains(context.Background()); err != nil {
		t.Fatalf("ReconcileDomains: %v", err)
	}
	if !as.hasAction("s1", "domain.verified") {
		t.Fatal("no domain.verified audit row for the promotion")
	}

	// A LATER steady-state pass (still verified, still resolving — no
	// transition) must NOT write a second audit row: the timeline would
	// otherwise gain one entry per healthy domain on every tick forever.
	if err := svc.ReconcileDomains(context.Background()); err != nil {
		t.Fatalf("ReconcileDomains (steady-state pass): %v", err)
	}
	n := 0
	for _, e := range as.inserted {
		if e.ServerID == "s1" && e.Action == "domain.verified" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("domain.verified audit rows = %d, want exactly 1 (only the transition, not the steady-state pass)", n)
	}
}

// Same promotion, but via the bare-A-record path against s1's OWN node's IP
// (C1, whole-branch review: scoped to that one node, never the whole fleet)
// — proves ReconcileDomains actually wires the node-IP snapshot into the
// Target, not just the CNAME/hostname half domainverify's own unit tests
// already cover.
func TestReconcileDomainsPromotesPendingViaARecord(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	svc.SetCustomDomainConfig(10, 3, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainPending})
	v := fc.m["s1"]
	v.NodeID = "eu-1"
	fc.m["s1"] = v
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", PublicIP: "203.0.113.20"},
		{ID: "eu-2", Region: "eu", State: "cordoned", PublicIP: "203.0.113.9"}, // non-active: must NOT count
	})
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"203.0.113.20"}}}

	if err := svc.ReconcileDomains(context.Background()); err != nil {
		t.Fatalf("ReconcileDomains: %v", err)
	}
	if got := domainRow(fc, "oaksmp.example").State; got != store.DomainVerified {
		t.Fatalf("state = %q, want %q", got, store.DomainVerified)
	}
}

// C1 (CRITICAL, whole-branch review): an A record on a DIFFERENT active node
// in the fleet must NOT verify. Before the fix, ReconcileDomains handed
// EVERY domain the whole fleet's active IPs (the old activeNodeIPs), so a
// domain whose A record happened to match some other customer's node — not
// the node s1's own server actually runs on — would wrongly promote to
// verified and the panel would report "Working" for a domain whose every
// join is refused: an agent node's AgentStore.ResolveByHost only knows its
// OWN servers, and the control node's enrichBackend returns a container
// address on a REMOTE host, unreachable from here. MigrateServer makes this
// routine, not academic: after a migration, the customer's A record still
// points at the OLD (still active) node forever, and this exact scenario is
// what would keep it silently "verified".
func TestReconcileDomainsRefusesARecordOnADifferentNode(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	svc.SetCustomDomainConfig(10, 3, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	v := fc.m["s1"]
	v.NodeID = "eu-1" // s1 lives on eu-1 ...
	fc.m["s1"] = v
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainPending})
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", PublicIP: "203.0.113.20"},
		{ID: "eu-2", Region: "eu", State: "active", PublicIP: "203.0.113.9"}, // a DIFFERENT active node
	})
	// ... but the A record points at eu-2 — active, and in the fleet, but
	// NOT the node this domain's own server actually runs on.
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"203.0.113.9"}}}

	if err := svc.ReconcileDomains(context.Background()); err != nil {
		t.Fatalf("ReconcileDomains: %v", err)
	}
	got := domainRow(fc, "oaksmp.example")
	if got.State != store.DomainPending {
		t.Fatalf("state = %q, want still %q — an A record on a DIFFERENT node must not verify", got.State, store.DomainPending)
	}
	if got.LastError != "not_pointing_at_us" {
		t.Fatalf("LastError = %q, want %q", got.LastError, "not_pointing_at_us")
	}
}

// Same bug, the OTHER entry point: AddServerDomain's detached first-look
// kick (kickDomainCheck) must scope to srv's own node too, not just
// ReconcileDomains' sweep.
func TestAddServerDomainDetachedCheckRefusesARecordOnADifferentNode(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	v := fc.m["s1"]
	v.NodeID = "eu-1"
	fc.m["s1"] = v
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", PublicIP: "203.0.113.20"},
		{ID: "eu-2", Region: "eu", State: "active", PublicIP: "203.0.113.9"},
	})
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"203.0.113.9"}}}

	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatal(err)
	}
	// The detached check's OUTCOME differs between the bug and the fix (the
	// bug promotes to verified; the fix leaves it pending with a fresh
	// LastError), so wait for EITHER — a wait on just one of them would time
	// out under the other.
	waitFor(t, 2*time.Second, func() bool {
		r := domainRow(fc, "oaksmp.example")
		return r.LastError != "" || r.State == store.DomainVerified
	})
	got := domainRow(fc, "oaksmp.example")
	if got.State != store.DomainPending {
		t.Fatalf("state = %q, want still %q — an A record on a DIFFERENT node must not verify", got.State, store.DomainPending)
	}
	if got.LastError != "not_pointing_at_us" {
		t.Fatalf("LastError = %q, want %q", got.LastError, "not_pointing_at_us")
	}
}

// --- TestReconcileDomainsToleratesSingleFailure ---
//
// One (or two) failed checks does not unbind a working domain — DNS has bad
// minutes. Only failuresBeforeDemote CONSECUTIVE failures do.
func TestReconcileDomainsToleratesSingleFailure(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	const failuresBeforeDemote = 3
	svc.SetCustomDomainConfig(10, failuresBeforeDemote, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainVerified})
	fm := seedDomainOwner(svc, "acc-A", "owner@x.com")
	// Points nowhere we recognise.
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"9.9.9.9"}}}

	for i := 0; i < failuresBeforeDemote-1; i++ {
		if err := svc.ReconcileDomains(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	if got := domainRow(fc, "oaksmp.example").State; got != store.DomainVerified {
		t.Fatalf("after %d of %d failures: state = %q, want still %q", failuresBeforeDemote-1, failuresBeforeDemote, got, store.DomainVerified)
	}
	if len(fm.sent) != 0 {
		t.Fatalf("no demotion happened yet, but %d email(s) were sent", len(fm.sent))
	}
}

// --- TestReconcileDomainsDemotesAfterConsecutiveFailures ---
func TestReconcileDomainsDemotesAfterConsecutiveFailures(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	const failuresBeforeDemote = 3
	svc.SetCustomDomainConfig(10, failuresBeforeDemote, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainVerified})
	fm := seedDomainOwner(svc, "acc-A", "owner@x.com")
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"9.9.9.9"}}}

	for i := 0; i < failuresBeforeDemote; i++ {
		if err := svc.ReconcileDomains(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	got := domainRow(fc, "oaksmp.example")
	if got.State != store.DomainFailed {
		t.Fatalf("after %d consecutive failures: state = %q, want %q", failuresBeforeDemote, got.State, store.DomainFailed)
	}
	if slices.Contains(fc.m["s1"].CustomDomains, "oaksmp.example") {
		t.Fatalf("demoted domain still projected as an alias: %+v", fc.m["s1"].CustomDomains)
	}
	if len(fm.sent) != 1 {
		t.Fatalf("emails sent = %d, want exactly 1", len(fm.sent))
	}
	if fm.sent[0].to != "owner@x.com" {
		t.Fatalf("email sent to %q, want the domain's account owner", fm.sent[0].to)
	}
}

// Review finding: with no audit trail, there was no way to tell whether
// this loop had ever demoted anything. detail carries the machine code the
// reviewer asked for, alongside the domain (a server can hold several).
func TestReconcileDomainsAuditsDemotion(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	const failuresBeforeDemote = 3
	svc.SetCustomDomainConfig(10, failuresBeforeDemote, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainVerified})
	seedDomainOwner(svc, "acc-A", "owner@x.com")
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"9.9.9.9"}}}
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	for i := 0; i < failuresBeforeDemote; i++ {
		if err := svc.ReconcileDomains(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	if !as.hasAction("s1", "domain.failed") {
		t.Fatal("no domain.failed audit row for the demotion")
	}
	var detail string
	for _, e := range as.inserted {
		if e.ServerID == "s1" && e.Action == "domain.failed" {
			detail = e.Detail
		}
	}
	if !strings.Contains(detail, "oaksmp.example") || !strings.Contains(detail, "not_pointing_at_us") {
		t.Fatalf("domain.failed detail = %q, want it to name the domain and the machine code", detail)
	}
}

// Demotion must still WRITE the state change even when no domain is
// configured (s.domain == "") — only the email is skipped, because
// PrimaryHostname's bare-id fallback is not a name to hand a customer
// (domainSetupFor's CnameTarget guard uses the same reasoning).
func TestReconcileDomainsDemotesWithoutEmailWhenDomainUnconfigured(t *testing.T) {
	svc, fc := newDomainSvc() // SetDomain never called -> s.domain == ""
	const failuresBeforeDemote = 3
	svc.SetCustomDomainConfig(10, failuresBeforeDemote, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainVerified})
	fm := seedDomainOwner(svc, "acc-A", "owner@x.com")
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"9.9.9.9"}}}

	for i := 0; i < failuresBeforeDemote; i++ {
		if err := svc.ReconcileDomains(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	if got := domainRow(fc, "oaksmp.example").State; got != store.DomainFailed {
		t.Fatalf("state = %q, want %q (the demotion itself must still happen)", got, store.DomainFailed)
	}
	if len(fm.sent) != 0 {
		t.Fatalf("emails sent = %d, want 0 (no real hostname to offer without s.domain configured)", len(fm.sent))
	}
}

// --- TestReconcileDomainsIgnoresResolverTimeouts ---
//
// A resolver timeout is not evidence that the customer's DNS changed, so it
// must never count toward demotion, no matter how many passes see it.
func TestReconcileDomainsIgnoresResolverTimeouts(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	svc.SetCustomDomainConfig(10, 3, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainVerified})
	fm := seedDomainOwner(svc, "acc-A", "owner@x.com")
	svc.domainResolver = &fakeDomainResolver{err: context.DeadlineExceeded}

	for i := 0; i < 5; i++ {
		if err := svc.ReconcileDomains(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	row := domainRow(fc, "oaksmp.example")
	if row.State != store.DomainVerified {
		t.Fatalf("after 5 timeout passes: state = %q, want still %q", row.State, store.DomainVerified)
	}
	// review finding: assert NO write happened at all, not just that state
	// survived — a regression that wrote back verified/resolve_timeout would
	// leak a machine code into a field the panel renders directly
	// (toPBServerDomain's LastError), and the state-only assertion above
	// would not catch it.
	if row.LastError != "" {
		t.Fatalf("LastError = %q after resolver-timeout passes, want still empty (resolve_timeout must not be written anywhere)", row.LastError)
	}
	if len(fm.sent) != 0 {
		t.Fatalf("resolver timeouts must never send the demotion email, got %d", len(fm.sent))
	}
}

// --- TestReconcileDomainsRecoversFailedDomain ---
//
// Recovery is automatic: the same pass that would otherwise demote it
// promotes a FAILED domain back to verified the moment it resolves again.
func TestReconcileDomainsRecoversFailedDomain(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	svc.SetCustomDomainConfig(10, 3, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "mc.oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainFailed, LastError: "not_pointing_at_us"})
	fm := seedDomainOwner(svc, "acc-A", "owner@x.com")
	svc.domainResolver = &fakeDomainResolver{cname: map[string]string{"mc.oaksmp.example": "s1.truetick.gg."}}

	if err := svc.ReconcileDomains(context.Background()); err != nil {
		t.Fatalf("ReconcileDomains: %v", err)
	}
	got := domainRow(fc, "mc.oaksmp.example")
	if got.State != store.DomainVerified {
		t.Fatalf("state = %q, want %q", got.State, store.DomainVerified)
	}
	if got.LastError != "" {
		t.Fatalf("LastError = %q, want cleared on recovery", got.LastError)
	}
	if !slices.Contains(fc.m["s1"].CustomDomains, "mc.oaksmp.example") {
		t.Fatalf("recovered domain not projected as an alias: %+v", fc.m["s1"].CustomDomains)
	}
	// Recovery must not re-mail: no demotion happened on THIS pass.
	if len(fm.sent) != 0 {
		t.Fatalf("recovery sent %d email(s), want 0", len(fm.sent))
	}
}

// --- Self-review: counter reset ---
//
// The consecutive-failure counter must reset on a success, not merely stay
// below threshold cumulatively. 2 failures + 1 success + 2 more failures
// must NOT demote at failuresBeforeDemote=3: if the counter did not reset,
// the cumulative total (4) would incorrectly cross the threshold.
func TestReconcileDomainsCounterResetsOnSuccess(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	const failuresBeforeDemote = 3
	svc.SetCustomDomainConfig(10, failuresBeforeDemote, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainVerified})
	v := fc.m["s1"]
	v.NodeID = "eu-1"
	fc.m["s1"] = v
	fm := seedDomainOwner(svc, "acc-A", "owner@x.com")

	failing := &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"9.9.9.9"}}}
	// s1 lives on eu-1 (C1, whole-branch review: scoped to that node only).
	passing := &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"203.0.113.20"}}}
	svc.SetNodeRegistry([]store.Node{{ID: "eu-1", Region: "eu", State: "active", PublicIP: "203.0.113.20"}})

	run := func(r *fakeDomainResolver) {
		t.Helper()
		svc.domainResolver = r
		if err := svc.ReconcileDomains(context.Background()); err != nil {
			t.Fatalf("ReconcileDomains: %v", err)
		}
	}
	run(failing)
	run(failing)
	run(passing) // success — must reset the streak to 0
	run(failing)
	run(failing) // cumulative 4th failure since the row was seeded, but only 2nd since the reset

	if got := domainRow(fc, "oaksmp.example").State; got != store.DomainVerified {
		t.Fatalf("state = %q, want still %q (the success must have reset the failure streak)", got, store.DomainVerified)
	}
	if len(fm.sent) != 0 {
		t.Fatalf("no demotion should have happened, but %d email(s) were sent", len(fm.sent))
	}
}

// --- Task 6 review, finding 3(b): seed the streak from persisted evidence ---
//
// A restart forgets the in-memory counter, but server_domains.last_error is
// written on every failing pass (the steady-state write) and survives the
// restart. A verified row whose LastError is ALREADY non-empty the first
// time this process observes it is proof at least one failure already
// happened before this process started, so it must demote after one FEWER
// failing pass than a row with no such history (TestReconcileDomainsDemotesAfterConsecutiveFailures,
// which needs the full failuresBeforeDemote passes because its seeded row's
// LastError starts empty).
func TestReconcileDomainsSeedsStreakFromPersistedLastError(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	const failuresBeforeDemote = 3
	svc.SetCustomDomainConfig(10, failuresBeforeDemote, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	// LastError already set: evidence of a failure this (fresh) process's
	// in-memory counter knows nothing about.
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainVerified, LastError: "not_pointing_at_us"})
	fm := seedDomainOwner(svc, "acc-A", "owner@x.com")
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"9.9.9.9"}}}

	for i := 0; i < failuresBeforeDemote-1; i++ {
		if err := svc.ReconcileDomains(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	if got := domainRow(fc, "oaksmp.example").State; got != store.DomainFailed {
		t.Fatalf("state = %q after only %d passes, want %q (seeded from the row's persisted LastError)", got, failuresBeforeDemote-1, store.DomainFailed)
	}
	if len(fm.sent) != 1 {
		t.Fatalf("emails sent = %d, want exactly 1", len(fm.sent))
	}
}

// A clean row (LastError started empty) must NOT get the seed — it needs
// the full failuresBeforeDemote passes, same as
// TestReconcileDomainsDemotesAfterConsecutiveFailures. Pins the "only the
// FIRST observation, and only with real evidence" boundary from the other
// side: one fewer failing pass than the seeded case above must NOT be
// enough here.
func TestReconcileDomainsCleanRowIsNotSeeded(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	const failuresBeforeDemote = 3
	svc.SetCustomDomainConfig(10, failuresBeforeDemote, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainVerified}) // LastError == ""
	fm := seedDomainOwner(svc, "acc-A", "owner@x.com")
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"9.9.9.9"}}}

	for i := 0; i < failuresBeforeDemote-1; i++ {
		if err := svc.ReconcileDomains(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	if got := domainRow(fc, "oaksmp.example").State; got != store.DomainVerified {
		t.Fatalf("state = %q after %d passes on a CLEAN row, want still %q (no evidence to seed from)", got, failuresBeforeDemote-1, store.DomainVerified)
	}
	if len(fm.sent) != 0 {
		t.Fatalf("no demotion should have happened yet, but %d email(s) were sent", len(fm.sent))
	}
}

// --- Self-review: letter sent exactly once ---
func TestReconcileDomainsLetterSentExactlyOnce(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	const failuresBeforeDemote = 3
	svc.SetCustomDomainConfig(10, failuresBeforeDemote, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainVerified})
	fm := seedDomainOwner(svc, "acc-A", "owner@x.com")
	svc.domainResolver = &fakeDomainResolver{hosts: map[string][]string{"oaksmp.example": {"9.9.9.9"}}}

	for i := 0; i < failuresBeforeDemote+4; i++ { // demote, then keep failing well past it
		if err := svc.ReconcileDomains(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	if got := domainRow(fc, "oaksmp.example").State; got != store.DomainFailed {
		t.Fatalf("state = %q, want %q", got, store.DomainFailed)
	}
	if len(fm.sent) != 1 {
		t.Fatalf("emails sent across %d failing passes = %d, want exactly 1", failuresBeforeDemote+4, len(fm.sent))
	}
}

// --- Self-review: node-IP snapshot released before the DNS call ---
func TestReconcileDomainsReleasesNodeLockBeforeDNSCall(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	svc.SetCustomDomainConfig(10, 3, 0)
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainRow(fc, store.ServerDomain{Domain: "slow.example", ServerID: "s1", AccountID: "acc-A", State: store.DomainPending})
	svc.SetNodeRegistry([]store.Node{{ID: "eu-1", Region: "eu", State: "active", PublicIP: "10.0.0.1"}})

	br := &blockingResolver{enter: make(chan struct{}), block: make(chan struct{})}
	svc.domainResolver = br

	done := make(chan struct{})
	go func() {
		_ = svc.ReconcileDomains(context.Background())
		close(done)
	}()

	select {
	case <-br.enter:
	case <-time.After(2 * time.Second):
		t.Fatal("DNS lookup never started")
	}

	// A fresh RLock must succeed immediately WHILE the DNS call is in
	// flight — proving ReconcileDomains released nodeMu before calling into
	// the resolver, same discipline as ReconcileDNS (dnsreconcile.go).
	lockAcquired := make(chan struct{})
	go func() {
		svc.nodeMu.RLock()
		svc.nodeMu.RUnlock()
		close(lockAcquired)
	}()
	select {
	case <-lockAcquired:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("nodeMu still held during the DNS call")
	}

	close(br.block)
	<-done
}

// --- Detached first check (AddServerDomain) ---

// A freshly added pending domain gets checked without anyone calling
// ReconcileDomains — AddServerDomain kicks a detached first look.
func TestAddServerDomainKicksDetachedFirstCheck(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	svc.domainResolver = &fakeDomainResolver{cname: map[string]string{"mc.oaksmp.example": "s1.truetick.gg."}}

	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "mc.oaksmp.example"}); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 2*time.Second, func() bool {
		return domainRow(fc, "mc.oaksmp.example").State == store.DomainVerified
	})
}

// auditEntryFor returns the first inserted audit row matching (serverID,
// action), read under the fake's own lock — shared by tests that need to
// inspect a row's fields, not just whether one exists (hasAction).
func auditEntryFor(as *fakeAuditStore, serverID, action string) (store.AuditEntry, bool) {
	as.mu.Lock()
	defer as.mu.Unlock()
	for _, e := range as.inserted {
		if e.ServerID == serverID && e.Action == action {
			return e, true
		}
	}
	return store.AuditEntry{}, false
}

// The detached first check builds its own synthetic ServerDomain row (it
// runs before ReconcileDomains would ever read the real one back from the
// store) — that row must carry the real AccountID, not the zero value, or a
// domain that verifies on its very first look (the common, fast case) gets
// a domain.verified audit row silently attributed to no one.
func TestAddServerDomainDetachedFirstCheckAuditsWithRealAccountID(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	svc.domainResolver = &fakeDomainResolver{cname: map[string]string{"mc.oaksmp.example": "s1.truetick.gg."}}
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "mc.oaksmp.example"}); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 2*time.Second, func() bool {
		return domainRow(fc, "mc.oaksmp.example").State == store.DomainVerified
	})
	waitFor(t, 2*time.Second, func() bool {
		_, ok := auditEntryFor(as, "s1", "domain.verified")
		return ok
	})
	e, _ := auditEntryFor(as, "s1", "domain.verified")
	if e.AccountID != "acc-A" {
		t.Fatalf("domain.verified audit row AccountID = %q, want %q", e.AccountID, "acc-A")
	}
}

// The detached check must never make AddServerDomain itself wait on DNS —
// review note: AddServerDomain now runs inside s.ctl.WithServerLock, and DNS
// must never run while that lock is held.
func TestAddServerDomainDetachedCheckDoesNotBlockTheRequest(t *testing.T) {
	svc, _ := newDomainSvc()
	svc.SetDomain("truetick.gg")
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	br := &blockingResolver{enter: make(chan struct{}, 1), block: make(chan struct{})}
	defer close(br.block) // let the leaked detached goroutine finish after the test returns
	svc.domainResolver = br

	start := time.Now()
	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "mc.oaksmp.example"}); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("AddServerDomain took %s — the first check must be detached, not inline", elapsed)
	}
}

// --- Task 7 fix round 1: recheckDomain wires store.HeldHostnames in ---
//
// After a rename, the customer's CNAME (or SRV) record still names the
// server's OLD primary hostname — a held alias (ADR-0083, spec §7). This
// pins the three lines in recheckDomain (domainscheck.go, reading
// s.cache.GetServer then store.HeldHostnames(srv) into
// target.AlsoHostnames): remove them and quince's CNAME case below falls
// through to the A-record fallback and quince2's SRV-only case fails
// outright (SRV-only customers have no fallback to land on — the brief's
// own "why"), because AlsoHostnames would be empty and domainverify.Verify
// would only ever accept each server's CURRENT hostname.
//
// nohold is the negative control: it CNAMEs to the exact same held-shaped
// name quince holds, but never claims it as an alias itself — proving the
// wiring reads THAT domain row's own ServerID (never some other server's
// aliases, never a global set) stays pending regardless of the fix.
func TestReconcileDomainsAcceptsRenamedServersHeldHostname(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	svc.SetCustomDomainConfig(10, 3, 0)

	// Positive, CNAME: quince holds maple.truetick.gg as a former
	// primary (store.IsFormerPrimaryHostname's shape) — the customer's CNAME
	// still names it.
	seedDomainServer(t, svc, "quince", "acc-A", "flat")
	v := fc.m["quince"]
	v.Hostname = "quince.truetick.gg"
	v.HostnameAliases = []string{"maple.truetick.gg"}
	fc.m["quince"] = v
	seedDomainRow(fc, store.ServerDomain{Domain: "play.example.com", ServerID: "quince", AccountID: "acc-A", State: store.DomainPending})

	// Positive, SRV-only: same shape, but via an SRV record on the
	// Minecraft port instead of a CNAME.
	seedDomainServer(t, svc, "quince2", "acc-A", "flat")
	v2 := fc.m["quince2"]
	v2.Hostname = "quince2.truetick.gg"
	v2.HostnameAliases = []string{"maple2.truetick.gg"}
	fc.m["quince2"] = v2
	seedDomainRow(fc, store.ServerDomain{Domain: "srv.example.com", ServerID: "quince2", AccountID: "acc-A", State: store.DomainPending})

	// Negative control: CNAMEs to quince's held name, but this row belongs
	// to a DIFFERENT server that never held it.
	seedDomainServer(t, svc, "nohold", "acc-A", "flat")
	v3 := fc.m["nohold"]
	v3.Hostname = "nohold.truetick.gg"
	fc.m["nohold"] = v3
	seedDomainRow(fc, store.ServerDomain{Domain: "play-nohold.example.com", ServerID: "nohold", AccountID: "acc-A", State: store.DomainPending})

	svc.domainResolver = &fakeDomainResolver{
		cname: map[string]string{
			"play.example.com":        "maple.truetick.gg.",
			"play-nohold.example.com": "maple.truetick.gg.",
		},
		srv: map[string][]*net.SRV{
			"srv.example.com": {{Target: "maple2.truetick.gg.", Port: 25565}},
		},
	}

	if err := svc.ReconcileDomains(context.Background()); err != nil {
		t.Fatalf("ReconcileDomains: %v", err)
	}

	if got := domainRow(fc, "play.example.com").State; got != store.DomainVerified {
		t.Fatalf("CNAME to held name: state = %q, want %q", got, store.DomainVerified)
	}
	if got := domainRow(fc, "srv.example.com").State; got != store.DomainVerified {
		t.Fatalf("SRV to held name: state = %q, want %q", got, store.DomainVerified)
	}
	if got := domainRow(fc, "play-nohold.example.com").State; got != store.DomainPending {
		t.Fatalf("CNAME to a name this server never held: state = %q, want still %q", got, store.DomainPending)
	}
}
