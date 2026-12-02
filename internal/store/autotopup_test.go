package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestAutoTopUpSettingsRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)

	if _, err := s.GetAutoTopUpSettings(ctx, acc); !errors.Is(err, ErrAutoTopUpNotConfigured) {
		t.Fatalf("get before upsert: err = %v, want ErrAutoTopUpNotConfigured", err)
	}

	in := AutoTopUpSettings{AccountID: acc, Enabled: true,
		ThresholdMicros: 1_000_000, AmountMicros: 5_000_000, MonthlyCapMicros: 20_000_000}
	if err := s.UpsertAutoTopUpSettings(ctx, in); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, err := s.GetAutoTopUpSettings(ctx, acc)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !got.Enabled || got.ThresholdMicros != 1_000_000 || got.AmountMicros != 5_000_000 ||
		got.MonthlyCapMicros != 20_000_000 || got.EpisodeNoticeCount != 0 || !got.LastTriggeredAt.IsZero() {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}

	in.Enabled = false
	in.AmountMicros = 10_000_000
	if err := s.UpsertAutoTopUpSettings(ctx, in); err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	got, _ = s.GetAutoTopUpSettings(ctx, acc)
	if got.Enabled || got.AmountMicros != 10_000_000 {
		t.Fatalf("upsert did not update: %+v", got)
	}
}

// creditWallet bumps an account's wallet balance via the existing top-up path
// (unique eventID per call so ProcessTopUp's idempotency guard doesn't dedup
// separate credits). refererRewardMicros=0 so no referral side effects fire.
func creditWallet(t *testing.T, s *Store, accountID string, micros int64) {
	t.Helper()
	if _, err := s.ProcessTopUp(context.Background(), "credit:"+randID(), accountID, micros, 0, 0, 0); err != nil {
		t.Fatalf("creditWallet: %v", err)
	}
}

func TestAutoTopUpTriggerMachinery(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	if err := s.UpsertAutoTopUpSettings(ctx, AutoTopUpSettings{
		AccountID: acc, Enabled: true,
		ThresholdMicros: 1_000_000, AmountMicros: 5_000_000, MonthlyCapMicros: 20_000_000,
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// Баланс 0.50$ < порога 1$ → кандидат.
	creditWallet(t, s, acc, 500_000)
	cands, err := s.ListAutoTopUpCandidates(ctx)
	if err != nil || len(cands) != 1 || cands[0].AccountID != acc || cands[0].BalanceMicros != 500_000 {
		t.Fatalf("candidates = %+v, err %v; want 1 row for %s", cands, err, acc)
	}

	// Первый claim проходит, немедленный второй — нет (cooldown 24h).
	ok, err := s.ClaimAutoTopUpTrigger(ctx, acc)
	if err != nil || !ok {
		t.Fatalf("first claim: ok=%v err=%v", ok, err)
	}
	ok, err = s.ClaimAutoTopUpTrigger(ctx, acc)
	if err != nil || ok {
		t.Fatalf("second claim within cooldown: ok=%v err=%v, want false", ok, err)
	}
	got, _ := s.GetAutoTopUpSettings(ctx, acc)
	if got.EpisodeNoticeCount != 1 || got.LastTriggeredAt.IsZero() {
		t.Fatalf("after claim: %+v", got)
	}

	// Эпизод-кап: руками выставить счётчик 3 и обнулить cooldown → claim отказывает.
	if _, err := s.pool.Exec(ctx,
		`UPDATE autotopup_settings SET episode_notice_count = 3, last_triggered_at = now() - interval '25 hours' WHERE account_id = $1`, acc); err != nil {
		t.Fatalf("seed episode cap: %v", err)
	}
	ok, _ = s.ClaimAutoTopUpTrigger(ctx, acc)
	if ok {
		t.Fatal("claim above episode cap succeeded, want refusal")
	}

	// Баланс поднялся над порогом → ResetAutoTopUpEpisodes сбрасывает счётчик.
	creditWallet(t, s, acc, 2_000_000)
	if err := s.ResetAutoTopUpEpisodes(ctx); err != nil {
		t.Fatalf("reset: %v", err)
	}
	got, _ = s.GetAutoTopUpSettings(ctx, acc)
	if got.EpisodeNoticeCount != 0 {
		t.Fatalf("episode count after reset = %d, want 0", got.EpisodeNoticeCount)
	}
	// И кандидатов больше нет.
	cands, _ = s.ListAutoTopUpCandidates(ctx)
	if len(cands) != 0 {
		t.Fatalf("candidates after refill = %+v, want none", cands)
	}
}

func TestCountAutoTopUpNoticesMonth(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	n, err := s.CountAutoTopUpNoticesMonth(ctx, acc)
	if err != nil || n != 0 {
		t.Fatalf("empty count = %d err %v", n, err)
	}
	if err := s.InsertNotification(ctx, Notification{AccountID: acc, Kind: "autotopup_link", DedupKey: "autotopup:" + acc + ":2026-07-06"}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := s.InsertNotification(ctx, Notification{AccountID: acc, Kind: "low_balance"}); err != nil { // другой kind не считается
		t.Fatalf("insert2: %v", err)
	}
	n, _ = s.CountAutoTopUpNoticesMonth(ctx, acc)
	if n != 1 {
		t.Fatalf("count = %d, want 1", n)
	}
}

func TestWalletBurn7d(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	burn, days, err := s.WalletBurn7d(ctx, acc)
	if err != nil || burn != 0 || days != 0 {
		t.Fatalf("empty: burn=%d days=%d err=%v", burn, days, err)
	}
	// Два accrual-дня по -100_000 µ$ (rollup-строки пишутся напрямую SQL'ом
	// с разными note/днями, как их пишет UpsertAccrualDay). Тайминги привязаны
	// к календарным UTC-суткам (вчера/позавчера, 12:00 UTC), а не к
	// "now() - N hours": иначе при прогоне теста в 16:00-19:59 UTC обе строки
	// попадали бы в одни и те же UTC-сутки и active_days flake'ал бы на 1.
	for i, day := range []string{"2026-07-05", "2026-07-06"} {
		if _, err := s.pool.Exec(ctx,
			`INSERT INTO ledger (account_id, ts, amount_micros, kind, server_id, note)
			 VALUES ($1,
			         (date_trunc('day', now() AT TIME ZONE 'UTC') - ($2 || ' days')::interval + interval '12 hours') AT TIME ZONE 'UTC',
			         -100000, 'accrual', 'srv1', 'accrual-day:srv1:' || $3)`,
			acc, fmt.Sprintf("%d", i+1), day); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	// Плюс один flat-день (тот же знак — ProcessFlatCharge пишет amount_micros
	// отрицательным, billing.go:194-202): прогноз должен видеть отток flat-плана
	// наравне с metered-accrual, иначе runway завышен (Finding I1).
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO ledger (account_id, ts, amount_micros, kind, server_id, note)
		 VALUES ($1,
		         (date_trunc('day', now() AT TIME ZONE 'UTC') - interval '3 days' + interval '12 hours') AT TIME ZONE 'UTC',
		         -50000, 'flat', 'srv2', 'flat-day:srv2:2026-07-04')`,
		acc); err != nil {
		t.Fatalf("seed flat: %v", err)
	}
	burn, days, err = s.WalletBurn7d(ctx, acc)
	if err != nil || burn != 250_000 || days != 3 {
		t.Fatalf("burn=%d days=%d err=%v; want 250000/3", burn, days, err)
	}
}

// Regression guard: Upsert must never touch trigger state (last_triggered_at,
// episode_notice_count) — the claim/cooldown machinery owns those columns.
func TestUpsertAutoTopUpSettingsPreservesTriggerState(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	in := AutoTopUpSettings{AccountID: acc, Enabled: true,
		ThresholdMicros: 1_000_000, AmountMicros: 5_000_000, MonthlyCapMicros: 20_000_000}
	if err := s.UpsertAutoTopUpSettings(ctx, in); err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if _, err := s.pool.Exec(ctx,
		`UPDATE autotopup_settings SET last_triggered_at = now(), episode_notice_count = 3 WHERE account_id = $1`, acc); err != nil {
		t.Fatalf("seed trigger state: %v", err)
	}
	in.AmountMicros = 10_000_000
	if err := s.UpsertAutoTopUpSettings(ctx, in); err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	got, err := s.GetAutoTopUpSettings(ctx, acc)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.EpisodeNoticeCount != 3 || got.LastTriggeredAt.IsZero() {
		t.Fatalf("upsert clobbered trigger state: %+v", got)
	}
	if got.AmountMicros != 10_000_000 {
		t.Fatalf("settings not updated: %+v", got)
	}
}

// Consent guard: an opted-out (enabled=false) account below threshold must be
// invisible to the sweep AND refused by claim — dropping `enabled` from either
// WHERE would email users who explicitly turned auto top-up off.
func TestAutoTopUpDisabledAccountExcluded(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	if err := s.UpsertAutoTopUpSettings(ctx, AutoTopUpSettings{
		AccountID: acc, Enabled: false,
		ThresholdMicros: 1_000_000, AmountMicros: 5_000_000, MonthlyCapMicros: 20_000_000,
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	creditWallet(t, s, acc, 500_000) // below threshold
	cands, err := s.ListAutoTopUpCandidates(ctx)
	if err != nil || len(cands) != 0 {
		t.Fatalf("disabled account listed as candidate: %+v err=%v", cands, err)
	}
	ok, err := s.ClaimAutoTopUpTrigger(ctx, acc)
	if err != nil || ok {
		t.Fatalf("claim on disabled account: ok=%v err=%v, want refusal", ok, err)
	}
}
