package store

import (
	"context"
	"errors"
	"testing"
)

// mustServerRecord creates a server in the 'default' account and returns the
// full record (ID/AccountID are what the domain tests need). Named to avoid
// colliding with the package's existing mustServer(t, s, accountID, id)
// string-returning helper in servermembers_test.go.
func mustServerRecord(t *testing.T, s *Store, ctx context.Context, id string) Server {
	t.Helper()
	srv, err := s.CreateServer(ctx, Server{
		ID:        id,
		Hostname:  id + ".domains.test",
		Container: "mc_" + id,
		AccountID: "default",
	})
	if err != nil {
		t.Fatalf("mustServerRecord: CreateServer(%s): %v", id, err)
	}
	return srv
}

// mustAddDomain claims domain for srv, failing the test on error.
func mustAddDomain(t *testing.T, s *Store, ctx context.Context, srv Server, domain string) ServerDomain {
	t.Helper()
	d, err := s.AddServerDomain(ctx, ServerDomain{
		Domain: domain, ServerID: srv.ID, AccountID: srv.AccountID, State: DomainPending,
	})
	if err != nil {
		t.Fatalf("mustAddDomain(%s): %v", domain, err)
	}
	return d
}

// The domain is globally unique: two servers must not be able to claim one
// address. servers.hostname is UNIQUE but hostname_aliases is a bare TEXT[]
// with no such constraint - putting custom domains there would have made
// "who owns this name" a race resolved by whoever wrote to byHost last.
func TestAddServerDomainRejectsDuplicateAcrossServers(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	b := mustServerRecord(t, st, ctx, "srv-b")

	if _, err := st.AddServerDomain(ctx, ServerDomain{Domain: "mc.clan.com", ServerID: a.ID, AccountID: a.AccountID, State: DomainPending}); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	_, err := st.AddServerDomain(ctx, ServerDomain{Domain: "mc.clan.com", ServerID: b.ID, AccountID: b.AccountID, State: DomainPending})
	if !errors.Is(err, ErrDomainTaken) {
		t.Fatalf("second claim err = %v, want ErrDomainTaken", err)
	}
}

// CountServerDomains backs AddServerDomain's per-server cap (task 5); it must
// count only the caller's own server, not the fleet total.
func TestCountServerDomains(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	b := mustServerRecord(t, st, ctx, "srv-b")
	mustAddDomain(t, st, ctx, a, "one.clan.com")
	mustAddDomain(t, st, ctx, a, "two.clan.com")
	mustAddDomain(t, st, ctx, b, "other.example.com")

	n, err := st.CountServerDomains(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("CountServerDomains(a) = %d, want 2", n)
	}
	n, err = st.CountServerDomains(ctx, "no-such-server")
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("CountServerDomains(unknown) = %d, want 0", n)
	}
}

func TestListServerDomainsScopedToServer(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	b := mustServerRecord(t, st, ctx, "srv-b")
	mustAddDomain(t, st, ctx, a, "one.clan.com")
	mustAddDomain(t, st, ctx, a, "two.clan.com")
	mustAddDomain(t, st, ctx, b, "other.example.com")

	got, err := st.ListServerDomains(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 (%v)", len(got), got)
	}
}

// Deleting a server takes its domains with it, so a freed name can be claimed
// again immediately - and so no row survives pointing at a server_id that is
// gone.
func TestDeleteServerCascadesDomains(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	mustAddDomain(t, st, ctx, a, "mc.clan.com")

	if _, err := st.DeleteServer(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	all, err := st.ListAllServerDomains(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range all {
		if d.Domain == "mc.clan.com" {
			t.Fatalf("domain survived server deletion: %+v", d)
		}
	}
}

func TestSetServerDomainStateRecordsErrorAndTimestamps(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	mustAddDomain(t, st, ctx, a, "mc.clan.com")

	if err := st.SetServerDomainState(ctx, "mc.clan.com", a.ID, DomainFailed, "not_pointing_at_us"); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListServerDomains(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].State != DomainFailed || got[0].LastError != "not_pointing_at_us" {
		t.Fatalf("got %+v, want failed/not_pointing_at_us", got[0])
	}
	if got[0].LastCheckedAt == nil {
		t.Fatal("LastCheckedAt still nil after a state write")
	}
}

// task 6 review, finding 2: verified_at must be stamped only on the FIRST
// transition into 'verified', not restamped on every later "still verified"
// write — the re-verification sweep writes a fresh result every pass
// (including steady-state passes, to keep last_checked_at honest), so
// without this guard "when did this domain first verify" would degrade
// into a duplicate of "when did we last check it".
func TestSetServerDomainStateVerifiedAtStampedOnlyOnce(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	mustAddDomain(t, st, ctx, a, "live.clan.com")

	if err := st.SetServerDomainState(ctx, "live.clan.com", a.ID, DomainVerified, ""); err != nil {
		t.Fatal(err)
	}
	first, err := st.ListServerDomains(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first[0].VerifiedAt == nil {
		t.Fatal("VerifiedAt still nil after the first verified write")
	}
	firstVerifiedAt := *first[0].VerifiedAt

	// A second "still verified" write (what the sweep's steady-state pass
	// does every tick) must NOT move verified_at forward.
	if err := st.SetServerDomainState(ctx, "live.clan.com", a.ID, DomainVerified, ""); err != nil {
		t.Fatal(err)
	}
	second, err := st.ListServerDomains(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if second[0].VerifiedAt == nil {
		t.Fatal("VerifiedAt went nil on the second verified write")
	}
	if !second[0].VerifiedAt.Equal(firstVerifiedAt) {
		t.Fatalf("VerifiedAt changed on a repeated verified write: %v -> %v", firstVerifiedAt, *second[0].VerifiedAt)
	}
}

// task 6 review, finding 2: the write is scoped to (domain, server_id)
// together, not domain alone — domain is the PRIMARY KEY, but a caller may
// be acting on a snapshot taken earlier in a longer pass. If the domain was
// released and re-claimed by a DIFFERENT server in between, the write must
// fail closed (no row matches, nothing changes) rather than let the old
// owner's verdict land on the new owner's row.
func TestSetServerDomainStateScopedToServerID(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	b := mustServerRecord(t, st, ctx, "srv-b")
	mustAddDomain(t, st, ctx, a, "mc.clan.com")

	// b is not the owner of mc.clan.com — this must be a silent no-op, same
	// as the real WHERE clause matching zero rows.
	if err := st.SetServerDomainState(ctx, "mc.clan.com", b.ID, DomainVerified, ""); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListServerDomains(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].State != DomainPending {
		t.Fatalf("state = %q after a write from the WRONG server id, want unchanged %q", got[0].State, DomainPending)
	}
	if got[0].LastCheckedAt != nil {
		t.Fatalf("LastCheckedAt = %v after a write from the WRONG server id, want still nil (untouched)", got[0].LastCheckedAt)
	}
}

// GetServer/ListServers carry verified domains the same way they already
// carry Ports and Mods. Only verified ones: a pending domain is a claim, not
// an address, and must not resolve.
func TestGetServerCarriesVerifiedDomainsOnly(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	mustAddDomain(t, st, ctx, a, "live.clan.com")
	mustAddDomain(t, st, ctx, a, "pending.clan.com")
	if err := st.SetServerDomainState(ctx, "live.clan.com", a.ID, DomainVerified, ""); err != nil {
		t.Fatal(err)
	}

	got, err := st.GetServer(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.CustomDomains) != 1 || got.CustomDomains[0] != "live.clan.com" {
		t.Fatalf("CustomDomains = %v, want [live.clan.com]", got.CustomDomains)
	}
}

// The custom domain must NOT leak into hostname_aliases: that column is
// rewritten back to the DB by ReconcileDNS, so a leak there is permanent.
// This is a test for an absence - the easiest kind to break silently later.
func TestVerifiedDomainDoesNotEnterHostnameAliases(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	mustAddDomain(t, st, ctx, a, "live.clan.com")
	if err := st.SetServerDomainState(ctx, "live.clan.com", a.ID, DomainVerified, ""); err != nil {
		t.Fatal(err)
	}

	got, err := st.GetServer(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range got.HostnameAliases {
		if alias == "live.clan.com" {
			t.Fatal("custom domain leaked into HostnameAliases")
		}
	}
}

// TestListServersCarriesVerifiedDomains also pins the pending-domain filter
// (I6, whole-branch review): store.go's ListServers only folds a domain into
// CustomDomains when d.State == DomainVerified, and ListServers is what
// registry.New seeds the ENTIRE fleet from on every control-plane boot. Only
// TestGetServerCarriesVerifiedDomainsOnly (above) had a pending fixture to
// pin that filter — GetServer's own copy of it, not ListServers' — so a
// regression here (every `pending` claim published as a live address
// fleet-wide at restart) had no test on the path that actually matters at
// boot.
func TestListServersCarriesVerifiedDomains(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	a := mustServerRecord(t, st, ctx, "srv-a")
	mustAddDomain(t, st, ctx, a, "live.clan.com")
	if err := st.SetServerDomainState(ctx, "live.clan.com", a.ID, DomainVerified, ""); err != nil {
		t.Fatal(err)
	}
	mustAddDomain(t, st, ctx, a, "pending.clan.com") // left DomainPending — must NOT appear below

	all, err := st.ListServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if s.ID == a.ID {
			if len(s.CustomDomains) != 1 || s.CustomDomains[0] != "live.clan.com" {
				t.Fatalf("CustomDomains = %v, want [live.clan.com] only (pending.clan.com must be filtered out)", s.CustomDomains)
			}
			return
		}
	}
	t.Fatal("server not in ListServers")
}
