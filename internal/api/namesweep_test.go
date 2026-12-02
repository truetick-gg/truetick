package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"mchost/internal/clouddns"
	"mchost/internal/servermove"
	"mchost/internal/store"
)

type fakeNames struct {
	expired []store.NameHold

	// mu guards the LookupName fields below (RenameServer tests arm them from
	// inside a router hook).
	mu sync.Mutex
	// rows answers LookupName by name; an absent name is free ("", "").
	rows map[string]fakeNameRow
	// lookupErrs fails the next N LookupName calls — a database the commit
	// re-read cannot reach (ADR-0083, Task 16 ruling R3).
	lookupErrs int
	// lookups records every LookupName call, in order.
	lookups []string
	// events records settle and lookup calls interleaved ("settle:<id>",
	// "lookup:<name>"), for ordering assertions (Task 16 fix I4).
	events []string
	// settleErrs fails the next N WaitServerRowSettled calls; settleCtxs
	// records whether each call's context carried a deadline.
	settleErrs int
	settleCtxs []bool

	// intents backs the rename-intent methods (Task 16b), keyed by old id.
	// intentEvents records "insert:<old>-><new>" / "delete:<old>-><new>" in
	// call order (kept apart from events, whose exact prefix other tests pin).
	intents      map[string]store.RenameIntent
	intentEvents []string
	// insertIntentErr fails every InsertRenameIntent; deleteIntentErrs fails
	// the next N DeleteRenameIntent calls; listIntentsErr fails every
	// ListRenameIntents.
	insertIntentErr  error
	deleteIntentErrs int
	listIntentsErr   error

	// findServer backs FindServer (renameService points it at the fake
	// cache's rows, which double as the database); findErrs fails the next N
	// FindServer calls.
	findServer func(id string) (store.Server, bool)
	findErrs   int
}

func (f *fakeNames) FindServer(_ context.Context, id string) (store.Server, bool, error) {
	f.mu.Lock()
	if f.findErrs > 0 {
		f.findErrs--
		f.mu.Unlock()
		return store.Server{}, false, errors.New("find server: connection refused")
	}
	find := f.findServer
	f.mu.Unlock()
	if find == nil {
		return store.Server{}, false, nil
	}
	srv, ok := find(id)
	return srv, ok, nil
}

// failFinds makes the next n FindServer calls fail.
func (f *fakeNames) failFinds(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.findErrs = n
}

func (f *fakeNames) InsertRenameIntent(_ context.Context, oldID, newID, nodeID, accountID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.intentEvents = append(f.intentEvents, "insert:"+oldID+"->"+newID)
	if f.insertIntentErr != nil {
		return f.insertIntentErr
	}
	if cur, ok := f.intents[oldID]; ok && cur.NewID != newID {
		return store.ErrRenameIntentConflict
	}
	for _, in := range f.intents {
		if in.NewID == newID && in.OldID != oldID {
			return store.ErrRenameIntentConflict
		}
	}
	if f.intents == nil {
		f.intents = map[string]store.RenameIntent{}
	}
	f.intents[oldID] = store.RenameIntent{OldID: oldID, NewID: newID, NodeID: nodeID, AccountID: accountID, StartedAt: time.Now()}
	return nil
}

func (f *fakeNames) DeleteRenameIntent(_ context.Context, oldID, newID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.intentEvents = append(f.intentEvents, "delete:"+oldID+"->"+newID)
	if f.deleteIntentErrs > 0 {
		f.deleteIntentErrs--
		return errors.New("delete intent: connection refused")
	}
	if cur, ok := f.intents[oldID]; ok && cur.NewID == newID {
		delete(f.intents, oldID)
	}
	return nil
}

func (f *fakeNames) ListRenameIntents(context.Context) ([]store.RenameIntent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listIntentsErr != nil {
		return nil, f.listIntentsErr
	}
	out := make([]store.RenameIntent, 0, len(f.intents))
	for _, in := range f.intents {
		out = append(out, in)
	}
	return out, nil
}

// hasIntent reports whether the pair's intent is recorded.
func (f *fakeNames) hasIntent(oldID, newID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	in, ok := f.intents[oldID]
	return ok && in.NewID == newID
}

// putIntent records an intent directly — one a previous process left behind.
func (f *fakeNames) putIntent(oldID, newID, nodeID, accountID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.intents == nil {
		f.intents = map[string]store.RenameIntent{}
	}
	f.intents[oldID] = store.RenameIntent{OldID: oldID, NewID: newID, NodeID: nodeID, AccountID: accountID, StartedAt: time.Now()}
}

// WaitServerRowSettled records the call; *store.Store blocks on the row here.
func (f *fakeNames) WaitServerRowSettled(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "settle:"+id)
	_, hasDeadline := ctx.Deadline()
	f.settleCtxs = append(f.settleCtxs, hasDeadline)
	if f.settleErrs > 0 {
		f.settleErrs--
		return errors.New("settle: canceling statement due to statement timeout")
	}
	return nil
}

type fakeNameRow struct{ serverID, kind string }

// setName makes LookupName(name) answer (serverID, kind).
func (f *fakeNames) setName(name, serverID, kind string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rows == nil {
		f.rows = map[string]fakeNameRow{}
	}
	f.rows[name] = fakeNameRow{serverID: serverID, kind: kind}
}

// failLookups makes the next n LookupName calls fail.
func (f *fakeNames) failLookups(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookupErrs = n
}

func (f *fakeNames) BackfillPrimaryNames(context.Context) (int64, error) { return 0, nil }
func (f *fakeNames) ListExpiredNameHolds(context.Context) ([]store.NameHold, error) {
	return f.expired, nil
}
func (f *fakeNames) ListLiveNameHolds(context.Context, string) ([]store.NameHold, error) {
	return nil, nil
}
func (f *fakeNames) LookupName(_ context.Context, name string) (string, string, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups = append(f.lookups, name)
	f.events = append(f.events, "lookup:"+name)
	if f.lookupErrs > 0 {
		f.lookupErrs--
		return "", "", time.Time{}, errors.New("lookup: connection refused")
	}
	r := f.rows[name]
	return r.serverID, r.kind, time.Time{}, nil
}

// sweepService is newTestService with DNS on and one server "quince" whose
// former name "maple" is an expired hold: the primary-shaped alias, its
// legacy per-node alias, and an unrelated alias that must survive.
func sweepService(t *testing.T) (*Service, *fakeCache, *clouddns.Fake) {
	t.Helper()
	s := newTestService(t)
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	s.SetCloudDNS(dns)
	s.SetDomain("truetick.gg")
	s.SetRegionlessHostnames(true)
	// setServerForTest only edits a seeded server; newTestService seeds "s1"
	// alone, so "quince" goes straight into the fake cache.
	fc := s.cache.(*fakeCache)
	fc.m["quince"] = store.Server{
		ID: "quince", Hostname: "quince.truetick.gg", AccountID: "acc-1", NodeID: "na-1",
		HostnameAliases: []string{"maple.truetick.gg", "maple.eu2.truetick.gg", "keepme.eu2.truetick.gg"},
	}
	dns.Records["maple.truetick.gg"] = "1.2.3.4"
	dns.Records["maple.eu2.truetick.gg"] = "1.2.3.4"
	s.SetNameStore(&fakeNames{expired: []store.NameHold{{Name: "maple", ServerID: "quince", ExpiresAt: time.Now().Add(-time.Hour)}}})
	return s, fc, dns
}

func allAliases(fc *fakeCache, id string) string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return strings.Join(fc.m[id].HostnameAliases, ",")
}

// The sweep deletes the released names' DNS records FIRST, then releases the
// hold — aliases and hold row in one store transaction (final review C1).
// Each record is deleted exactly once although maple.truetick.gg is both a
// dropped alias and the released name's own record (Task 9 parked minor: the
// dedup is asserted, not assumed).
func TestSweepNameHoldsDeletesDNSThenReleases(t *testing.T) {
	s, fc, dns := sweepService(t)
	if err := s.SweepNameHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := allAliases(fc, "quince"); got != "keepme.eu2.truetick.gg" {
		t.Fatalf("aliases after sweep = %s, want only the unrelated legacy alias", got)
	}
	for _, name := range []string{"maple.truetick.gg", "maple.eu2.truetick.gg"} {
		if _, ok := dns.Records[name]; ok {
			t.Fatalf("%s is still in DNS", name)
		}
	}
	counts := map[string]int{}
	for _, d := range dns.Deletes {
		counts[d]++
	}
	if len(dns.Deletes) != 2 || counts["maple.truetick.gg"] != 1 || counts["maple.eu2.truetick.gg"] != 1 {
		t.Fatalf("DNS deletes = %v, want each released name exactly once", dns.Deletes)
	}
	if strings.Join(fc.released, ",") != "maple@quince" {
		t.Fatalf("releases = %v, want [maple@quince]", fc.released)
	}
}

// Controller ruling (Task 9) kept under the new order: a failed DNS delete
// keeps the hold AND the aliases — nothing is released — because ReconcileDNS
// never deletes pinned records and, once the hold is gone, nothing would ever
// retry this one. The next sweep deletes the record the failed pass left (the
// fake, like Cloudflare, keeps a record whose delete failed) and releases.
func TestSweepNameHoldsKeepsTheHoldWhenDNSDeleteFails(t *testing.T) {
	s, fc, dns := sweepService(t)
	dns.FailAll = true
	if err := s.SweepNameHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(fc.released) != 0 {
		t.Fatalf("released %v on a failed DNS delete, want nothing", fc.released)
	}
	if got := allAliases(fc, "quince"); got != "maple.truetick.gg,maple.eu2.truetick.gg,keepme.eu2.truetick.gg" {
		t.Fatalf("aliases after the failed pass = %s, want all three kept", got)
	}

	dns.FailAll = false
	if err := s.SweepNameHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := dns.Records["maple.truetick.gg"]; ok {
		t.Fatal("the released name's A record survived the retry")
	}
	if strings.Join(fc.released, ",") != "maple@quince" {
		t.Fatalf("releases after the retry = %v, want [maple@quince]", fc.released)
	}
}

// A hold cannot outlive its server (ON DELETE CASCADE), so a hold whose server
// the cache cannot read is a race — quince renamed away since the listing —
// or a read error. Either way: touch nothing, not even DNS (final review C1;
// the old code deleted the hold here while the renamed server still answered
// to the name).
func TestSweepNameHoldsSkipsAHoldWhoseServerIsUnreadable(t *testing.T) {
	s, fc, dns := sweepService(t)
	fc.mu.Lock()
	v := fc.m["quince"]
	delete(fc.m, "quince")
	v.ID = "newname"
	fc.m["newname"] = v // renamed after the sweep listed the hold under quince
	fc.mu.Unlock()
	if err := s.SweepNameHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(dns.Deletes) != 0 || len(fc.released) != 0 {
		t.Fatalf("DNS deletes %v, releases %v — want nothing touched", dns.Deletes, fc.released)
	}
	if got := allAliases(fc, "newname"); !strings.Contains(got, "maple.truetick.gg") {
		t.Fatalf("newname aliases = %s — the name must keep answering", got)
	}
}

// A server a move or a rename holds right now is skipped: its names are
// mid-change, and the next sweep sees them settled.
func TestSweepNameHoldsSkipsALatchedServer(t *testing.T) {
	s, fc, dns := sweepService(t)
	latch := servermove.NewInflight()
	s.SetRenameLatch(latch)
	latch.Begin("quince")
	if err := s.SweepNameHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(dns.Deletes) != 0 || len(fc.released) != 0 {
		t.Fatalf("DNS deletes %v, releases %v on a latched server — want nothing touched", dns.Deletes, fc.released)
	}
	latch.End("quince")
	if err := s.SweepNameHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(fc.released, ",") != "maple@quince" {
		t.Fatalf("releases once unlatched = %v", fc.released)
	}
}

// The store's re-check refused (the hold moved on between the listing and the
// release): nothing about the server changes. The DNS records already went —
// the accepted cost of DNS-first; the name is still an expired hold of a
// server that exists, so the next sweep releases it, or it became a primary
// whose record the rename and ReconcileDNS write back.
func TestSweepNameHoldsRefusedReleaseChangesNothing(t *testing.T) {
	s, fc, _ := sweepService(t)
	fc.refuseRelease = true
	if err := s.SweepNameHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := allAliases(fc, "quince"); got != "maple.truetick.gg,maple.eu2.truetick.gg,keepme.eu2.truetick.gg" {
		t.Fatalf("aliases after a refused release = %s, want untouched", got)
	}
}
