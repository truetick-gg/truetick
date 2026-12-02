package store

import (
	"context"
	"testing"
)

// cleanWaitlist truncates free_waitlist before and after the test.
// freshStore doesn't include free_waitlist in its shared reset (mirrors the
// promo_codes/promo_redemptions pattern in promo_test.go): without this,
// unclaimed rows an earlier test left in the same region (e.g. "eu") would
// survive across tests and corrupt FIFO-position/oldest-unnotified
// assertions here, since accounts (and thus rows) are never wiped globally.
func cleanWaitlist(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	clean := func() { _, _ = s.pool.Exec(ctx, "TRUNCATE free_waitlist") }
	clean()
	t.Cleanup(clean)
}

// TestInsertWaitlistIdempotent: a second Insert for the same account is a
// no-op (ON CONFLICT(account_id) DO NOTHING) — inserted=false, still one row.
func TestInsertWaitlistIdempotent(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()
	acc := seedAccount(t, s)

	inserted, err := s.InsertWaitlist(ctx, acc, "eu")
	if err != nil || !inserted {
		t.Fatalf("first insert: inserted=%v err=%v", inserted, err)
	}
	inserted, err = s.InsertWaitlist(ctx, acc, "eu")
	if err != nil || inserted {
		t.Fatalf("second insert: inserted=%v err=%v, want false", inserted, err)
	}

	entry, err := s.GetWaitlistByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if entry == nil {
		t.Fatal("get: want row, got nil")
	}
	if entry.AccountID != acc || entry.Region != "eu" {
		t.Fatalf("entry = %+v", entry)
	}
	if entry.NotifiedAt != nil || entry.ClaimedAt != nil {
		t.Fatalf("fresh entry must be un-notified/un-claimed: %+v", entry)
	}
}

// TestInsertWaitlistRequeuesClaimedEntry: an account that claimed a free slot
// and later lost it (deleted the server) must be able to queue again. The row
// is kept after a claim, so a plain ON CONFLICT DO NOTHING silently swallowed
// the re-join: the panel said "joined", the notifier skipped the claimed row
// forever. A re-join resets the row as a fresh join at the BACK of the FIFO.
func TestInsertWaitlistRequeuesClaimedEntry(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()
	a := seedAccount(t, s)
	b := seedAccount(t, s)

	if _, err := s.InsertWaitlist(ctx, a, "eu"); err != nil {
		t.Fatalf("insert a: %v", err)
	}
	first, err := s.GetWaitlistByAccount(ctx, a)
	if err != nil || first == nil {
		t.Fatalf("get a: %+v %v", first, err)
	}
	if err := s.MarkWaitlistNotified(ctx, first.ID); err != nil {
		t.Fatalf("notify a: %v", err)
	}
	if err := s.MarkWaitlistClaimed(ctx, a); err != nil {
		t.Fatalf("claim a: %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, b, "na"); err != nil {
		t.Fatalf("insert b: %v", err)
	}

	inserted, err := s.InsertWaitlist(ctx, a, "na")
	if err != nil || !inserted {
		t.Fatalf("re-join after claim: inserted=%v err=%v, want true", inserted, err)
	}
	entry, err := s.GetWaitlistByAccount(ctx, a)
	if err != nil || entry == nil {
		t.Fatalf("get a after re-join: %+v %v", entry, err)
	}
	if entry.ClaimedAt != nil || entry.NotifiedAt != nil || entry.Region != "na" {
		t.Fatalf("re-joined entry = %+v, want un-claimed, un-notified, region na", entry)
	}
	if pos, err := s.WaitlistPosition(ctx, a); err != nil || pos != 2 {
		t.Fatalf("a position = %d err=%v, want 2 (behind b)", pos, err)
	}
	oldest, err := s.OldestUnnotifiedWaitlist(ctx)
	if err != nil || oldest == nil || oldest.AccountID != b {
		t.Fatalf("oldest unnotified = %+v err=%v, want b", oldest, err)
	}
}

// TestInsertWaitlistKeepsNotifiedUnclaimedPlace: re-joining while still
// waiting (notified but not yet claimed) stays a no-op — it must not reset
// notified_at and re-trigger the "slot opened" email.
func TestInsertWaitlistKeepsNotifiedUnclaimedPlace(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()
	a := seedAccount(t, s)

	if _, err := s.InsertWaitlist(ctx, a, "eu"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	e, err := s.GetWaitlistByAccount(ctx, a)
	if err != nil || e == nil {
		t.Fatalf("get: %+v %v", e, err)
	}
	if err := s.MarkWaitlistNotified(ctx, e.ID); err != nil {
		t.Fatalf("notify: %v", err)
	}
	inserted, err := s.InsertWaitlist(ctx, a, "na")
	if err != nil || inserted {
		t.Fatalf("re-join while waiting: inserted=%v err=%v, want false", inserted, err)
	}
	after, err := s.GetWaitlistByAccount(ctx, a)
	if err != nil || after == nil {
		t.Fatalf("get after: %+v %v", after, err)
	}
	if after.NotifiedAt == nil || after.Region != "eu" || !after.CreatedAt.Equal(e.CreatedAt) {
		t.Fatalf("entry changed on re-join while waiting: before %+v after %+v", e, after)
	}
}

// TestGetWaitlistByAccountNotOnList: nil, no error when the account never joined.
func TestGetWaitlistByAccountNotOnList(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()
	acc := seedAccount(t, s)

	entry, err := s.GetWaitlistByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if entry != nil {
		t.Fatalf("want nil for account not on list, got %+v", entry)
	}
}

// TestWaitlistPositionFIFO: position is 1-based, FIFO by created_at, and a
// GLOBAL rank (scale-up spec §3.3) — not scoped to a region. A cross-region
// entry ("other", inserted first) is claimed immediately so it doesn't count
// toward the eu accounts' ranks, keeping the original 1/2/3 expectations
// true; an unclaimed cross-region entry shifting ranks is covered by
// TestWaitlistPositionIsGlobal.
func TestWaitlistPositionFIFO(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()

	a1 := seedAccount(t, s)
	a2 := seedAccount(t, s)
	a3 := seedAccount(t, s)
	other := seedAccount(t, s) // different region, must not affect eu positions

	if _, err := s.InsertWaitlist(ctx, other, "na"); err != nil {
		t.Fatalf("insert other-region: %v", err)
	}
	// Claim other right away: position is a GLOBAL rank now (scale-up spec
	// §3.3), so an unclaimed cross-region entry WOULD shift the eu ranks
	// below. Claiming it keeps the original 1/2/3 expectations true — and
	// exercises the claimed-rows-don't-count rule from the query contract.
	if err := s.MarkWaitlistClaimed(ctx, other); err != nil {
		t.Fatalf("mark claimed other: %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, a1, "eu"); err != nil {
		t.Fatalf("insert a1: %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, a2, "eu"); err != nil {
		t.Fatalf("insert a2: %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, a3, "eu"); err != nil {
		t.Fatalf("insert a3: %v", err)
	}

	pos1, err := s.WaitlistPosition(ctx, a1)
	if err != nil || pos1 != 1 {
		t.Fatalf("a1 position = %d err=%v, want 1", pos1, err)
	}
	pos2, err := s.WaitlistPosition(ctx, a2)
	if err != nil || pos2 != 2 {
		t.Fatalf("a2 position = %d err=%v, want 2", pos2, err)
	}
	pos3, err := s.WaitlistPosition(ctx, a3)
	if err != nil || pos3 != 3 {
		t.Fatalf("a3 position = %d err=%v, want 3", pos3, err)
	}
	// other is claimed and globally oldest: zero older unclaimed rows -> 1.
	// (The "(own region FIFO)" label in the message below is historical —
	// position is a global rank now; kept byte-identical.)
	posOther, err := s.WaitlistPosition(ctx, other)
	if err != nil || posOther != 1 {
		t.Fatalf("other-region position = %d err=%v, want 1 (own region FIFO)", posOther, err)
	}

	// Not on any list -> 0.
	notOnList := seedAccount(t, s)
	pos0, err := s.WaitlistPosition(ctx, notOnList)
	if err != nil || pos0 != 0 {
		t.Fatalf("not-on-list position = %d err=%v, want 0", pos0, err)
	}
}

// TestWaitlistPositionIsGlobal: position is the GLOBAL rank among unclaimed
// entries regardless of requested region — it must match the notify order,
// which is a single global FIFO (OldestUnnotifiedWaitlist, scale-up spec
// §3.3). a1 joins "eu", a2 joins "na", a3 joins "eu": a2's position must
// count the older EU entry (2, not 1), otherwise the displayed number would
// diverge from the enforced notify order once a second free region opens.
func TestWaitlistPositionIsGlobal(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()

	a1 := seedAccount(t, s)
	a2 := seedAccount(t, s)
	a3 := seedAccount(t, s)

	if _, err := s.InsertWaitlist(ctx, a1, "eu"); err != nil {
		t.Fatalf("insert a1 (eu): %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, a2, "na"); err != nil {
		t.Fatalf("insert a2 (na): %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, a3, "eu"); err != nil {
		t.Fatalf("insert a3 (eu): %v", err)
	}

	pos1, err := s.WaitlistPosition(ctx, a1)
	if err != nil || pos1 != 1 {
		t.Fatalf("a1 position = %d err=%v, want 1 (global)", pos1, err)
	}
	pos2, err := s.WaitlistPosition(ctx, a2)
	if err != nil || pos2 != 2 {
		t.Fatalf("a2 position = %d err=%v, want 2 (global rank counts the older eu entry)", pos2, err)
	}
	pos3, err := s.WaitlistPosition(ctx, a3)
	if err != nil || pos3 != 3 {
		t.Fatalf("a3 position = %d err=%v, want 3 (global)", pos3, err)
	}
}

// TestWaitlistPositionExcludesClaimed: a claimed entry ahead in line no longer
// counts toward the position of those behind it.
func TestWaitlistPositionExcludesClaimed(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()

	a1 := seedAccount(t, s)
	a2 := seedAccount(t, s)

	if _, err := s.InsertWaitlist(ctx, a1, "eu"); err != nil {
		t.Fatalf("insert a1: %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, a2, "eu"); err != nil {
		t.Fatalf("insert a2: %v", err)
	}
	if err := s.MarkWaitlistClaimed(ctx, a1); err != nil {
		t.Fatalf("mark claimed: %v", err)
	}
	pos2, err := s.WaitlistPosition(ctx, a2)
	if err != nil || pos2 != 1 {
		t.Fatalf("a2 position after a1 claimed = %d err=%v, want 1", pos2, err)
	}
}

// TestOldestUnnotifiedWaitlist: returns the oldest un-notified/un-claimed
// entry (global FIFO, scale-up spec §3.3), skipping notified and claimed
// rows; nil when none.
func TestOldestUnnotifiedWaitlist(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()

	none, err := s.OldestUnnotifiedWaitlist(ctx)
	if err != nil {
		t.Fatalf("empty: %v", err)
	}
	if none != nil { // "empty region" label below is historical; Oldest is global now
		t.Fatalf("empty region: want nil, got %+v", none)
	}

	a1 := seedAccount(t, s)
	a2 := seedAccount(t, s)
	a3 := seedAccount(t, s)

	if _, err := s.InsertWaitlist(ctx, a1, "eu"); err != nil {
		t.Fatalf("insert a1: %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, a2, "eu"); err != nil {
		t.Fatalf("insert a2: %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, a3, "eu"); err != nil {
		t.Fatalf("insert a3: %v", err)
	}

	// a1 is oldest -> returned first.
	oldest, err := s.OldestUnnotifiedWaitlist(ctx)
	if err != nil {
		t.Fatalf("oldest: %v", err)
	}
	if oldest == nil || oldest.AccountID != a1 {
		t.Fatalf("oldest = %+v, want a1", oldest)
	}

	// Notify a1 -> a2 becomes oldest unnotified.
	if err := s.MarkWaitlistNotified(ctx, oldest.ID); err != nil {
		t.Fatalf("mark notified: %v", err)
	}
	oldest2, err := s.OldestUnnotifiedWaitlist(ctx)
	if err != nil {
		t.Fatalf("oldest2: %v", err)
	}
	if oldest2 == nil || oldest2.AccountID != a2 {
		t.Fatalf("oldest2 = %+v, want a2", oldest2)
	}

	// Claim a2 too (without notifying) -> must be skipped; a3 is next.
	if err := s.MarkWaitlistClaimed(ctx, a2); err != nil {
		t.Fatalf("mark claimed a2: %v", err)
	}
	oldest3, err := s.OldestUnnotifiedWaitlist(ctx)
	if err != nil {
		t.Fatalf("oldest3: %v", err)
	}
	if oldest3 == nil || oldest3.AccountID != a3 {
		t.Fatalf("oldest3 = %+v, want a3", oldest3)
	}
}

// TestOldestUnnotifiedWaitlistIsRegionAgnostic: a slot opening in "na" must
// reach an "eu"-joined waiter: selection is a single global FIFO regardless
// of the row's requested region (spec §3.3). a1 joins "eu" first, a2 joins
// "na" second -> Oldest returns a1 even though the caller's opened region
// ("na") differs from a1's requested region ("eu").
func TestOldestUnnotifiedWaitlistIsRegionAgnostic(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()

	a1 := seedAccount(t, s)
	a2 := seedAccount(t, s)

	if _, err := s.InsertWaitlist(ctx, a1, "eu"); err != nil {
		t.Fatalf("insert a1 (eu): %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, a2, "na"); err != nil {
		t.Fatalf("insert a2 (na): %v", err)
	}

	oldest, err := s.OldestUnnotifiedWaitlist(ctx)
	if err != nil {
		t.Fatalf("oldest: %v", err)
	}
	if oldest == nil || oldest.AccountID != a1 {
		t.Fatalf("oldest = %+v, want a1 (joined eu, but globally oldest)", oldest)
	}
	if oldest.Region != "eu" {
		t.Fatalf("oldest.Region = %q, want eu (requested-region telemetry preserved)", oldest.Region)
	}
}

// TestMarkWaitlistNotifiedAndClaimed: stamps are set and readable back.
func TestMarkWaitlistNotifiedAndClaimed(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()
	acc := seedAccount(t, s)

	if _, err := s.InsertWaitlist(ctx, acc, "eu"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	entry, err := s.GetWaitlistByAccount(ctx, acc)
	if err != nil || entry == nil {
		t.Fatalf("get: %+v %v", entry, err)
	}

	if err := s.MarkWaitlistNotified(ctx, entry.ID); err != nil {
		t.Fatalf("mark notified: %v", err)
	}
	entry, err = s.GetWaitlistByAccount(ctx, acc)
	if err != nil || entry == nil || entry.NotifiedAt == nil {
		t.Fatalf("after notify: %+v %v", entry, err)
	}
	if entry.ClaimedAt != nil {
		t.Fatalf("notify must not claim: %+v", entry)
	}

	if err := s.MarkWaitlistClaimed(ctx, acc); err != nil {
		t.Fatalf("mark claimed: %v", err)
	}
	entry, err = s.GetWaitlistByAccount(ctx, acc)
	if err != nil || entry == nil || entry.ClaimedAt == nil {
		t.Fatalf("after claim: %+v %v", entry, err)
	}
}

// TestDeleteWaitlist: explicit Leave hard-removes the row.
func TestDeleteWaitlist(t *testing.T) {
	s := freshStore(t)
	cleanWaitlist(t, s)
	ctx := context.Background()
	acc := seedAccount(t, s)

	if _, err := s.InsertWaitlist(ctx, acc, "eu"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := s.DeleteWaitlist(ctx, acc); err != nil {
		t.Fatalf("delete: %v", err)
	}
	entry, err := s.GetWaitlistByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("get after delete: %v", err)
	}
	if entry != nil {
		t.Fatalf("after delete: want nil, got %+v", entry)
	}
}
