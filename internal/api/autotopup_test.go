package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"mchost/internal/billing"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeAutoTopUp is the in-memory stand-in for the AutoTopUp port (mirrors
// fakeReferrals's style).
type fakeAutoTopUp struct {
	settings store.AutoTopUpSettings
	getErr   error
	upserted *store.AutoTopUpSettings
	burn     int64
	days     int32
}

func (f *fakeAutoTopUp) GetAutoTopUpSettings(_ context.Context, _ string) (store.AutoTopUpSettings, error) {
	return f.settings, f.getErr
}
func (f *fakeAutoTopUp) UpsertAutoTopUpSettings(_ context.Context, a store.AutoTopUpSettings) error {
	f.upserted = &a
	return nil
}
func (f *fakeAutoTopUp) WalletBurn7d(_ context.Context, _ string) (int64, int32, error) {
	return f.burn, f.days, nil
}

func newAutoTopUpTestService(t *testing.T, fa *fakeAutoTopUp) *Service {
	t.Helper()
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetAutoTopUp(fa)
	return svc
}

// Case 1: Get without a settings row (ErrAutoTopUpNotConfigured) returns the
// honest defaults, not an error.
func TestGetAutoTopUpSettingsDefaults(t *testing.T) {
	svc := newAutoTopUpTestService(t, &fakeAutoTopUp{getErr: store.ErrAutoTopUpNotConfigured})

	resp, err := svc.GetAutoTopUpSettings(ownerCtx("acc-1"), &pb.GetAutoTopUpSettingsRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	got := resp.Settings
	if got.Enabled || got.ThresholdMicros != billing.DefaultAutoTopUpThresholdMicros ||
		got.AmountMicros != billing.DefaultAutoTopUpAmountMicros || got.MonthlyCapMicros != billing.DefaultAutoTopUpCapMicros {
		t.Fatalf("defaults = %+v", got)
	}
}

// Case 2: Get for a different account than the caller's own is PermissionDenied.
func TestGetAutoTopUpSettingsWrongAccount(t *testing.T) {
	svc := newAutoTopUpTestService(t, &fakeAutoTopUp{getErr: store.ErrAutoTopUpNotConfigured})

	_, err := svc.GetAutoTopUpSettings(ownerCtx("other"), &pb.GetAutoTopUpSettingsRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
}

// Case 3: Set with valid values upserts exactly those values and mirrors them
// back in the response.
func TestSetAutoTopUpSettingsValid(t *testing.T) {
	fa := &fakeAutoTopUp{}
	svc := newAutoTopUpTestService(t, fa)

	resp, err := svc.SetAutoTopUpSettings(ownerCtx("acc-1"), &pb.SetAutoTopUpSettingsRequest{
		AccountId: "acc-1",
		Settings: &pb.AutoTopUpSettings{
			Enabled:          true,
			ThresholdMicros:  1_000_000,
			AmountMicros:     5_000_000,
			MonthlyCapMicros: 20_000_000,
		},
	})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if fa.upserted == nil {
		t.Fatal("upsert was not called")
	}
	if fa.upserted.AccountID != "acc-1" || !fa.upserted.Enabled || fa.upserted.ThresholdMicros != 1_000_000 ||
		fa.upserted.AmountMicros != 5_000_000 || fa.upserted.MonthlyCapMicros != 20_000_000 {
		t.Fatalf("upserted = %+v", fa.upserted)
	}
	got := resp.Settings
	if !got.Enabled || got.ThresholdMicros != 1_000_000 || got.AmountMicros != 5_000_000 || got.MonthlyCapMicros != 20_000_000 {
		t.Fatalf("response = %+v", got)
	}
}

// Case 4: amount outside the allowed top-up packages is rejected.
func TestSetAutoTopUpSettingsRejectsBadAmount(t *testing.T) {
	svc := newAutoTopUpTestService(t, &fakeAutoTopUp{})

	_, err := svc.SetAutoTopUpSettings(ownerCtx("acc-1"), &pb.SetAutoTopUpSettingsRequest{
		AccountId: "acc-1",
		Settings: &pb.AutoTopUpSettings{
			Enabled:          true,
			ThresholdMicros:  1_000_000,
			AmountMicros:     7_000_000,
			MonthlyCapMicros: 20_000_000,
		},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}

// Case 5: cap below amount, and threshold <= 0 or above the $10 sanity ceiling,
// are all rejected.
func TestSetAutoTopUpSettingsRejectsBadCapAndThreshold(t *testing.T) {
	svc := newAutoTopUpTestService(t, &fakeAutoTopUp{})

	_, err := svc.SetAutoTopUpSettings(ownerCtx("acc-1"), &pb.SetAutoTopUpSettingsRequest{
		AccountId: "acc-1",
		Settings: &pb.AutoTopUpSettings{
			ThresholdMicros:  1_000_000,
			AmountMicros:     5_000_000,
			MonthlyCapMicros: 1_000_000, // < amount
		},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("cap < amount: err = %v, want InvalidArgument", err)
	}

	_, err = svc.SetAutoTopUpSettings(ownerCtx("acc-1"), &pb.SetAutoTopUpSettingsRequest{
		AccountId: "acc-1",
		Settings: &pb.AutoTopUpSettings{
			ThresholdMicros:  0, // <= 0
			AmountMicros:     5_000_000,
			MonthlyCapMicros: 20_000_000,
		},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("threshold <= 0: err = %v, want InvalidArgument", err)
	}

	_, err = svc.SetAutoTopUpSettings(ownerCtx("acc-1"), &pb.SetAutoTopUpSettingsRequest{
		AccountId: "acc-1",
		Settings: &pb.AutoTopUpSettings{
			ThresholdMicros:  10_000_001, // > $10 ceiling
			AmountMicros:     5_000_000,
			MonthlyCapMicros: 20_000_000,
		},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("threshold > $10: err = %v, want InvalidArgument", err)
	}
}

// Case 6: a non-owner member (x-user-id present, role "member") is denied
// Set even though the account matches.
func TestSetAutoTopUpSettingsRejectsNonOwner(t *testing.T) {
	fa := &fakeAutoTopUp{}
	svc := newAutoTopUpTestService(t, fa)
	svc.members = &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"u2": "member"},
	}}

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1", "x-user-id", "u2"))
	_, err := svc.SetAutoTopUpSettings(ctx, &pb.SetAutoTopUpSettingsRequest{
		AccountId: "acc-1",
		Settings: &pb.AutoTopUpSettings{
			Enabled:          true,
			ThresholdMicros:  1_000_000,
			AmountMicros:     5_000_000,
			MonthlyCapMicros: 20_000_000,
		},
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
	if fa.upserted != nil {
		t.Fatal("upsert should not have been called for a non-owner")
	}
}

// Case 6b: the member/owner gates genuinely differ — a non-owner member can
// read the spend forecast ("member" gate) but is denied writing settings
// ("owner" gate), using the exact same caller context.
func TestSpendForecastAllowsMemberButSetRejects(t *testing.T) {
	fa := &fakeAutoTopUp{burn: 700_000, days: 5}
	svc := newAutoTopUpTestService(t, fa)
	svc.members = &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"u2": "member"},
	}}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1", "x-user-id", "u2"))

	resp, err := svc.GetSpendForecast(ctx, &pb.GetSpendForecastRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("member GetSpendForecast: err = %v, want nil", err)
	}
	if resp.WeeklyBurnMicros != 700_000 || resp.ActiveDays != 5 {
		t.Fatalf("resp = %+v, want burn=700000 days=5", resp)
	}

	_, err = svc.SetAutoTopUpSettings(ctx, &pb.SetAutoTopUpSettingsRequest{
		AccountId: "acc-1",
		Settings: &pb.AutoTopUpSettings{
			Enabled:          true,
			ThresholdMicros:  1_000_000,
			AmountMicros:     5_000_000,
			MonthlyCapMicros: 20_000_000,
		},
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member SetAutoTopUpSettings: err = %v, want PermissionDenied", err)
	}
	if fa.upserted != nil {
		t.Fatal("upsert should not have been called for a non-owner member")
	}
}

// Case 7: GetSpendForecast happy path mirrors the store numbers; a different
// account than the caller's own is PermissionDenied.
func TestGetSpendForecast(t *testing.T) {
	svc := newAutoTopUpTestService(t, &fakeAutoTopUp{burn: 700_000, days: 5})

	resp, err := svc.GetSpendForecast(ownerCtx("acc-1"), &pb.GetSpendForecastRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.WeeklyBurnMicros != 700_000 || resp.ActiveDays != 5 {
		t.Fatalf("resp = %+v, want burn=700000 days=5", resp)
	}

	_, err = svc.GetSpendForecast(ownerCtx("other"), &pb.GetSpendForecastRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("wrong account: err = %v, want PermissionDenied", err)
	}
}
