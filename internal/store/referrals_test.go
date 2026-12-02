package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"mchost/internal/store/sqlc"
)

// TestReferralsSchemaRoundTrip is a schema smoke test for migration 0035:
// the referee-unique constraint on referrals must make a second InsertReferral
// for the same referee a silent no-op (ON CONFLICT (referee_account) DO NOTHING).
func TestReferralsSchemaRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	a1 := seedAccount(t, s)
	a2 := seedAccount(t, s)

	n, err := s.q.InsertReferral(ctx, sqlc.InsertReferralParams{ReferrerAccount: a1, RefereeAccount: a2, CodeUsed: "ABC123XY"})
	if err != nil || n != 1 {
		t.Fatalf("InsertReferral: n=%d err=%v", n, err)
	}
	// referee-unique: a second inviter for a2 is a no-op
	n2, err := s.q.InsertReferral(ctx, sqlc.InsertReferralParams{ReferrerAccount: a1, RefereeAccount: a2, CodeUsed: "OTHER999"})
	if err != nil {
		t.Fatalf("InsertReferral (dup referee): %v", err)
	}
	if n2 != 0 {
		t.Fatalf("duplicate referee should no-op, got n=%d", n2)
	}
}

// TestEnsureReferralCodeStableAndUnique covers lazy per-account referral-code
// generation: first call generates+persists, later calls return the same
// code, and different accounts get different codes.
func TestEnsureReferralCodeStableAndUnique(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	a1 := seedAccount(t, s)
	a2 := seedAccount(t, s)

	c1, err := s.EnsureReferralCode(ctx, a1)
	if err != nil || len(c1) != 8 {
		t.Fatalf("code1=%q err=%v", c1, err)
	}
	again, err := s.EnsureReferralCode(ctx, a1)
	if err != nil {
		t.Fatalf("EnsureReferralCode (again): %v", err)
	}
	if again != c1 {
		t.Fatalf("code must be stable: %q != %q", again, c1)
	}
	c2, err := s.EnsureReferralCode(ctx, a2)
	if err != nil {
		t.Fatalf("EnsureReferralCode (a2): %v", err)
	}
	if c2 == c1 {
		t.Fatalf("codes must differ across accounts")
	}
}

// TestAttachReferralGuards covers AttachReferral's guards: a valid code attaches
// a pending referral; self-referral, unknown code, and duplicate-referee are all
// silent no-ops (nil error, no row change) — attaching a referral must never fail
// signup.
func TestAttachReferralGuards(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	ref := seedAccount(t, s)
	code, _ := s.EnsureReferralCode(ctx, ref)
	invitee := seedAccount(t, s)

	// valid attach
	if err := s.AttachReferral(ctx, code, invitee, 20); err != nil {
		t.Fatalf("valid: %v", err)
	}
	r, err := s.q.GetReferralByReferee(ctx, invitee)
	if err != nil || r.ReferrerAccount != ref || r.Status != "pending" {
		t.Fatalf("row=%+v err=%v", r, err)
	}

	// self-referral: no-op
	selfCode, _ := s.EnsureReferralCode(ctx, invitee)
	if err := s.AttachReferral(ctx, selfCode, invitee, 20); err != nil {
		t.Fatalf("self err: %v", err)
	}
	// still points at original ref (unchanged, referee-unique)
	r2, _ := s.q.GetReferralByReferee(ctx, invitee)
	if r2.ReferrerAccount != ref {
		t.Fatalf("referee-unique violated: %+v", r2)
	}

	// unknown code: no-op, no error
	fresh := seedAccount(t, s)
	if err := s.AttachReferral(ctx, "ZZZZZZZZ", fresh, 20); err != nil {
		t.Fatalf("unknown code err: %v", err)
	}
	if _, err := s.q.GetReferralByReferee(ctx, fresh); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("unknown code should attach nothing, got err=%v", err)
	}
}

// TestSignupAttachesReferral covers the signup wiring: CreateUserAccount with a
// valid inbound referralCode attaches a pending referral pointing at the
// referrer in the same transaction, AND the new account is issued its own
// referral_code — both without a second round-trip.
func TestSignupAttachesReferral(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	ref := seedAccount(t, s)
	code, err := s.EnsureReferralCode(ctx, ref)
	if err != nil {
		t.Fatalf("EnsureReferralCode: %v", err)
	}
	acc, _, _, err := s.CreateUserAccount(ctx, "invitee-"+randID()+"@example.com", "hash", 1_000_000, "", code, 20)
	if err != nil {
		t.Fatal(err)
	}
	row, err := s.q.GetReferralByReferee(ctx, acc)
	if err != nil || row.ReferrerAccount != ref {
		t.Fatalf("referral not attached: %+v err=%v", row, err)
	}
	// new account also has its own code
	self, err := s.q.GetReferralCode(ctx, acc)
	if err != nil {
		t.Fatalf("GetReferralCode: %v", err)
	}
	if !self.Valid || self.String == "" {
		t.Fatalf("new account has no referral_code")
	}
}

// createUnverifiedAccountWithToken creates a fresh account (no signup credit)
// and returns its accountID plus the verify token CreateUserAccount issues, so
// the caller can drive VerifyEmailByToken directly.
func createUnverifiedAccountWithToken(t *testing.T, s *Store) (accountID, token string) {
	t.Helper()
	ctx := context.Background()
	email := "invitee-" + randID() + "@e.com"
	accountID, _, token, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("createUnverifiedAccountWithToken: %v", err)
	}
	return accountID, token
}

// walletBalance reads the current wallet balance (micros) for an account.
func walletBalance(t *testing.T, s *Store, accountID string) int64 {
	t.Helper()
	w, err := s.GetWallet(context.Background(), accountID)
	if err != nil {
		t.Fatalf("walletBalance: %v", err)
	}
	return w.BalanceMicros
}

// TestVerifyEmailCreditsRefereeBonus covers Gate 1: verifying the email of an
// account that was referred credits the referee bonus exactly once, in the
// same transaction as the verify, via the referral_bonus ledger kind.
func TestVerifyEmailCreditsRefereeBonus(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	ref := seedAccount(t, s)
	code, err := s.EnsureReferralCode(ctx, ref)
	if err != nil {
		t.Fatalf("EnsureReferralCode: %v", err)
	}
	invitee, token := createUnverifiedAccountWithToken(t, s)
	if err := s.AttachReferral(ctx, code, invitee, 20); err != nil {
		t.Fatalf("AttachReferral: %v", err)
	}

	before := walletBalance(t, s, invitee)
	if _, err := s.VerifyEmailByToken(ctx, token, 1_000_000); err != nil {
		t.Fatalf("verify: %v", err)
	}
	after := walletBalance(t, s, invitee)
	if after-before != 1_000_000 {
		t.Fatalf("bonus not credited: delta=%d", after-before)
	}

	// Idempotent: the dedup key is "referral_bonus:<accountID>" (one per referee),
	// so the referral_bonus ledger sum must be exactly the bonus, never doubled.
	sum, err := s.q.SumLedgerKindForAccount(ctx, sqlc.SumLedgerKindForAccountParams{AccountID: invitee, Kind: "referral_bonus"})
	if err != nil {
		t.Fatalf("SumLedgerKindForAccount: %v", err)
	}
	if sum != 1_000_000 {
		t.Fatalf("referral_bonus sum=%d, want 1000000", sum)
	}
}

// TestVerifyEmailNoBonusWithoutReferral covers the common case: an account with
// no referral row must verify cleanly with zero bonus credited (no spurious
// ledger entry, no error from the missing-row lookup).
func TestVerifyEmailNoBonusWithoutReferral(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	invitee, token := createUnverifiedAccountWithToken(t, s)

	before := walletBalance(t, s, invitee)
	u, err := s.VerifyEmailByToken(ctx, token, 1_000_000)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !u.EmailVerified {
		t.Fatal("verify: EmailVerified = false, want true")
	}
	after := walletBalance(t, s, invitee)
	if after != before {
		t.Fatalf("balance changed without a referral: before=%d after=%d", before, after)
	}
}

// TestVerifyEmailBonusDisabledWhenZero covers refereeBonusMicros == 0 (config
// default / feature off): even with a pending referral, no bonus is credited.
func TestVerifyEmailBonusDisabledWhenZero(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	ref := seedAccount(t, s)
	code, err := s.EnsureReferralCode(ctx, ref)
	if err != nil {
		t.Fatalf("EnsureReferralCode: %v", err)
	}
	invitee, token := createUnverifiedAccountWithToken(t, s)
	if err := s.AttachReferral(ctx, code, invitee, 20); err != nil {
		t.Fatalf("AttachReferral: %v", err)
	}

	before := walletBalance(t, s, invitee)
	if _, err := s.VerifyEmailByToken(ctx, token, 0); err != nil {
		t.Fatalf("verify: %v", err)
	}
	after := walletBalance(t, s, invitee)
	if after != before {
		t.Fatalf("balance changed despite bonusMicros=0: before=%d after=%d", before, after)
	}
}

// TestTopUpCompletesReferralAndRewardsReferrer covers Gate 2: an invitee's
// first real, qualifying top-up (micros >= minTopUpMicros) completes the
// pending referral and credits the referrer the reward exactly once — a
// second qualifying top-up must not re-reward (idempotent via the
// "referral_reward:<referee>" dedup key).
func TestTopUpCompletesReferralAndRewardsReferrer(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	ref := seedAccount(t, s)
	code, err := s.EnsureReferralCode(ctx, ref)
	if err != nil {
		t.Fatalf("EnsureReferralCode: %v", err)
	}
	invitee := seedAccount(t, s)
	if err := s.AttachReferral(ctx, code, invitee, 20); err != nil {
		t.Fatalf("AttachReferral: %v", err)
	}

	refBefore := walletBalance(t, s, ref)
	// qualifying top-up ($5)
	if _, err := s.ProcessTopUp(ctx, "paddle:evt1", invitee, 5_000_000, 3_000_000, 5_000_000, 20); err != nil {
		t.Fatalf("ProcessTopUp: %v", err)
	}
	if got := walletBalance(t, s, ref) - refBefore; got != 3_000_000 {
		t.Fatalf("referrer reward=%d, want 3000000", got)
	}
	row, err := s.q.GetReferralByReferee(ctx, invitee)
	if err != nil {
		t.Fatalf("GetReferralByReferee: %v", err)
	}
	if row.Status != "completed" {
		t.Fatalf("status=%s, want completed", row.Status)
	}

	// idempotent: a second qualifying top-up does not re-reward
	refMid := walletBalance(t, s, ref)
	if _, err := s.ProcessTopUp(ctx, "paddle:evt2", invitee, 5_000_000, 3_000_000, 5_000_000, 20); err != nil {
		t.Fatalf("ProcessTopUp (2nd): %v", err)
	}
	if walletBalance(t, s, ref) != refMid {
		t.Fatalf("referrer double-rewarded")
	}
}

// TestTopUpBelowThresholdDoesNotReward covers the threshold guard: a top-up
// below minTopUpMicros must not complete the referral or reward the
// referrer, even though a pending referral exists (defense in depth — Paddle's
// own minimum should already prevent this, but the store must not trust that).
func TestTopUpBelowThresholdDoesNotReward(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	ref := seedAccount(t, s)
	code, err := s.EnsureReferralCode(ctx, ref)
	if err != nil {
		t.Fatalf("EnsureReferralCode: %v", err)
	}
	invitee := seedAccount(t, s)
	if err := s.AttachReferral(ctx, code, invitee, 20); err != nil {
		t.Fatalf("AttachReferral: %v", err)
	}

	refBefore := walletBalance(t, s, ref)
	// below-threshold top-up (should not happen via Paddle min, but guard it)
	if _, err := s.ProcessTopUp(ctx, "paddle:small", invitee, 1_000_000, 3_000_000, 5_000_000, 20); err != nil {
		t.Fatalf("ProcessTopUp: %v", err)
	}
	if walletBalance(t, s, ref) != refBefore {
		t.Fatalf("rewarded below threshold")
	}
	row, err := s.q.GetReferralByReferee(ctx, invitee)
	if err != nil {
		t.Fatalf("GetReferralByReferee: %v", err)
	}
	if row.Status != "pending" {
		t.Fatalf("status=%s, want pending", row.Status)
	}
}

// TestTopUpRespectsReferrerCap covers the HARD cap (Important finding fix): the
// cap must be enforced at REWARD time (ProcessTopUp), not just at attach time —
// otherwise a burst of invitees who all attach while completed<cap can all
// later convert and push completed referrals (and payout) past the cap. With
// cap=1: the first referee's qualifying top-up completes+rewards (0->1,
// reaching the cap); a second referee attaches (attach-time check still sees
// completed==1>=cap, so AttachReferral itself would normally skip it — to
// exercise the reward-time check specifically we attach the second referee
// BEFORE the first one converts, so both attach while completed==0<cap, then
// both attempt to convert). Only the first conversion (which brings the
// referrer to the cap) may reward; the second must leave its referral pending
// and must NOT credit the referrer, even though it was a valid, qualifying
// top-up.
func TestTopUpRespectsReferrerCap(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	const refCap = 1

	ref := seedAccount(t, s)
	code, err := s.EnsureReferralCode(ctx, ref)
	if err != nil {
		t.Fatalf("EnsureReferralCode: %v", err)
	}

	// Both referees attach while completed==0<cap (attach-time gate passes for
	// both — this is the burst scenario from the finding).
	invitee1 := seedAccount(t, s)
	if err := s.AttachReferral(ctx, code, invitee1, refCap); err != nil {
		t.Fatalf("AttachReferral (1): %v", err)
	}
	invitee2 := seedAccount(t, s)
	if err := s.AttachReferral(ctx, code, invitee2, refCap); err != nil {
		t.Fatalf("AttachReferral (2): %v", err)
	}

	// First referee converts: completed 0 -> 1, reaching the cap. Rewarded.
	if _, err := s.ProcessTopUp(ctx, "paddle:cap-evt1", invitee1, 5_000_000, 3_000_000, 5_000_000, refCap); err != nil {
		t.Fatalf("ProcessTopUp (1): %v", err)
	}
	row1, err := s.q.GetReferralByReferee(ctx, invitee1)
	if err != nil || row1.Status != "completed" {
		t.Fatalf("referral 1: row=%+v err=%v, want status=completed", row1, err)
	}

	refAfterFirst := walletBalance(t, s, ref)
	if refAfterFirst != 3_000_000 {
		t.Fatalf("referrer reward after 1st conversion = %d, want 3000000", refAfterFirst)
	}

	// Second referee also makes a qualifying top-up, but the referrer is now AT
	// the cap (completed==1>=cap==1). The hard cap must block this reward:
	// balance must not increase, and the referral must stay pending (not
	// completed, not silently dropped — a later cap raise could still honor it).
	if _, err := s.ProcessTopUp(ctx, "paddle:cap-evt2", invitee2, 5_000_000, 3_000_000, 5_000_000, refCap); err != nil {
		t.Fatalf("ProcessTopUp (2): %v", err)
	}
	refAfterSecond := walletBalance(t, s, ref)
	if refAfterSecond != refAfterFirst {
		t.Fatalf("referrer reward after cap reached: balance=%d, want unchanged %d (hard cap violated)", refAfterSecond, refAfterFirst)
	}
	row2, err := s.q.GetReferralByReferee(ctx, invitee2)
	if err != nil {
		t.Fatalf("GetReferralByReferee (2): %v", err)
	}
	if row2.Status != "pending" {
		t.Fatalf("referral 2 status=%s, want pending (over-cap reward must not complete it)", row2.Status)
	}

	// The top-up itself (the invitee's own money) must still have credited
	// normally — only the REFERRAL REWARD is capped, not the invitee's top-up.
	if got := walletBalance(t, s, invitee2); got != 5_000_000 {
		t.Fatalf("invitee2 top-up not credited: balance=%d, want 5000000", got)
	}
}

// TestGetReferralInfo covers the read-model aggregate: a fresh account gets an
// 8-char code with zero invited/earned; the counts must line up with a
// completed referral and its reward once one exists.
func TestGetReferralInfo(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	ref := seedAccount(t, s)
	code, invited, earned, err := s.GetReferralInfo(ctx, ref)
	if err != nil || len(code) != 8 || invited != 0 || earned != 0 {
		t.Fatalf("fresh: code=%q invited=%d earned=%d err=%v", code, invited, earned, err)
	}

	invitee := seedAccount(t, s)
	if err := s.AttachReferral(ctx, code, invitee, 20); err != nil {
		t.Fatalf("AttachReferral: %v", err)
	}
	if _, err := s.ProcessTopUp(ctx, "paddle:info1", invitee, 5_000_000, 3_000_000, 5_000_000, 20); err != nil {
		t.Fatalf("ProcessTopUp: %v", err)
	}

	code2, invited2, earned2, err := s.GetReferralInfo(ctx, ref)
	if err != nil {
		t.Fatalf("GetReferralInfo (after reward): %v", err)
	}
	if code2 != code {
		t.Fatalf("code must be stable: %q != %q", code2, code)
	}
	if invited2 != 1 {
		t.Fatalf("invited=%d, want 1", invited2)
	}
	if earned2 != 3_000_000 {
		t.Fatalf("earned=%d, want 3000000", earned2)
	}
}
