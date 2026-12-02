package store

import (
	"context"
	"errors"
	"testing"
)

func TestContributionDuplicateURLRejected(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	a1, a2 := seedAccount(t, s), seedAccount(t, s)

	if _, err := s.CreateContribution(ctx, Contribution{
		AccountID: a1, Kind: "video", URL: "https://youtu.be/AbC", URLNorm: "https://youtu.be/AbC", RewardMicros: 30_000_000,
	}); err != nil {
		t.Fatalf("first insert: %v", err)
	}
	_, err := s.CreateContribution(ctx, Contribution{
		AccountID: a2, Kind: "video", URL: "https://youtu.be/AbC", URLNorm: "https://youtu.be/AbC", RewardMicros: 30_000_000,
	})
	if !errors.Is(err, ErrDuplicateContribURL) {
		t.Fatalf("second insert err = %v, want ErrDuplicateContribURL", err)
	}
}

func TestContributionMonthTotalsCountPending(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)

	if _, err := s.CreateContribution(ctx, Contribution{
		AccountID: acc, Kind: "post", URL: "https://a.test/1", URLNorm: "https://a.test/1", RewardMicros: 10_000_000,
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	// A SECOND account with its own contribution: without it, the assertion below
	// would pass even if the program sum were accidentally account-scoped, or if
	// ContributionMonthTotals returned (acc, acc).
	other := seedAccount(t, s)
	if _, err := s.CreateContribution(ctx, Contribution{
		AccountID: other, Kind: "video", URL: "https://a.test/2", URLNorm: "https://a.test/2", RewardMicros: 30_000_000,
	}); err != nil {
		t.Fatalf("insert (other account): %v", err)
	}
	accMicros, progMicros, err := s.ContributionMonthTotals(ctx, acc)
	if err != nil {
		t.Fatalf("totals: %v", err)
	}
	if accMicros != 10_000_000 {
		t.Fatalf("account total = %d, want 10000000 (pending must count, other accounts must not)", accMicros)
	}
	if progMicros != 40_000_000 {
		t.Fatalf("program total = %d, want 40000000 (must span every account)", progMicros)
	}

	// The admin review queue reads this with an EMPTY account id to get the
	// program total alone (internal/api/contribution_admin.go), and the store
	// skips the per-account query for that case. Pin both halves: the program
	// figure the reviewer acts on must still be the real one, and the account
	// half a plain zero rather than some accidental total.
	noAcc, progAll, err := s.ContributionMonthTotals(ctx, "")
	if err != nil {
		t.Fatalf("totals(\"\"): %v", err)
	}
	if noAcc != 0 {
		t.Fatalf("account total for an empty account id = %d, want 0", noAcc)
	}
	if progAll != 40_000_000 {
		t.Fatalf("program total for an empty account id = %d, want 40000000", progAll)
	}
}

func TestCountContributionsThisMonthIsAccountScoped(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, other := seedAccount(t, s), seedAccount(t, s)

	for _, u := range []string{"https://a.test/d1", "https://a.test/d2"} {
		if _, err := s.CreateContribution(ctx, Contribution{
			AccountID: acc, Kind: "post", URL: u, URLNorm: u, RewardMicros: 10_000_000,
		}); err != nil {
			t.Fatalf("insert %s: %v", u, err)
		}
	}
	if _, err := s.CreateContribution(ctx, Contribution{
		AccountID: other, Kind: "post", URL: "https://a.test/d3", URLNorm: "https://a.test/d3", RewardMicros: 10_000_000,
	}); err != nil {
		t.Fatalf("insert (other account): %v", err)
	}
	n, err := s.CountContributionsThisMonth(ctx, acc)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 2 {
		t.Fatalf("month count = %d, want 2 (this account only)", n)
	}
}

func TestListContributionsByAccountDoesNotLeakOtherAccounts(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, other := seedAccount(t, s), seedAccount(t, s)

	mine, err := s.CreateContribution(ctx, Contribution{
		AccountID: acc, Kind: "post", URL: "https://a.test/mine", URLNorm: "https://a.test/mine", RewardMicros: 10_000_000,
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if _, err := s.CreateContribution(ctx, Contribution{
		AccountID: other, Kind: "post", URL: "https://a.test/theirs", URLNorm: "https://a.test/theirs", RewardMicros: 10_000_000,
	}); err != nil {
		t.Fatalf("insert (other account): %v", err)
	}
	rows, err := s.ListContributionsByAccount(ctx, acc, 50)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != mine.ID {
		t.Fatalf("list returned %d rows %+v, want only this account's one row", len(rows), rows)
	}
}

func TestApproveContributionIsIdempotent(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)

	c, err := s.CreateContribution(ctx, Contribution{
		AccountID: acc, Kind: "video", URL: "https://a.test/v", URLNorm: "https://a.test/v", RewardMicros: 30_000_000,
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	before, err := s.GetWallet(ctx, acc)
	if err != nil {
		t.Fatalf("wallet: %v", err)
	}
	ok, err := s.ApproveContributionAndCredit(ctx, c.ID, 30_000_000, "admin@truetick.gg")
	if err != nil || !ok {
		t.Fatalf("first approve: ok=%v err=%v", ok, err)
	}
	ok2, err := s.ApproveContributionAndCredit(ctx, c.ID, 30_000_000, "admin@truetick.gg")
	if err != nil {
		t.Fatalf("second approve: %v", err)
	}
	if ok2 {
		t.Fatal("second approve reported a payout; must be a no-op")
	}
	after, err := s.GetWallet(ctx, acc)
	if err != nil {
		t.Fatalf("wallet: %v", err)
	}
	if after.BalanceMicros-before.BalanceMicros != 30_000_000 {
		t.Fatalf("credited %d, want exactly 30000000", after.BalanceMicros-before.BalanceMicros)
	}
}

func TestRejectContributionCreditsNothing(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)

	c, err := s.CreateContribution(ctx, Contribution{
		AccountID: acc, Kind: "post", URL: "https://a.test/p", URLNorm: "https://a.test/p", RewardMicros: 10_000_000,
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	before, _ := s.GetWallet(ctx, acc)
	ok, err := s.RejectContribution(ctx, c.ID, "no disclosure in the content", "admin@truetick.gg")
	if err != nil || !ok {
		t.Fatalf("reject: ok=%v err=%v", ok, err)
	}
	after, _ := s.GetWallet(ctx, acc)
	if after.BalanceMicros != before.BalanceMicros {
		t.Fatalf("reject moved money: %d -> %d", before.BalanceMicros, after.BalanceMicros)
	}
	accMicros, _, err := s.ContributionMonthTotals(ctx, acc)
	if err != nil {
		t.Fatalf("totals: %v", err)
	}
	if accMicros != 0 {
		t.Fatalf("rejected row still occupies the cap: %d", accMicros)
	}
}

func TestRejectedURLCanBeResubmitted(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)

	c, err := s.CreateContribution(ctx, Contribution{
		AccountID: acc, Kind: "video", URL: "https://a.test/v2", URLNorm: "https://a.test/v2", RewardMicros: 30_000_000,
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if _, err := s.RejectContribution(ctx, c.ID, "no disclosure in the content", "admin@truetick.gg"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	// The usual rejection is fixed on the SAME url, so the partial unique index
	// must let the corrected submission through.
	if _, err := s.CreateContribution(ctx, Contribution{
		AccountID: acc, Kind: "video", URL: "https://a.test/v2", URLNorm: "https://a.test/v2", RewardMicros: 30_000_000,
	}); err != nil {
		t.Fatalf("resubmit after reject: %v", err)
	}
}
