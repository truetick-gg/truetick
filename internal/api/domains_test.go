package api

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// newDomainSvc builds a service and fakeCache for custom-domain tests,
// mirroring the pattern used in extraports_test.go (newExtraPortSvc).
func newDomainSvc() (*Service, *fakeCache) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	// I3 (whole-branch review): NewService installs &net.Resolver{} by
	// default. Left unset, every AddServerDomain call in this file fires
	// kickDomainCheck's detached goroutine, which would issue REAL
	// LookupCNAME/LookupSRV/LookupHost calls against live DNS from inside
	// `go test` — including for oaksmp.example, a real customer's domain with a
	// real A record on one of our EU nodes, exercised here about twenty
	// times. domainscheck_test.go's own service constructions all overwrite
	// this per-test; this shared constructor didn't. The fake here always
	// answers NXDOMAIN (no entries in any of its maps), which is fine —
	// nothing in this file asserts on the OUTCOME of the detached check,
	// only on the synchronous RPC response.
	svc.domainResolver = &fakeDomainResolver{}
	return svc, fc
}

// seedDomainServer creates a flat-plan server owned by acc via CreateServer
// (so ownership/account-scoping is real, not hand-wired into the fake) and
// leaves the domain config generous enough that a single add always has room,
// unless the test overrides it.
func seedDomainServer(t *testing.T, svc *Service, id, acc, plan string) {
	t.Helper()
	svc.SetCustomDomainConfig(10, 3, 0)
	if _, err := svc.CreateServer(ownerCtx(acc), &pb.CreateServerRequest{
		Id: id, Hostname: id + ".h", Container: "mc_" + id, RamMb: 2048, Plan: plan, AccountId: acc,
	}); err != nil {
		t.Fatalf("seed CreateServer(%s): %v", id, err)
	}
}

// Not the caller's server: refused before anything else happens.
func TestAddServerDomainRefusesForeignServer(t *testing.T) {
	svc, _ := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")

	_, err := svc.AddServerDomain(ownerCtx("acc-B"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("cross-tenant add: code = %v, want NotFound", status.Code(err))
	}
}

// I4 (whole-branch review): a server attached to a network (ADR-0050) routes
// by PORT, not hostname — a custom domain (a hostname mechanism) can never
// reach it. The panel hides the "Custom domains" tab when networkId is set
// (ServerSettings.tsx), but that's not a gate: a ttk_ API key, the CLI, or
// MCP can still call this RPC directly, and without a server-side refusal
// the ticker would happily verify the domain (DNS knows nothing about
// network membership) and the panel would report "Working" for an address
// that resolves to nothing.
func TestAddServerDomainRefusesNetworkMember(t *testing.T) {
	svc, fc := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	v := fc.m["s1"]
	v.NetworkID = "net-1"
	fc.m["s1"] = v

	_, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("network member AddServerDomain: code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "network") {
		t.Fatalf("message = %q, want it to mention network routing (distinguishes this refusal from the plan/email/limit gates, which also answer FailedPrecondition)", err.Error())
	}
	if n := domainCount(fc); n != 0 {
		t.Fatalf("domain claimed despite the network gate: %d domain(s)", n)
	}
}

// A server that is NOT a network member must still succeed — the gate above
// must not become an accidental blanket refusal.
func TestAddServerDomainAllowsNonNetworkMember(t *testing.T) {
	svc, _ := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat") // NetworkID left "" by seedDomainServer/CreateServer

	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatalf("non-network-member AddServerDomain: %v", err)
	}
}

// Allowlist, not blocklist (same reasoning as AddServerPort/ADR-0055): free
// and any unrecognised plan value are refused by default.
func TestAddServerDomainPlanAllowlist(t *testing.T) {
	refused := []string{"free", "trial", ""}
	for i, plan := range refused {
		svc, fc := newDomainSvc()
		id := "s-refuse"
		seedDomainServer(t, svc, id, "acc-A", "flat")
		v := fc.m[id]
		v.Plan = plan
		fc.m[id] = v

		_, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: id, Domain: "oaksmp.example"})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("case %d plan %q: code = %v, want FailedPrecondition", i, plan, status.Code(err))
		}
		if !strings.Contains(err.Error(), "paid plan") {
			t.Fatalf("case %d plan %q: message = %q, want it to mention \"paid plan\" (distinguishes this refusal from the email/limit gates, which also answer FailedPrecondition)", i, plan, err.Error())
		}
	}

	allowed := []string{"flat", "metered"}
	for i, plan := range allowed {
		svc, _ := newDomainSvc()
		id := "s-allow"
		seedDomainServer(t, svc, id, "acc-A", plan)

		if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: id, Domain: "oaksmp.example"}); err != nil {
			t.Fatalf("case %d plan %q: unexpected error: %v", i, plan, err)
		}
	}
}

// The gate must refuse BEFORE validating the body. A same-tenant caller with
// no acting user (the panel-caller shape TestDeleteServerRejectsCallerWithoutUserID
// pins for exactly this reason) sending a deliberately invalid domain must
// come back PermissionDenied from the OWNERSHIP gate, not InvalidArgument —
// InvalidArgument would mean the request reached domain validation, i.e. the
// ownership gate was open. Same instrument as the ADR-0078 staff-role QA.
func TestAddServerDomainGateRefusesBeforeValidation(t *testing.T) {
	svc, _ := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")

	_, err := svc.AddServerDomain(panelNoUserCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "!!! not a domain !!!"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", status.Code(err))
	}
}

// Our own zone can never be claimed as a customer domain.
func TestAddServerDomainRefusesOurOwnDomain(t *testing.T) {
	for _, d := range []string{"truetick.gg", "anything.truetick.gg", "TRUETICK.GG"} {
		svc, _ := newDomainSvc()
		svc.SetDomain("truetick.gg")
		seedDomainServer(t, svc, "s1", "acc-A", "flat")

		_, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: d})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("domain %q: code = %v, want InvalidArgument", d, status.Code(err))
		}
	}
}

// A name already held by another server is a conflict, not an internal error.
func TestAddServerDomainRefusesTakenDomain(t *testing.T) {
	svc, _ := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	seedDomainServer(t, svc, "s2", "acc-B", "flat")

	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	_, err := svc.AddServerDomain(ownerCtx("acc-B"), &pb.AddServerDomainRequest{Id: "s2", Domain: "oaksmp.example"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("second claim: code = %v, want AlreadyExists", status.Code(err))
	}
}

func TestAddServerDomainEnforcesPerServerLimit(t *testing.T) {
	svc, _ := newDomainSvc()
	svc.SetCustomDomainConfig(3, 3, 0)
	if _, err := svc.CreateServer(ownerCtx("acc-A"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "s1.h", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "acc-A",
	}); err != nil {
		t.Fatal(err)
	}

	for i, d := range []string{"one.example", "two.example", "three.example"} {
		if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: d}); err != nil {
			t.Fatalf("add #%d (%s): %v", i, d, err)
		}
	}
	_, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "four.example"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("4th add: code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "at most") {
		t.Fatalf("4th add: message = %q, want it to mention \"at most\" (distinguishes this refusal from the plan/email gates, which also answer FailedPrecondition)", err.Error())
	}
}

// Metered needs a verified email, exactly like AddServerPort and StartServer:
// otherwise a throwaway account binds a public name for free.
func TestAddServerDomainMeteredRequiresVerifiedEmail(t *testing.T) {
	svc, _ := newDomainSvc()
	svc.SetCustomDomainConfig(10, 3, 0)
	svc.emailVerifyRequired = true // fakeAuth.verified is nil -> EmailVerified == false
	if _, err := svc.CreateServer(ownerCtx("acc-A"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "s1.h", Container: "mc_s1", RamMb: 2048, AccountId: "acc-A",
		// Plan omitted -> defaults to "metered".
	}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unverified metered: code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "verify your email") {
		t.Fatalf("unverified metered: message = %q, want it to mention \"verify your email\" (distinguishes this refusal from the plan/limit gates, which also answer FailedPrecondition)", err.Error())
	}

	svc.auth.(*fakeAuth).verified = map[string]bool{"acc-A": true}
	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatalf("verified metered: %v", err)
	}
}

// The row starts pending. It must not be projected as an address until the
// verifier has actually seen the DNS.
func TestAddServerDomainStartsPending(t *testing.T) {
	svc, fc := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")

	out, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Domains) != 1 || out.Domains[0].State != store.DomainPending {
		t.Fatalf("domains = %+v, want one row in state %q", out.Domains, store.DomainPending)
	}
	// Shape guard, not real coverage: fakeCache.AddServerDomain never
	// touches CustomDomains at all, so nothing here could make this
	// assertion fail — the real coverage for "pending is not yet an alias"
	// is TestServerDomainWriteThroughEmitsPutAndTracksAliasLifecycle
	// (internal/registry/domains_test.go), which exercises the real
	// write-through Cache and actually flips a domain through
	// pending -> verified -> removed. Kept (not deleted) as documentation of
	// the shape this fake models. Read through serverRow (fc.mu-locked, not
	// fc.m["s1"] directly): AddServerDomain's detached first-look goroutine
	// (kickDomainCheck) may still be writing fc.m/fc.domains at this point
	// (I3, whole-branch review).
	if len(serverRow(fc, "s1").CustomDomains) != 0 {
		t.Fatalf("pending domain must not be projected as an alias yet: %+v", serverRow(fc, "s1").CustomDomains)
	}
}

// AddServerDomain audits the NORMALIZED value, never the raw request string
// (extract-archive, 2026-09-07, is the prior incident this guards against).
func TestAddServerDomainAuditsNormalizedValue(t *testing.T) {
	svc, _ := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "OakSMP.EXAMPLE."}); err != nil {
		t.Fatal(err)
	}
	var found *store.AuditEntry
	for i := range as.inserted {
		if as.inserted[i].ServerID == "s1" && as.inserted[i].Action == "domain.add" {
			found = &as.inserted[i]
		}
	}
	if found == nil {
		t.Fatal("no domain.add audit row")
	}
	if found.Detail != "oaksmp.example" {
		t.Fatalf("audit detail = %q, want normalized %q (raw request must never reach the audit row)", found.Detail, "oaksmp.example")
	}
}

// --- RemoveServerDomain ---

func TestRemoveServerDomainRefusesForeignServer(t *testing.T) {
	svc, _ := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.RemoveServerDomain(ownerCtx("acc-B"), &pb.RemoveServerDomainRequest{Id: "s1", Domain: "oaksmp.example"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("cross-tenant remove: code = %v, want NotFound", status.Code(err))
	}
}

func TestRemoveServerDomainRemovesAndAuditsNormalized(t *testing.T) {
	svc, fc := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)
	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatal(err)
	}

	out, err := svc.RemoveServerDomain(ownerCtx("acc-A"), &pb.RemoveServerDomainRequest{Id: "s1", Domain: "OAKSMP.EXAMPLE"})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(out.Domains) != 0 {
		t.Fatalf("domains after remove = %+v, want none", out.Domains)
	}
	// domainCount, not len(fc.domains) directly (I3, whole-branch review):
	// AddServerDomain's detached first-look goroutine may still be running.
	if n := domainCount(fc); n != 0 {
		t.Fatalf("fakeCache still holds the claim: %d domain(s)", n)
	}
	if !as.hasAction("s1", "domain.remove") {
		t.Fatal("no domain.remove audit row")
	}
	for _, e := range as.inserted {
		if e.Action == "domain.remove" && e.Detail != "oaksmp.example" {
			t.Fatalf("audit detail = %q, want normalized %q", e.Detail, "oaksmp.example")
		}
	}
}

// --- ListServerDomains ---

func TestListServerDomainsRefusesForeignServer(t *testing.T) {
	svc, _ := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")

	_, err := svc.ListServerDomains(ownerCtx("acc-B"), &pb.ListServerDomainsRequest{Id: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("cross-tenant list: code = %v, want NotFound", status.Code(err))
	}
}

// ListServerDomains carries the setup targets (Correction 2): the CNAME
// target is always derivable (PrimaryHostname), the A-record IP is "" when
// the node is unknown to this control-plane instance (test never wires
// SetNodeRegistry) rather than an invented value.
func TestListServerDomainsReturnsSetupTargets(t *testing.T) {
	svc, _ := newDomainSvc()
	svc.SetDomain("truetick.gg")
	seedDomainServer(t, svc, "s1", "acc-A", "flat")

	out, err := svc.ListServerDomains(ownerCtx("acc-A"), &pb.ListServerDomainsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Setup == nil {
		t.Fatal("Setup is nil")
	}
	if out.Setup.CnameTarget != "s1.truetick.gg" {
		t.Fatalf("CnameTarget = %q, want s1.truetick.gg", out.Setup.CnameTarget)
	}
	if out.Setup.ARecordIp != "" {
		t.Fatalf("ARecordIp = %q, want \"\" (node unknown)", out.Setup.ARecordIp)
	}
}

// ListServerDomains is read-only and staff-allowlisted (staff.go's
// staffReadable) — a staff caller must reach it on a customer account they
// are not a member of.
func TestListServerDomainsStaffCanReadCrossTenant(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{"u-staff": {role: "staff"}}}
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetCustomDomainConfig(10, 3, 0)
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-A", State: "hibernated", Plan: "flat"}

	req := withMethod(userCtx("acc-A", "u-staff"), pb.ControlPlane_ListServerDomains_FullMethodName)
	if _, err := svc.ListServerDomains(req, &pb.ListServerDomainsRequest{Id: "s1"}); err != nil {
		t.Fatalf("staff on the allowlisted read: %v", err)
	}
}

// --- Owner-only gate (review finding 1) ---
//
// Domain management changes the server's PUBLIC ADDRESS (spec §8: owner-only
// — this is the same reason staff is read-only-only above), so ownServer
// alone is not enough: it admits role "limited" (a per-server-scoped
// member), same class of gap ADR-0077's final review closed on
// AttachServer/AttachProxy/DetachServer. A limited member scoped to the
// EXACT server under test must still be refused, proving the refusal comes
// from the ROLE, not from a missing ACL row.

func limitedDomainCaller(svc *Service, serverID string) {
	fm := svc.members.(*fakeMembers)
	fm.roles = map[string]map[string]string{"acc-A": {"owner-1": "owner", "lim-1": "limited"}}
	fm.grantServer("acc-A", "lim-1", serverID)
}

func TestAddServerDomainRefusesLimitedMember(t *testing.T) {
	svc, fc := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	limitedDomainCaller(svc, "s1")

	_, err := svc.AddServerDomain(userCtx("acc-A", "lim-1"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("limited AddServerDomain: %v, want PermissionDenied", err)
	}
	if len(fc.domains) != 0 {
		t.Fatalf("domain claimed despite the gate: %+v", fc.domains)
	}
}

func TestRemoveServerDomainRefusesLimitedMember(t *testing.T) {
	svc, fc := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatal(err)
	}
	limitedDomainCaller(svc, "s1")

	_, err := svc.RemoveServerDomain(userCtx("acc-A", "lim-1"), &pb.RemoveServerDomainRequest{Id: "s1", Domain: "oaksmp.example"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("limited RemoveServerDomain: %v, want PermissionDenied", err)
	}
	// domainCount, not len(fc.domains) directly (I3, whole-branch review):
	// the earlier AddServerDomain's detached first-look goroutine may still
	// be running.
	if n := domainCount(fc); n != 1 {
		t.Fatalf("domain removed despite the gate: %d domain(s)", n)
	}
}

// A plain "member" (not "limited", not "owner") must ALSO be refused — the
// spec reserves this to the owner specifically, not to "anyone who can see
// the server". This is what actually pins "owner" rather than "member" as
// the floor (AttachServer/AttachProxy/DetachServer use "member"; this uses
// "owner" — a different floor on purpose, see the design-spec citation in
// domains.go).
func TestAddServerDomainRefusesPlainMember(t *testing.T) {
	svc, fc := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	fm := svc.members.(*fakeMembers)
	fm.roles = map[string]map[string]string{"acc-A": {"owner-1": "owner", "mem-1": "member"}}

	_, err := svc.AddServerDomain(userCtx("acc-A", "mem-1"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("plain member AddServerDomain: %v, want PermissionDenied", err)
	}
	if len(fc.domains) != 0 {
		t.Fatalf("domain claimed despite the gate: %+v", fc.domains)
	}
}

// The owner (a real per-user "owner" role, not just the actor-kind=account
// fast path every other test in this file uses) must still succeed.
func TestAddServerDomainAllowsRealOwnerRole(t *testing.T) {
	svc, _ := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	fm := svc.members.(*fakeMembers)
	fm.roles = map[string]map[string]string{"acc-A": {"owner-1": "owner"}}

	if _, err := svc.AddServerDomain(userCtx("acc-A", "owner-1"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatalf("owner AddServerDomain: %v", err)
	}
}

// --- WithServerLock (review finding 2) ---
//
// AddServerDomain's count -> limit -> insert sequence must run under
// WithServerLock, mirroring AddServerPort exactly: without the lock, two
// concurrent adds could both read n = cap-1 and both insert, bypassing
// maxDomainsPerServer (a cap that bounds what ships to every node, not a
// cosmetic one). RemoveServerDomain is wrapped for the same reason
// RemoveServerPort is — consistency, serialized against concurrent mutation
// of the same server — even though a bare delete has no count-race of its
// own.
func TestAddRemoveServerDomainRunUnderServerLock(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	ctl := &fakeCtl{}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.domainResolver = &fakeDomainResolver{} // I3: never touch live DNS — see newDomainSvc's doc
	svc.SetCustomDomainConfig(10, 3, 0)
	if _, err := svc.CreateServer(ownerCtx("acc-A"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "s1.h", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "acc-A",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RemoveServerDomain(ownerCtx("acc-A"), &pb.RemoveServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatal(err)
	}
	// CreateServer itself locks "s1" once (service.go) before either mutator
	// runs, so "at least 3" (create, add, remove) is the right bound, not
	// "exactly 3" — this test must not become a change-detector on
	// CreateServer's own locking.
	count := 0
	for _, id := range ctl.locked {
		if id == "s1" {
			count++
		}
	}
	if count < 3 {
		t.Fatalf("locked = %v, want at least 3 entries for s1 (create, add, remove)", ctl.locked)
	}
}

// --- Conflict message accuracy (review finding 3) ---
//
// store.ErrDomainTaken comes from a PRIMARY KEY on domain ALONE, so it also
// fires when the SAME server re-adds its own already-claimed domain (a
// double submit, or a retry after a failed check) — not only when another
// server holds it. TestAddServerDomainRefusesTakenDomain (two servers) cannot
// catch a message that wrongly names "another server" for this case; this
// test can.
func TestAddServerDomainSelfReAddSurfacesAlreadyExistsWithoutClaimingAnotherServer(t *testing.T) {
	svc, _ := newDomainSvc()
	seedDomainServer(t, svc, "s1", "acc-A", "flat")

	if _, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"}); err != nil {
		t.Fatalf("first add: %v", err)
	}
	_, err := svc.AddServerDomain(ownerCtx("acc-A"), &pb.AddServerDomainRequest{Id: "s1", Domain: "oaksmp.example"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("self re-add: code = %v, want AlreadyExists", status.Code(err))
	}
	if strings.Contains(err.Error(), "another server") {
		t.Fatalf("message wrongly claims another server owns it (never checked): %v", err)
	}
}

// --- Setup-target accuracy (review finding 4 + the CNAME cheap fix) ---

// domainSetupFor must use the ACTIVE-only node snapshot (same shape
// ReconcileDNS's own nodeIP map uses), not nodeByID (every node regardless of
// state): a non-active node's IP must never be handed out as an A-record
// target, because the verifier's own IP set is active-only too — handing out
// a drained node's IP would tell the customer to point DNS at an address
// verification then rejects as not_pointing_at_us.
func TestListServerDomainsOmitsARecordForNonActiveNode(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	v := fc.m["s1"]
	v.NodeID = "eu-9"
	fc.m["s1"] = v
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-9", Region: "eu", State: "cordoned", PublicIP: "10.0.0.9"},
	})

	out, err := svc.ListServerDomains(ownerCtx("acc-A"), &pb.ListServerDomainsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Setup.ARecordIp != "" {
		t.Fatalf("ARecordIp = %q, want \"\" for a non-active node, got the drained node's IP", out.Setup.ARecordIp)
	}
}

// The positive case: an ACTIVE node's IP is returned.
func TestListServerDomainsReturnsARecordForActiveNode(t *testing.T) {
	svc, fc := newDomainSvc()
	svc.SetDomain("truetick.gg")
	seedDomainServer(t, svc, "s1", "acc-A", "flat")
	v := fc.m["s1"]
	v.NodeID = "eu-1"
	fc.m["s1"] = v
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", PublicIP: "10.0.0.1"},
	})

	out, err := svc.ListServerDomains(ownerCtx("acc-A"), &pb.ListServerDomainsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Setup.ARecordIp != "10.0.0.1" {
		t.Fatalf("ARecordIp = %q, want 10.0.0.1 (the active node's IP)", out.Setup.ARecordIp)
	}
}

// CnameTarget must be "" when s.domain is unconfigured (dev/no region-less
// addressing) — PrimaryHostname's bare-id fallback ("s1") is a valid internal
// hostname, not a name to hand a customer as if it were one.
func TestListServerDomainsOmitsCnameWhenDomainUnconfigured(t *testing.T) {
	svc, _ := newDomainSvc() // SetDomain never called -> s.domain == ""
	seedDomainServer(t, svc, "s1", "acc-A", "flat")

	out, err := svc.ListServerDomains(ownerCtx("acc-A"), &pb.ListServerDomainsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Setup.CnameTarget != "" {
		t.Fatalf("CnameTarget = %q, want \"\" when s.domain is unconfigured", out.Setup.CnameTarget)
	}
}
