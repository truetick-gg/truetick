package api

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeSpendCap is the in-memory stand-in for the SpendCap port (mirrors
// fakeAutoTopUp's style).
type fakeSpendCap struct {
	cap           int64
	getErr        error
	setErr        error
	spend         int64
	spendErr      error
	setCalledWith *int64
}

func (f *fakeSpendCap) SpendCap(_ context.Context, _ string) (int64, error) {
	return f.cap, f.getErr
}
func (f *fakeSpendCap) SetSpendCap(_ context.Context, _ string, capMicros int64) error {
	f.setCalledWith = &capMicros
	if f.setErr != nil {
		return f.setErr
	}
	f.cap = capMicros
	return nil
}
func (f *fakeSpendCap) MonthSpend(_ context.Context, _ string) (int64, error) {
	return f.spend, f.spendErr
}

func newSpendCapTestService(t *testing.T, fs *fakeSpendCap) *Service {
	t.Helper()
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetSpendCapStore(fs)
	return svc
}

// Case 1: owner happy path — Get returns the configured cap plus the live
// month-to-date spend from the store, verbatim.
func TestGetSpendCap(t *testing.T) {
	svc := newSpendCapTestService(t, &fakeSpendCap{cap: 20_000_000, spend: 7_500_000})

	resp, err := svc.GetSpendCap(ownerCtx("acc-1"), &pb.GetSpendCapRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.CapMicros != 20_000_000 || resp.MonthSpendMicros != 7_500_000 {
		t.Fatalf("resp = %+v, want cap=20000000 spend=7500000", resp)
	}
}

// Case 2: an account with no cap configured (0 = disabled) still returns the
// live month spend, not an error.
func TestGetSpendCapDisabledStillReportsSpend(t *testing.T) {
	svc := newSpendCapTestService(t, &fakeSpendCap{cap: 0, spend: 3_000_000})

	resp, err := svc.GetSpendCap(ownerCtx("acc-1"), &pb.GetSpendCapRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.CapMicros != 0 || resp.MonthSpendMicros != 3_000_000 {
		t.Fatalf("resp = %+v, want cap=0 spend=3000000", resp)
	}
}

// Case 3: Get for a different account than the caller's own is PermissionDenied.
func TestGetSpendCapWrongAccount(t *testing.T) {
	svc := newSpendCapTestService(t, &fakeSpendCap{})

	_, err := svc.GetSpendCap(ownerCtx("other"), &pb.GetSpendCapRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
}

// Case 4: a non-owner member is denied Get (owner-only, mirrors GetAutoTopUpSettings —
// symmetric with Set since the panel is owner-gated anyway).
func TestGetSpendCapRejectsNonOwner(t *testing.T) {
	svc := newSpendCapTestService(t, &fakeSpendCap{cap: 20_000_000, spend: 1_000_000})
	svc.members = &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"u2": "member"},
	}}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1", "x-user-id", "u2"))

	_, err := svc.GetSpendCap(ctx, &pb.GetSpendCapRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
}

// Case 5: missing account_id is InvalidArgument.
func TestGetSpendCapRequiresAccountID(t *testing.T) {
	svc := newSpendCapTestService(t, &fakeSpendCap{})

	_, err := svc.GetSpendCap(context.Background(), &pb.GetSpendCapRequest{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}

// Case 6: a store error on the cap lookup surfaces as Internal, not a leaked
// driver error.
func TestGetSpendCapStoreError(t *testing.T) {
	svc := newSpendCapTestService(t, &fakeSpendCap{getErr: errors.New("db down")})

	_, err := svc.GetSpendCap(ownerCtx("acc-1"), &pb.GetSpendCapRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want Internal", err)
	}
}

// Case 7: owner happy path — Set with a valid cap persists exactly that value
// and mirrors it back alongside the live month spend.
func TestSetSpendCapValid(t *testing.T) {
	fs := &fakeSpendCap{spend: 4_000_000}
	svc := newSpendCapTestService(t, fs)

	resp, err := svc.SetSpendCap(ownerCtx("acc-1"), &pb.SetSpendCapRequest{AccountId: "acc-1", CapMicros: 20_000_000})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if fs.setCalledWith == nil || *fs.setCalledWith != 20_000_000 {
		t.Fatalf("setCalledWith = %v, want 20000000", fs.setCalledWith)
	}
	if resp.CapMicros != 20_000_000 || resp.MonthSpendMicros != 4_000_000 {
		t.Fatalf("resp = %+v, want cap=20000000 spend=4000000", resp)
	}
}

// Case 8: 0 disables the cap and is always valid, regardless of range checks.
func TestSetSpendCapZeroDisables(t *testing.T) {
	fs := &fakeSpendCap{cap: 20_000_000}
	svc := newSpendCapTestService(t, fs)

	resp, err := svc.SetSpendCap(ownerCtx("acc-1"), &pb.SetSpendCapRequest{AccountId: "acc-1", CapMicros: 0})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if fs.setCalledWith == nil || *fs.setCalledWith != 0 {
		t.Fatalf("setCalledWith = %v, want 0", fs.setCalledWith)
	}
	if resp.CapMicros != 0 {
		t.Fatalf("resp.CapMicros = %d, want 0", resp.CapMicros)
	}
}

// Case 9: range validation — 0 is the only valid value below $1; the ceiling
// is $1000. Table-driven over the exact boundary values from the spec.
func TestSetSpendCapRangeValidation(t *testing.T) {
	cases := []struct {
		name      string
		capMicros int64
		wantErr   bool
	}{
		{"just under $1 rejected", 999_999, true},
		{"exactly $1 accepted", 1_000_000, false},
		{"exactly $1000 accepted", 1_000_000_000, false},
		{"just over $1000 rejected", 1_000_000_001, true},
		{"zero (disabled) accepted", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fs := &fakeSpendCap{}
			svc := newSpendCapTestService(t, fs)
			_, err := svc.SetSpendCap(ownerCtx("acc-1"), &pb.SetSpendCapRequest{AccountId: "acc-1", CapMicros: c.capMicros})
			if c.wantErr {
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("capMicros=%d: err = %v, want InvalidArgument", c.capMicros, err)
				}
				if fs.setCalledWith != nil {
					t.Fatalf("capMicros=%d: store.SetSpendCap should not have been called", c.capMicros)
				}
			} else if err != nil {
				t.Fatalf("capMicros=%d: err = %v, want nil", c.capMicros, err)
			}
		})
	}
}

// Case 10: a non-owner member is denied Set even though the account matches.
func TestSetSpendCapRejectsNonOwner(t *testing.T) {
	fs := &fakeSpendCap{}
	svc := newSpendCapTestService(t, fs)
	svc.members = &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"u2": "member"},
	}}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1", "x-user-id", "u2"))

	_, err := svc.SetSpendCap(ctx, &pb.SetSpendCapRequest{AccountId: "acc-1", CapMicros: 20_000_000})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
	if fs.setCalledWith != nil {
		t.Fatal("store.SetSpendCap should not have been called for a non-owner")
	}
}

// Case 11: a store error on the write surfaces as Internal.
func TestSetSpendCapStoreError(t *testing.T) {
	svc := newSpendCapTestService(t, &fakeSpendCap{setErr: errors.New("db down")})

	_, err := svc.SetSpendCap(ownerCtx("acc-1"), &pb.SetSpendCapRequest{AccountId: "acc-1", CapMicros: 20_000_000})
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want Internal", err)
	}
}

// Case 12: missing account_id is InvalidArgument.
func TestSetSpendCapRequiresAccountID(t *testing.T) {
	svc := newSpendCapTestService(t, &fakeSpendCap{})

	_, err := svc.SetSpendCap(context.Background(), &pb.SetSpendCapRequest{CapMicros: 20_000_000})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}
