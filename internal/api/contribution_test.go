package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// contribTestAcc is the caller account these tests authenticate as; ownerCtx
// puts it in x-account-id so requireMemberOf resolves it to itself.
const contribTestAcc = "acc-1"

// newContribService is newTestService plus a VERIFIED email for the caller
// account. The package-wide fakeAuth reports every account unverified (its
// `verified` map is nil) and SubmitContribution refuses those outright, so a
// test that expects a submission to get past the identity gate has to say out
// loud that this account's email is verified.
func newContribService(t *testing.T) *Service {
	t.Helper()
	s := newTestService(t)
	s.auth = &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{contribTestAcc: true}}
	return s
}

// fakeContributions is the in-memory stand-in for the store port.
//
// rows are the PENDING queue (what ListPendingContributions returns);
// history holds already-reviewed rows that only the per-account listing sees.
// ListContributionsByAccount filters both by account id — an account-scoped
// port that ignored its account argument could not fail the cross-account
// tests it is supposed to prove.
type fakeContributions struct {
	rows           []store.Contribution
	history        []store.Contribution
	accMicros      int64
	progMicros     int64
	monthCount     int64
	dupURLNorm     string
	approveOK      bool
	approvedID     string
	approvedBy     string
	approvedAmt    int64
	rejectOK       bool
	rejectedID     string
	rejectedBy     string
	rejectedReason string
}

func (f *fakeContributions) CreateContribution(_ context.Context, c store.Contribution) (store.Contribution, error) {
	if c.URLNorm == f.dupURLNorm {
		return store.Contribution{}, store.ErrDuplicateContribURL
	}
	c.ID, c.Status = "ctr_test", "pending"
	f.rows = append(f.rows, c)
	return c, nil
}
func (f *fakeContributions) ListContributionsByAccount(_ context.Context, accountID string, _ int32) ([]store.Contribution, error) {
	out := []store.Contribution{}
	for _, r := range append(append([]store.Contribution{}, f.rows...), f.history...) {
		if r.AccountID == accountID {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeContributions) ListPendingContributions(context.Context, int32) ([]store.Contribution, error) {
	return f.rows, nil
}
func (f *fakeContributions) ContributionMonthTotals(context.Context, string) (int64, int64, error) {
	return f.accMicros, f.progMicros, nil
}
func (f *fakeContributions) CountContributionsThisMonth(context.Context, string) (int64, error) {
	return f.monthCount, nil
}
func (f *fakeContributions) GetContribution(_ context.Context, id string) (store.Contribution, error) {
	for _, r := range f.rows {
		if r.ID == id {
			return r, nil
		}
	}
	return store.Contribution{}, nil
}
func (f *fakeContributions) ApproveContributionAndCredit(_ context.Context, id string, micros int64, by string) (bool, error) {
	f.approvedID, f.approvedAmt, f.approvedBy = id, micros, by
	return f.approveOK, nil
}
func (f *fakeContributions) RejectContribution(_ context.Context, id, reason, by string) (bool, error) {
	f.rejectedID, f.rejectedReason, f.rejectedBy = id, reason, by
	return f.rejectOK, nil
}

func testRates() ContributionRates {
	return ContributionRates{Post: 10_000_000, Video: 30_000_000, Modpack: 50_000_000,
		AccountCap: 60_000_000, ProgramCap: 300_000_000, MonthlyLimit: 6}
}

func TestSubmitContributionRejectsUnknownKind(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	s.SetContributions(&fakeContributions{}, testRates())
	_, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
		AccountId: contribTestAcc, Kind: "review", Url: "https://a.test/x", DisclosureConfirmed: true,
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument (reviews are not in the catalog)", err)
	}
}

func TestSubmitContributionRequiresDisclosure(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	s.SetContributions(&fakeContributions{}, testRates())
	_, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
		AccountId: contribTestAcc, Kind: "video", Url: "https://a.test/x", DisclosureConfirmed: false,
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument when disclosure is not confirmed", err)
	}
}

func TestSubmitContributionRejectsDuplicateURL(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	s.SetContributions(&fakeContributions{dupURLNorm: "a.test/x"}, testRates())
	_, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
		AccountId: contribTestAcc, Kind: "video", Url: "https://WWW.a.test/x?utm_source=y", DisclosureConfirmed: true,
	})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("err = %v, want AlreadyExists (normalized url collides)", err)
	}
}

func TestSubmitContributionEnforcesAccountCap(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	// $40 already committed + a $30 video would exceed the $60 account cap.
	s.SetContributions(&fakeContributions{accMicros: 40_000_000}, testRates())
	_, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
		AccountId: contribTestAcc, Kind: "video", Url: "https://a.test/x", DisclosureConfirmed: true,
	})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("err = %v, want ResourceExhausted", err)
	}
}

func TestSubmitContributionEnforcesProgramCap(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	s.SetContributions(&fakeContributions{progMicros: 290_000_000}, testRates())
	_, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
		AccountId: contribTestAcc, Kind: "video", Url: "https://a.test/x", DisclosureConfirmed: true,
	})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("err = %v, want ResourceExhausted (program paused)", err)
	}
}

func TestSubmitContributionEnforcesMonthlyLimit(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	s.SetContributions(&fakeContributions{monthCount: 6}, testRates())
	_, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
		AccountId: contribTestAcc, Kind: "post", Url: "https://a.test/x", DisclosureConfirmed: true,
	})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("err = %v, want ResourceExhausted (monthly limit)", err)
	}
}

func TestSubmitContributionStoresTariffAndNormalizedURL(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	f := &fakeContributions{}
	s.SetContributions(f, testRates())
	got, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
		AccountId: contribTestAcc, Kind: "video", Url: "https://WWW.YouTu.be/AbC?utm_source=x", DisclosureConfirmed: true,
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if got.RewardMicros != 30_000_000 {
		t.Fatalf("reward = %d, want the video tariff", got.RewardMicros)
	}
	if len(f.rows) != 1 || f.rows[0].URLNorm != "youtu.be/AbC" {
		t.Fatalf("stored url_norm = %+v", f.rows)
	}
}

// Hard rule 7: every one of these three RPCs is an id-operation, so a caller
// must not reach another account's data. ownerCtx alone cannot prove this —
// ownership_test.go documents that a test authenticating as the account it
// queries returns at the actor-kind branch before any membership lookup — so
// the assertion here is CROSS-account.
func TestContributionRPCsRefuseAnotherAccount(t *testing.T) {
	s := newContribService(t)
	s.SetContributions(&fakeContributions{}, testRates())
	ctx := ownerCtx("acc-other")

	if _, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
		AccountId: contribTestAcc, Kind: "video", Url: "https://a.test/x", DisclosureConfirmed: true,
	}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("SubmitContribution err = %v, want PermissionDenied", err)
	}
	if _, err := s.ListContributions(ctx, &pb.ListContributionsRequest{AccountId: contribTestAcc}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("ListContributions err = %v, want PermissionDenied", err)
	}
	if _, err := s.GetEarnStatus(ctx, &pb.GetEarnStatusRequest{AccountId: contribTestAcc}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("GetEarnStatus err = %v, want PermissionDenied", err)
	}
}

func TestListContributionsReturnsOwnRows(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	s.SetContributions(&fakeContributions{rows: []store.Contribution{
		{ID: "ctr_a", AccountID: contribTestAcc, Kind: "post", Status: "pending", RewardMicros: 10_000_000},
		{ID: "ctr_b", AccountID: contribTestAcc, Kind: "video", Status: "rejected", RejectReason: "no disclosure", RewardMicros: 0},
	}}, testRates())

	got, err := s.ListContributions(ctx, &pb.ListContributionsRequest{AccountId: contribTestAcc})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got.Contributions) != 2 {
		t.Fatalf("got %d rows, want 2", len(got.Contributions))
	}
	if got.Contributions[1].RejectReason != "no disclosure" {
		t.Fatalf("reject reason not surfaced: %+v", got.Contributions[1])
	}
}

// The status RPC and the enforcement RPC must never disagree about one config
// value: -1 means "no monthly limit" in both, and clamping it to 0 here would tell
// the user they may submit nothing while SubmitContribution accepts them.
func TestGetEarnStatusPassesUnlimitedMonthlyThrough(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	rates := testRates()
	rates.MonthlyLimit = -1
	s.SetContributions(&fakeContributions{monthCount: 99}, rates)

	got, err := s.GetEarnStatus(ctx, &pb.GetEarnStatusRequest{AccountId: contribTestAcc})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if got.MonthlySubmissionsLeft != -1 {
		t.Fatalf("MonthlySubmissionsLeft = %d, want -1 (unlimited)", got.MonthlySubmissionsLeft)
	}
}

// "Paused" must mean "nothing can be accepted", not "the cap is exactly full".
func TestGetEarnStatusPausedOnlyWhenNothingFits(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)

	// $290 of a $300 program cap committed: a $10 post still fits, so the
	// program is NOT paused even though a $30 video would be refused.
	s.SetContributions(&fakeContributions{progMicros: 290_000_000}, testRates())
	got, err := s.GetEarnStatus(ctx, &pb.GetEarnStatusRequest{AccountId: contribTestAcc})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if got.ProgramPaused {
		t.Fatal("program reported paused while the cheapest kind still fits")
	}

	// $295 committed: nothing in the catalog fits any more.
	s.SetContributions(&fakeContributions{progMicros: 295_000_000}, testRates())
	got, err = s.GetEarnStatus(ctx, &pb.GetEarnStatusRequest{AccountId: contribTestAcc})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !got.ProgramPaused {
		t.Fatal("program reported open while nothing in the catalog fits")
	}

	// A -1 program cap is the manual pause lever.
	rates := testRates()
	rates.ProgramCap = -1
	s.SetContributions(&fakeContributions{}, rates)
	got, err = s.GetEarnStatus(ctx, &pb.GetEarnStatusRequest{AccountId: contribTestAcc})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !got.ProgramPaused {
		t.Fatal("program cap -1 did not report paused")
	}
}

func TestAdminReviewRefusesCallerWithNoPlatformRole(t *testing.T) {
	s := newContribService(t)
	ctx := platformCtx(contribTestAcc) // caller has no admin role
	s.SetContributions(&fakeContributions{}, testRates())
	_, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{Id: "ctr_test", Approve: true})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
}

func TestAdminApproveUsesAuthenticatedIdentityNotRequestEmail(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx() // newTestService wires fakeAdmin{adminAcct: "admin"}
	// The acting user's own users row. Without it the audit value falls back to
	// the user id, which would satisfy a not-equal check while proving nothing
	// about WHOSE identity was resolved — this test got the ACCOUNT id for
	// exactly that reason until the identity lookup moved to the acting user.
	seedCallerEmail(t, s, adminAcct, "admin@truetick.gg")
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s.SetContributions(f, testRates())
	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true, AdminEmail: "someone-else@evil.test",
	}); err != nil {
		t.Fatalf("review: %v", err)
	}
	// Assert the exact value, not merely "not the evil string": writing any
	// constant would satisfy a not-equal check while still losing the audit.
	if f.approvedBy != "admin@truetick.gg" {
		t.Fatalf("audited reviewer = %q, want the authenticated caller's email %q", f.approvedBy, "admin@truetick.gg")
	}
}

func TestAdminListContributionsReadsProgramUsageOnAnEmptyQueue(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	// Empty queue, month already spent. Reporting 0 used here is what invites an
	// approval the cap forbids, so the read must not be tied to having rows.
	s.SetContributions(&fakeContributions{progMicros: 300_000_000}, testRates())

	got, err := s.AdminListContributions(ctx, &pb.AdminListContributionsRequest{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got.Contributions) != 0 {
		t.Fatalf("expected an empty queue, got %d rows", len(got.Contributions))
	}
	if got.ProgramUsedMicros != 300_000_000 {
		t.Fatalf("ProgramUsedMicros = %d, want 300000000 even with no rows", got.ProgramUsedMicros)
	}
}

func TestAdminRejectStoresSanitizedReasonAndReviewer(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	seedCallerEmail(t, s, adminAcct, "admin@truetick.gg")
	f := &fakeContributions{rejectOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "post", Status: "pending", RewardMicros: 10_000_000},
	}}
	s.SetContributions(f, testRates())

	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: false, Reason: "no disclosure\nApproved-By: nobody",
	}); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if f.rejectedID != "ctr_test" || f.rejectedBy != "admin@truetick.gg" {
		t.Fatalf("reject recorded id=%q by=%q", f.rejectedID, f.rejectedBy)
	}
	if strings.ContainsAny(f.rejectedReason, "\n") {
		t.Fatalf("reason reached storage with line breaks: %q", f.rejectedReason)
	}
	if f.approvedID != "" {
		t.Fatal("reject path credited something")
	}
}

func TestAdminReviewRefusesARowThatIsNotPending(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	// approveOK/rejectOK default to false: the store reports "not pending".
	f := &fakeContributions{rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "post", Status: "approved", RewardMicros: 10_000_000},
	}}
	s.SetContributions(f, testRates())

	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true,
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("approve err = %v, want FailedPrecondition", err)
	}
	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: false, Reason: "already handled",
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("reject err = %v, want FailedPrecondition", err)
	}
}

// The cap reserved the row's own reward_micros at submission time. A tariff
// raised afterwards must not be able to pay more than was reserved.
func TestAdminApproveIsBoundedByTheReservedAmountNotTheLiveTariff(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "post", Status: "pending", RewardMicros: 10_000_000},
	}}
	rates := testRates()
	rates.Post = 25_000_000 // rate raised after the submission was accepted
	s.SetContributions(f, rates)

	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true, RewardMicros: 25_000_000,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument (above the reserved $10)", err)
	}
	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true,
	}); err != nil {
		t.Fatalf("default approve: %v", err)
	}
	if f.approvedAmt != 10_000_000 {
		t.Fatalf("credited %d, want the reserved 10000000", f.approvedAmt)
	}
}

// A kind switched off after acceptance must not strand an accepted promise.
func TestAdminApprovePaysAKindThatWasSwitchedOffAfterSubmission(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "post", Status: "pending", RewardMicros: 10_000_000},
	}}
	rates := testRates()
	rates.Post = -1 // kind disabled after the row was accepted
	s.SetContributions(f, rates)

	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true,
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if f.approvedAmt != 10_000_000 {
		t.Fatalf("credited %d, want the reserved 10000000", f.approvedAmt)
	}
}

// Named for what it checks: the bound is the amount the ROW reserved, and the
// tariff here merely happens to equal it. (It was called
// TestAdminApproveCannotExceedTariff, which described a rule the code stopped
// enforcing — a test name is documentation too.)
func TestAdminApproveCannotExceedTheReservedAmount(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "post", Status: "pending", RewardMicros: 10_000_000},
	}}
	s.SetContributions(f, testRates())
	_, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true, RewardMicros: 25_000_000,
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument (above the reserved $10)", err)
	}
}

func TestAdminApproveAllowsLoweringTheReward(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "post", Status: "pending", RewardMicros: 10_000_000},
	}}
	s.SetContributions(f, testRates())
	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true, RewardMicros: 4_000_000,
	}); err != nil {
		t.Fatalf("review: %v", err)
	}
	if f.approvedAmt != 4_000_000 {
		t.Fatalf("credited %d, want the lowered 4000000", f.approvedAmt)
	}
}

func TestAdminRejectRequiresReason(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	f := &fakeContributions{rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "post", Status: "pending", RewardMicros: 10_000_000},
	}}
	s.SetContributions(f, testRates())
	_, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{Id: "ctr_test", Approve: false})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument (reject without a reason)", err)
	}
}

// Contract tests: producer (contribution_admin.go) → consumer (notify.go)

// fakeAdminOpsStoreForContrib records InsertNotification calls for testing
// the producer-consumer contract: payload keys must match exactly between
// notifyContributionDecision and sendEligibleEmail.
type fakeAdminOpsStoreForContrib struct {
	notifications []store.Notification
}

func (f *fakeAdminOpsStoreForContrib) AccountFrozen(context.Context, string) (bool, string, error) {
	return false, "", nil
}
func (f *fakeAdminOpsStoreForContrib) SetAccountFrozen(context.Context, string, string, bool) error {
	return nil
}
func (f *fakeAdminOpsStoreForContrib) InsertNotification(_ context.Context, n store.Notification) error {
	f.notifications = append(f.notifications, n)
	return nil
}

// TestAdminApproveNotifiesWithCorrectPayload verifies the producer posts the
// right Notification when approving, and that the payload carries the exact
// keys the consumer (dispatcher) expects: "kind", "approved"="true", and
// "rewardMicros".
func TestAdminApproveNotifiesWithCorrectPayload(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_1", AccountID: contribTestAcc, Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s.SetContributions(f, testRates())
	ao := &fakeAdminOpsStoreForContrib{}
	s.SetAdminOpsStore(ao)

	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_1", Approve: true,
	}); err != nil {
		t.Fatalf("AdminReviewContribution: %v", err)
	}

	if len(ao.notifications) != 1 {
		t.Fatalf("notifications = %d, want 1: %+v", len(ao.notifications), ao.notifications)
	}
	n := ao.notifications[0]
	if n.Kind != "contribution_decision" || n.AccountID != contribTestAcc {
		t.Errorf("notification kind=%q account=%q, want contribution_decision / %s", n.Kind, n.AccountID, contribTestAcc)
	}
	if n.Payload["approved"] != "true" {
		t.Errorf("payload approved=%q, want true", n.Payload["approved"])
	}
	if n.Payload["kind"] != "video" {
		t.Errorf("payload kind=%q, want video", n.Payload["kind"])
	}
	if n.Payload["rewardMicros"] != "30000000" {
		t.Errorf("payload rewardMicros=%q, want 30000000", n.Payload["rewardMicros"])
	}
	if n.Payload["reason"] != "" {
		t.Errorf("payload reason=%q, want empty (approval)", n.Payload["reason"])
	}
	if !strings.Contains(n.DedupKey, "ctr_1") {
		t.Errorf("DedupKey=%q, want it to contain the contribution id ctr_1", n.DedupKey)
	}
}

// TestAdminRejectNotifiesWithCorrectPayload verifies the producer posts the
// right Notification when rejecting, and that the payload carries the exact
// keys the consumer expects: "kind", "approved"="false", and "reason".
// rewardMicros MUST NOT be present on rejection (no money moved).
func TestAdminRejectNotifiesWithCorrectPayload(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	f := &fakeContributions{rejectOK: true, rows: []store.Contribution{
		{ID: "ctr_2", AccountID: contribTestAcc, Kind: "post", Status: "pending", RewardMicros: 10_000_000},
	}}
	s.SetContributions(f, testRates())
	ao := &fakeAdminOpsStoreForContrib{}
	s.SetAdminOpsStore(ao)

	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_2", Approve: false, Reason: "no disclosure",
	}); err != nil {
		t.Fatalf("AdminReviewContribution: %v", err)
	}

	if len(ao.notifications) != 1 {
		t.Fatalf("notifications = %d, want 1: %+v", len(ao.notifications), ao.notifications)
	}
	n := ao.notifications[0]
	if n.Kind != "contribution_decision" || n.AccountID != contribTestAcc {
		t.Errorf("notification kind=%q account=%q, want contribution_decision / %s", n.Kind, n.AccountID, contribTestAcc)
	}
	if n.Payload["approved"] != "false" {
		t.Errorf("payload approved=%q, want false", n.Payload["approved"])
	}
	if n.Payload["kind"] != "post" {
		t.Errorf("payload kind=%q, want post", n.Payload["kind"])
	}
	if n.Payload["reason"] != "no disclosure" {
		t.Errorf("payload reason=%q, want 'no disclosure'", n.Payload["reason"])
	}
	if n.Payload["rewardMicros"] != "" {
		t.Errorf("payload rewardMicros=%q, want empty (rejection has no reward)", n.Payload["rewardMicros"])
	}
	if !strings.Contains(n.DedupKey, "ctr_2") {
		t.Errorf("DedupKey=%q, want it to contain the contribution id ctr_2", n.DedupKey)
	}
}

// Spec §5 and §6 both name an unverified email as a refusal reason, and §5
// puts the refusal BEFORE the row exists — an accepted row is a promise to
// pay, so the identity check has to guard the door, not the payout. The gate
// is unconditional, NOT tied to emailVerifyRequired: that flag governs whether
// a PAYING customer may start a server (ADR-0020 layer 2) and ships false in
// every checked-in config, so hanging a money-out gate on it would ship a gate
// that is off exactly where it matters.
func TestSubmitContributionRequiresAVerifiedEmail(t *testing.T) {
	s := newTestService(t) // the package fakeAuth reports every account unverified
	ctx := ownerCtx(contribTestAcc)
	f := &fakeContributions{}
	s.SetContributions(f, testRates())

	_, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
		AccountId: contribTestAcc, Kind: "video", Url: "https://a.test/x", DisclosureConfirmed: true,
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("err = %v, want FailedPrecondition (email not verified)", err)
	}
	if len(f.rows) != 0 {
		t.Fatalf("a row was created for an unverified account: %+v", f.rows)
	}
}

// -1 on the ACCOUNT cap means "refuse everything" — the manual kill switch —
// while -1 on the daily limit means "no limit". One struct, one sentinel, two
// opposite meanings, and a reviewer already read this pair backwards once.
// Without this pin, someone "fixing" the direction would flip a money gate
// from refusing everyone to admitting everyone and nothing would go red.
func TestSubmitContributionAccountCapMinusOneRefusesEveryKind(t *testing.T) {
	s := newContribService(t)
	ctx := ownerCtx(contribTestAcc)
	rates := testRates()
	rates.AccountCap = -1
	for _, kind := range []string{"post", "video", "modpack"} {
		f := &fakeContributions{}
		s.SetContributions(f, rates)
		_, err := s.SubmitContribution(ctx, &pb.SubmitContributionRequest{
			AccountId: contribTestAcc, Kind: kind, Url: "https://a.test/" + kind, DisclosureConfirmed: true,
		})
		if status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("kind %q: err = %v, want ResourceExhausted (account cap -1 refuses everything)", kind, err)
		}
		if len(f.rows) != 0 {
			t.Fatalf("kind %q: a row was created under a -1 account cap: %+v", kind, f.rows)
		}
	}
}

// A tariff LOWERED after acceptance must not shrink an accepted promise. The
// author was shown "Quoted at $30", did the work on those terms, and the cap
// reserved $30 against both ceilings. The only bound is the row's own reserved
// reward — the same rule that already lets a kind switched off to -1 still be
// paid in full.
func TestAdminApprovePaysTheReservedAmountAfterATariffCut(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	rates := testRates()
	rates.Video = 5_000_000 // tariff cut after the row was accepted

	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s.SetContributions(f, rates)
	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true, RewardMicros: 30_000_000,
	}); err != nil {
		t.Fatalf("explicit approve at the reserved amount: %v", err)
	}
	if f.approvedAmt != 30_000_000 {
		t.Fatalf("credited %d, want the reserved 30000000", f.approvedAmt)
	}

	// The 0 sentinel ("use the reserved amount") must reach the same figure.
	f2 := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: contribTestAcc, Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s.SetContributions(f2, rates)
	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true,
	}); err != nil {
		t.Fatalf("default approve: %v", err)
	}
	if f2.approvedAmt != 30_000_000 {
		t.Fatalf("default approve credited %d, want the reserved 30000000", f2.approvedAmt)
	}
}

// Spec §10: the dedup index is defeated by any unrecognized query parameter
// (?v=abc&foo=1 is a different url_norm for the same video), and the named
// compensating control for that hole is the human reviewer. A reviewer looking
// at a bare account id is looking at nothing, so the queue has to carry the
// account's earlier submissions — and only that account's.
func TestAdminListContributionsCarriesTheAccountsHistory(t *testing.T) {
	s := newContribService(t)
	ctx := adminCtx()
	f := &fakeContributions{
		rows: []store.Contribution{
			{ID: "ctr_new", AccountID: contribTestAcc, Kind: "video", Status: "pending", RewardMicros: 30_000_000},
		},
		history: []store.Contribution{
			{ID: "ctr_old", AccountID: contribTestAcc, Kind: "video", Status: "approved", RewardMicros: 30_000_000},
			{ID: "ctr_stranger", AccountID: "acc-2", Kind: "post", Status: "rejected"},
		},
	}
	s.SetContributions(f, testRates())

	got, err := s.AdminListContributions(ctx, &pb.AdminListContributionsRequest{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	seen := map[string]string{}
	for _, h := range got.AccountHistory {
		seen[h.Id] = h.AccountId
	}
	if _, ok := seen["ctr_old"]; !ok {
		t.Fatalf("history is missing the account's earlier submission: %+v", got.AccountHistory)
	}
	if seen["ctr_old"] != contribTestAcc {
		t.Fatalf("history row ctr_old carries account %q, want %q — the panel groups by it", seen["ctr_old"], contribTestAcc)
	}
	if _, ok := seen["ctr_stranger"]; ok {
		t.Fatalf("history leaked a row from an account that is not in the queue: %+v", got.AccountHistory)
	}
}

// reviewerContribSvc builds a contributions service where u-rev is a platform
// reviewer, and ownAcc is an account they are a member of.
func reviewerContribSvc(t *testing.T, fm *fakeMembers) *Service {
	t.Helper()
	s := newContribService(t)
	s.members = fm
	return s
}

const (
	revUser = "u-rev"
	revAcc  = "acc-rev"
	ownAcc  = "acc-rev-owned"
)

func reviewerMembers() *fakeMembers {
	return &fakeMembers{
		userSecurityData: map[string]fakeUserSecurity{revUser: {role: "reviewer"}},
		roles:            map[string]map[string]string{ownAcc: {revUser: "owner"}},
	}
}

func TestReviewerCannotReviewTheirOwnAccountsSubmission(t *testing.T) {
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: ownAcc, Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s := reviewerContribSvc(t, reviewerMembers())
	s.SetContributions(f, testRates())

	_, err := s.AdminReviewContribution(userCtx(revAcc, revUser), &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
	// The money must not have moved, and the row must still be reviewable by
	// somebody allowed to: a refusal that already credited is not a refusal.
	if f.approvedID != "" {
		t.Fatalf("approve reached the store: %q", f.approvedID)
	}
}

// A self-REJECT is the same conflict of interest as a self-approve: a
// reviewer could otherwise bury a competitor's own submission. refuseSelfReview
// runs before the approve/reject split, but nothing proved that ordering
// until this test — every other test here only exercises the approve half,
// so a refactor that moved the check inside the approve branch would leave
// them all green while this one goes red.
func TestReviewerCannotRejectTheirOwnAccountsSubmission(t *testing.T) {
	f := &fakeContributions{rejectOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: ownAcc, Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s := reviewerContribSvc(t, reviewerMembers())
	s.SetContributions(f, testRates())

	_, err := s.AdminReviewContribution(userCtx(revAcc, revUser), &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: false, Reason: "not up to standard",
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
	// The rejection must never have reached the store either: a reviewer
	// burying their own account's submission is exactly as much a conflict of
	// interest as crediting it.
	if f.rejectedID != "" {
		t.Fatalf("reject reached the store: %q", f.rejectedID)
	}
}

func TestReviewerReviewsAStrangersSubmission(t *testing.T) {
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: "acc-someone-else", Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s := reviewerContribSvc(t, reviewerMembers())
	s.SetContributions(f, testRates())

	if _, err := s.AdminReviewContribution(userCtx(revAcc, revUser), &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true,
	}); err != nil {
		t.Fatalf("review: %v", err)
	}
	if f.approvedID != "ctr_test" || f.approvedAmt != 30_000_000 {
		t.Fatalf("approve = (%q, %d), want (ctr_test, 30000000)", f.approvedID, f.approvedAmt)
	}
}

// The admin is not subject to the check: the founder may decide on any row,
// including one from an account they belong to.
func TestAdminMayReviewTheirOwnAccountsSubmission(t *testing.T) {
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: adminAcct, Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s := newContribService(t)
	s.SetContributions(f, testRates())

	if _, err := s.AdminReviewContribution(adminCtx(), &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true,
	}); err != nil {
		t.Fatalf("admin review: %v", err)
	}
	if f.approvedID != "ctr_test" {
		t.Fatal("admin approve did not reach the store")
	}
}

// A membership lookup that FAILS is a refusal. Fail-open here would mean a
// database blip hands a reviewer their own submissions.
func TestSelfReviewCheckFailsClosedOnStoreError(t *testing.T) {
	fm := reviewerMembers()
	fm.membershipErr = errors.New("boom")
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_test", AccountID: "acc-someone-else", Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s := reviewerContribSvc(t, fm)
	s.SetContributions(f, testRates())

	_, err := s.AdminReviewContribution(userCtx(revAcc, revUser), &pb.AdminReviewContributionRequest{
		Id: "ctr_test", Approve: true,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied on a failed membership lookup", err)
	}
	if f.approvedID != "" {
		t.Fatalf("approve reached the store despite the lookup failure: %q", f.approvedID)
	}
}

// seedCallerEmail gives the ACTING USER of acc a users row in the Members fake,
// so the audit column resolves to a human email the way production does. The
// platform fakes seed roles per ACCOUNT (membersMirroringRoles); the email
// lookup is per USER, and that distinction is the whole of the bug below.
func seedCallerEmail(t *testing.T, s *Service, acc, email string) {
	t.Helper()
	fm, ok := s.members.(*fakeMembers)
	if !ok {
		t.Fatalf("seedCallerEmail: s.members is %T, not *fakeMembers", s.members)
	}
	if fm.users == nil {
		fm.users = map[string]store.User{}
	}
	uid := adminUserOf(acc)
	fm.users[uid] = store.User{ID: uid, Email: email}
}

// The audit identity is the ACTING USER, never the owner of whatever account
// the caller is currently switched into.
//
// A reviewer is by construction an ordinary customer who may hold memberships
// in other accounts, and the panel's account switcher (switchAccountAction,
// web/app/actions.ts) re-mints the cookie with a different accountId and the
// SAME platform role. Resolving reviewed_by from x-account-id therefore stamped
// the owner of that account — an innocent customer who did nothing — on an
// irreversible money move, and reviewed_by is the only audit trail there is.
func TestReviewAuditStampsTheActingUserNotTheActiveAccountsOwner(t *testing.T) {
	const revEmail = "moderator@outside.test"
	// revUser is a plain MEMBER of ownAcc; u-innocent OWNS it. Both facts are
	// load-bearing: the switcher lets the reviewer act with ownAcc in
	// x-account-id, and GetUserByAccount(ownAcc) answers with the owner.
	fm := &fakeMembers{
		userSecurityData: map[string]fakeUserSecurity{revUser: {role: "reviewer"}},
		roles:            map[string]map[string]string{ownAcc: {revUser: "member", "u-innocent": "owner"}},
		users:            map[string]store.User{revUser: {ID: revUser, Email: revEmail}},
	}
	f := &fakeContributions{approveOK: true, rejectOK: true, rows: []store.Contribution{
		{ID: "ctr_yes", AccountID: "acc-stranger", Kind: "video", Status: "pending", RewardMicros: 30_000_000},
		{ID: "ctr_no", AccountID: "acc-stranger", Kind: "post", Status: "pending", RewardMicros: 10_000_000},
	}}
	s := reviewerContribSvc(t, fm)
	s.auth = &fakeAuth{users: map[string]store.User{
		"owner@innocent.test": {ID: "u-innocent", Email: "owner@innocent.test", AccountID: ownAcc},
	}}
	s.SetContributions(f, testRates())

	// The row belongs to a THIRD account, so refuseSelfReview passes — this is
	// a legitimate decision, audited to the wrong human.
	ctx := userCtx(ownAcc, revUser)
	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_yes", Approve: true,
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if f.approvedBy != revEmail {
		t.Errorf("approve audited %q, want the acting reviewer %q", f.approvedBy, revEmail)
	}
	if _, err := s.AdminReviewContribution(ctx, &pb.AdminReviewContributionRequest{
		Id: "ctr_no", Approve: false, Reason: "off topic",
	}); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if f.rejectedBy != revEmail {
		t.Errorf("reject audited %q, want the acting reviewer %q", f.rejectedBy, revEmail)
	}
}

// The fallback when no email resolves must be the acting USER id — an account
// id in this column would name the wrong entity even when it names nobody.
func TestReviewAuditFallsBackToTheActingUserID(t *testing.T) {
	fm := reviewerMembers() // no users map: GetUserByID answers with a zero User
	f := &fakeContributions{approveOK: true, rows: []store.Contribution{
		{ID: "ctr_yes", AccountID: "acc-stranger", Kind: "video", Status: "pending", RewardMicros: 30_000_000},
	}}
	s := reviewerContribSvc(t, fm)
	s.SetContributions(f, testRates())

	if _, err := s.AdminReviewContribution(userCtx(revAcc, revUser), &pb.AdminReviewContributionRequest{
		Id: "ctr_yes", Approve: true,
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if f.approvedBy != revUser {
		t.Fatalf("audited %q, want the acting user id %q", f.approvedBy, revUser)
	}
}
