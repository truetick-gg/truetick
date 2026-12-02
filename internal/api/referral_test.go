package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeReferrals is the in-memory stand-in for the Referrals port (mirrors
// fakeBilling/fakeAuth's style — a fixed return tuple, optionally an error).
type fakeReferrals struct {
	code    string
	invited int
	earned  int64
	err     error
}

func (f *fakeReferrals) GetReferralInfo(_ context.Context, _ string) (string, int, int64, error) {
	return f.code, f.invited, f.earned, f.err
}

func newReferralTestService(t *testing.T, fr *fakeReferrals) *Service {
	t.Helper()
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetReferrals(fr)
	return svc
}

// TestGetReferralInfoReturnsCode is the brief's Step-2 assertion: a fresh
// account gets its 8-char code back with invited_count 0.
func TestGetReferralInfoReturnsCode(t *testing.T) {
	svc := newReferralTestService(t, &fakeReferrals{code: "ABCD1234", invited: 0, earned: 0})

	resp, err := svc.GetReferralInfo(ownerCtx("acc-1"), &pb.GetReferralInfoRequest{AccountId: "acc-1"})
	if err != nil || len(resp.Code) != 8 || resp.InvitedCount != 0 {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

// TestGetReferralInfoReturnsEarnedStats covers the non-zero aggregate path.
func TestGetReferralInfoReturnsEarnedStats(t *testing.T) {
	svc := newReferralTestService(t, &fakeReferrals{code: "ZYXW9876", invited: 2, earned: 6_000_000})

	resp, err := svc.GetReferralInfo(ownerCtx("acc-1"), &pb.GetReferralInfoRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if resp.Code != "ZYXW9876" || resp.InvitedCount != 2 || resp.EarnedMicros != 6_000_000 {
		t.Fatalf("resp=%+v, want code=ZYXW9876 invited=2 earned=6000000", resp)
	}
}

// TestGetReferralInfoRequiresAccountID: an empty account_id must fail fast
// with InvalidArgument, before any store lookup or caller check.
func TestGetReferralInfoRequiresAccountID(t *testing.T) {
	svc := newReferralTestService(t, &fakeReferrals{code: "ABCD1234"})

	_, err := svc.GetReferralInfo(ownerCtx("acc-1"), &pb.GetReferralInfoRequest{AccountId: ""})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument (err=%v)", status.Code(err), err)
	}
}

// TestGetReferralInfoRejectsNonOwner: a caller asserting a different account
// than the one requested must not be able to read someone else's referral
// stats — same cross-tenant guard as every other account_id-scoped GET.
func TestGetReferralInfoRejectsNonOwner(t *testing.T) {
	svc := newReferralTestService(t, &fakeReferrals{code: "ABCD1234"})

	_, err := svc.GetReferralInfo(ownerCtx("acc-B"), &pb.GetReferralInfoRequest{AccountId: "acc-A"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied (err=%v)", status.Code(err), err)
	}
}
