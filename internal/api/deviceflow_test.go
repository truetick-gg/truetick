package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// pollResult is one entry in a fakeDeviceCodes poll sequence.
type pollResult struct {
	status string
	secret string
}

// fakeDeviceCodes records ApproveDeviceCode calls for assertion in tests.
type fakeDeviceCodes struct {
	approvedUser    string
	approvedAccount string
	approvedSecret  string
	approveErr      error // if non-nil, ApproveDeviceCode returns this error
	// hasPending is what HasPendingDeviceCode reports (default true once set by
	// the harness); hasPendingErr forces an error from it when non-nil.
	hasPending    bool
	hasPendingErr error
	// pollSeq is consumed in order by PollDeviceCode; once exhausted, returns ("","",nil).
	pollSeq []pollResult
	pollIdx int
}

func (f *fakeDeviceCodes) CreateDeviceCode(_ context.Context, _, _ string, _ time.Duration) error {
	return nil
}

func (f *fakeDeviceCodes) HasPendingDeviceCode(_ context.Context, _ string) (bool, error) {
	return f.hasPending, f.hasPendingErr
}

func (f *fakeDeviceCodes) ApproveDeviceCode(_ context.Context, userCode, accountID, secret string) error {
	f.approvedUser = userCode
	f.approvedAccount = accountID
	f.approvedSecret = secret
	return f.approveErr
}

func (f *fakeDeviceCodes) PollDeviceCode(_ context.Context, _ string) (dcStatus, secret string, err error) {
	if f.pollIdx < len(f.pollSeq) {
		r := f.pollSeq[f.pollIdx]
		f.pollIdx++
		return r.status, r.secret, nil
	}
	return "", "", nil
}

// The stubs below exist only so fakeDeviceCodes keeps satisfying the DeviceCodes
// interface as it grows app-grant methods (ADR-0084); this fake is CLI-only —
// app-grant behavior is covered by fakeAppGrants in appgrants_fake_test.go.
// DeviceCodeClient must report "this is a CLI grant" (empty client_id, nil
// error), never an error: DevicePollHandler calls it first on every poll, and
// an erroring stub would 404 every existing CLI poll test above.
func (f *fakeDeviceCodes) GetAppClient(_ context.Context, _ string) (store.AppClient, error) {
	return store.AppClient{}, errors.New("fakeDeviceCodes: app path not used")
}
func (f *fakeDeviceCodes) CreateAppDeviceCode(_ context.Context, _, _, _ string, _ []string, _ time.Duration) error {
	return errors.New("fakeDeviceCodes: app path not used")
}
func (f *fakeDeviceCodes) DeviceCodeClient(_ context.Context, _ string) (string, []string, error) {
	return "", nil, nil
}
func (f *fakeDeviceCodes) GetPendingDeviceGrant(_ context.Context, _ string) (store.DeviceGrant, bool, error) {
	return store.DeviceGrant{}, false, errors.New("fakeDeviceCodes: app path not used")
}
func (f *fakeDeviceCodes) ApproveAppDeviceCode(_ context.Context, _, _ string) error {
	return errors.New("fakeDeviceCodes: app path not used")
}
func (f *fakeDeviceCodes) DenyDeviceCode(_ context.Context, _ string) error {
	return errors.New("fakeDeviceCodes: app path not used")
}
func (f *fakeDeviceCodes) ListAppTokens(_ context.Context, _ string) ([]store.AppToken, error) {
	return nil, errors.New("fakeDeviceCodes: app path not used")
}
func (f *fakeDeviceCodes) RevokeAppToken(_ context.Context, _, _ string) error {
	return errors.New("fakeDeviceCodes: app path not used")
}

// deviceFlowHarness bundles a Service with the fakes used by device-flow tests.
type deviceFlowHarness struct {
	*Service
	fakeKeys *fakeApiKeys
	fakeDC   *fakeDeviceCodes
}

// newDeviceFlowTestService builds a minimal Service for ApproveDeviceCode tests.
// The service is wired with a fakeApiKeys (returning deterministic secrets) and a
// fakeDeviceCodes. ownerCtx("acc-1") passes requireMemberOf because it declares
// x-actor-kind: account (caller acts for the whole account, caller.go). That
// shape is a test fixture only, not a real reachable caller: ApproveDeviceCode
// is keyDenied (scopes.go) precisely so a ttk_ key can never self-approve a CLI
// grant — only an owner-session panel caller can reach this RPC in production.
func newDeviceFlowTestService(t *testing.T) *deviceFlowHarness {
	t.Helper()
	svc, _ := newAlertSvc()
	fk := &fakeApiKeys{}
	svc.SetApiKeys(fk)
	fdc := &fakeDeviceCodes{hasPending: true} // default: a live pending grant exists
	svc.SetDeviceCodes(fdc)
	return &deviceFlowHarness{Service: svc, fakeKeys: fk, fakeDC: fdc}
}

// TestApproveDeviceCodeMintsAndBinds: valid approve → mint AllScopes key → bind.
func TestApproveDeviceCodeMintsAndBinds(t *testing.T) {
	h := newDeviceFlowTestService(t)
	ctx := ownerCtx("acc-1")

	_, err := h.ApproveDeviceCode(ctx, &pb.ApproveDeviceCodeRequest{AccountId: "acc-1", UserCode: "WXYZ-1234"})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}

	// mintCliKey calls apiKeys.CreateApiKey with AllScopes.
	if len(h.fakeKeys.lastScopes) != len(AllScopes) {
		t.Fatalf("mint scopes = %v, want AllScopes (%v)", h.fakeKeys.lastScopes, AllScopes)
	}
	for i, sc := range AllScopes {
		if h.fakeKeys.lastScopes[i] != sc {
			t.Fatalf("scope[%d] = %q, want %q", i, h.fakeKeys.lastScopes[i], sc)
		}
	}

	// ApproveDeviceCode on the store must receive the correct args.
	if h.fakeDC.approvedUser != "WXYZ-1234" {
		t.Fatalf("approvedUser = %q, want WXYZ-1234", h.fakeDC.approvedUser)
	}
	if h.fakeDC.approvedAccount != "acc-1" {
		t.Fatalf("approvedAccount = %q, want acc-1", h.fakeDC.approvedAccount)
	}
	// The store must receive the EXACT secret minted by apiKeys (not just non-empty),
	// proving the freshly minted ttk_ key is the one bound to the grant.
	if h.fakeDC.approvedSecret != h.fakeKeys.lastSecret {
		t.Fatalf("approvedSecret = %q, want minted secret %q", h.fakeDC.approvedSecret, h.fakeKeys.lastSecret)
	}
}

// TestApproveDeviceCodeEmptyUserCode: empty user_code → InvalidArgument, no mint.
func TestApproveDeviceCodeEmptyUserCode(t *testing.T) {
	h := newDeviceFlowTestService(t)
	ctx := ownerCtx("acc-1")

	_, err := h.ApproveDeviceCode(ctx, &pb.ApproveDeviceCodeRequest{AccountId: "acc-1", UserCode: ""})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty user_code: want InvalidArgument, got %v (err=%v)", status.Code(err), err)
	}
	if h.fakeKeys.lastScopes != nil {
		t.Fatal("CreateApiKey was called for an empty user_code — must not mint")
	}
}

// TestApproveDeviceCodeNoPendingGrant: no live pending grant → NotFound and NO mint
// (the orphan-key guard: mint must not run before the user_code is known-good).
func TestApproveDeviceCodeNoPendingGrant(t *testing.T) {
	h := newDeviceFlowTestService(t)
	h.fakeDC.hasPending = false
	ctx := ownerCtx("acc-1")

	_, err := h.ApproveDeviceCode(ctx, &pb.ApproveDeviceCodeRequest{AccountId: "acc-1", UserCode: "NOPE-0000"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("no pending grant: want NotFound, got %v (err=%v)", status.Code(err), err)
	}
	if h.fakeKeys.lastScopes != nil {
		t.Fatal("CreateApiKey was called despite no pending grant — orphan full-scope key minted")
	}
	if h.fakeDC.approvedUser != "" {
		t.Fatal("ApproveDeviceCode (bind) was called despite no pending grant")
	}
}

// TestApproveDeviceCodeNonOwner: caller with a different account_id → PermissionDenied.
func TestApproveDeviceCodeNonOwner(t *testing.T) {
	h := newDeviceFlowTestService(t)
	// ownerCtx("acc-2") sets x-account-id=acc-2 but request AccountId=acc-1 → mismatch.
	_, err := h.ApproveDeviceCode(ownerCtx("acc-2"), &pb.ApproveDeviceCodeRequest{AccountId: "acc-1", UserCode: "WXYZ-1234"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-owner: want PermissionDenied, got %v (err=%v)", status.Code(err), err)
	}
}

// TestApproveDeviceCodeNotFound: store returns ErrDeviceCodeNotFound → NotFound gRPC code.
func TestApproveDeviceCodeNotFound(t *testing.T) {
	h := newDeviceFlowTestService(t)
	h.fakeDC.approveErr = store.ErrDeviceCodeNotFound
	ctx := ownerCtx("acc-1")

	_, err := h.ApproveDeviceCode(ctx, &pb.ApproveDeviceCodeRequest{AccountId: "acc-1", UserCode: "NOPE-0000"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("unknown code: want NotFound, got %v (err=%v)", status.Code(err), err)
	}
}
