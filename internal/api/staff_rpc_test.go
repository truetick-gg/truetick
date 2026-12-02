package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

type adminRPC struct {
	name string
	call func(*Service, context.Context) error
}

// adminMutating: every Admin* RPC that changes state. Staff must be refused by
// all of them. Requests carry whatever minimal shape reaches the gate — the
// gate runs first, so an invalid body never matters for the refusal.
var adminMutating = []adminRPC{
	{"AdminAdjustWallet", func(s *Service, c context.Context) error {
		_, err := s.AdminAdjustWallet(c, &pb.AdminAdjustWalletRequest{AccountId: "a", AmountMicros: 1, Reason: "n"})
		return err
	}},
	{"AdminSetAccountMaxRam", func(s *Service, c context.Context) error {
		_, err := s.AdminSetAccountMaxRam(c, &pb.AdminSetAccountMaxRamRequest{AccountId: "a", MaxRamMb: 2048})
		return err
	}},
	{"AdminSetAccountMaxServers", func(s *Service, c context.Context) error {
		_, err := s.AdminSetAccountMaxServers(c, &pb.AdminSetAccountMaxServersRequest{AccountId: "a", MaxServers: 1})
		return err
	}},
	{"AdminSetAccountDiscount", func(s *Service, c context.Context) error {
		_, err := s.AdminSetAccountDiscount(c, &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: 1000})
		return err
	}},
	{"AdminSetServerDiskQuota", func(s *Service, c context.Context) error {
		_, err := s.AdminSetServerDiskQuota(c, &pb.AdminSetServerDiskQuotaRequest{ServerId: "s1"})
		return err
	}},
	{"AdminCreatePromo", func(s *Service, c context.Context) error {
		_, err := s.AdminCreatePromo(c, &pb.AdminCreatePromoRequest{Code: "X", AmountMicros: 1, MaxUses: 1})
		return err
	}},
	{"AdminDisablePromo", func(s *Service, c context.Context) error {
		_, err := s.AdminDisablePromo(c, &pb.AdminDisablePromoRequest{Code: "X"})
		return err
	}},
	{"AdminDeletePromo", func(s *Service, c context.Context) error {
		_, err := s.AdminDeletePromo(c, &pb.AdminDeletePromoRequest{Code: "X"})
		return err
	}},
	{"AdminProvisionNode", func(s *Service, c context.Context) error {
		_, err := s.AdminProvisionNode(c, &pb.AdminProvisionNodeRequest{Region: "na"})
		return err
	}},
	{"AdminSetAccountFrozen", func(s *Service, c context.Context) error {
		_, err := s.AdminSetAccountFrozen(c, &pb.AdminSetAccountFrozenRequest{AccountId: "a", Frozen: true})
		return err
	}},
	{"AdminResizeServerRam", func(s *Service, c context.Context) error {
		_, err := s.AdminResizeServerRam(c, &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 2048})
		return err
	}},
	{"AdminServerPower", func(s *Service, c context.Context) error {
		_, err := s.AdminServerPower(c, &pb.AdminServerPowerRequest{ServerId: "s1", Action: "start"})
		return err
	}},
	{"AdminSetServerPlan", func(s *Service, c context.Context) error {
		_, err := s.AdminSetServerPlan(c, &pb.AdminSetServerPlanRequest{ServerId: "s1", Plan: "flat"})
		return err
	}},
	{"AdminSetServerVersion", func(s *Service, c context.Context) error {
		_, err := s.AdminSetServerVersion(c, &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PAPER", Version: "1.21.4"})
		return err
	}},
	{"AdminReviewContribution", func(s *Service, c context.Context) error {
		_, err := s.AdminReviewContribution(c, &pb.AdminReviewContributionRequest{Id: "c1", Approve: true})
		return err
	}},
	{"MigrateServer", func(s *Service, c context.Context) error {
		_, err := s.MigrateServer(c, &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
		return err
	}},
}

// adminReadable: the Admin* RPCs staff may call. Refusal here would mean the
// role is useless; anything BUT PermissionDenied counts as "the gate let it in"
// (the handler may still fail on empty fakes — that is past the gate).
var adminReadable = []adminRPC{
	{"AdminGetStats", func(s *Service, c context.Context) error {
		_, err := s.AdminGetStats(c, &pb.AdminGetStatsRequest{})
		return err
	}},
	{"AdminListAccounts", func(s *Service, c context.Context) error {
		_, err := s.AdminListAccounts(c, &pb.AdminListAccountsRequest{})
		return err
	}},
	{"AdminListServers", func(s *Service, c context.Context) error {
		_, err := s.AdminListServers(c, &pb.AdminListServersRequest{})
		return err
	}},
	{"AdminListPromos", func(s *Service, c context.Context) error {
		_, err := s.AdminListPromos(c, &pb.AdminListPromosRequest{})
		return err
	}},
	{"AdminListNodes", func(s *Service, c context.Context) error {
		_, err := s.AdminListNodes(c, &pb.AdminListNodesRequest{})
		return err
	}},
	{"AdminFleetSpend", func(s *Service, c context.Context) error {
		_, err := s.AdminFleetSpend(c, &pb.AdminFleetSpendRequest{})
		return err
	}},
	{"AdminAnalytics", func(s *Service, c context.Context) error {
		_, err := s.AdminAnalytics(c, &pb.AdminAnalyticsRequest{})
		return err
	}},
	{"AdminAnalyticsOverview", func(s *Service, c context.Context) error {
		_, err := s.AdminAnalyticsOverview(c, &pb.AdminAnalyticsOverviewRequest{})
		return err
	}},
	{"AdminAnalyticsActivity", func(s *Service, c context.Context) error {
		_, err := s.AdminAnalyticsActivity(c, &pb.AdminAnalyticsActivityRequest{})
		return err
	}},
	{"AdminAnalyticsCohorts", func(s *Service, c context.Context) error {
		_, err := s.AdminAnalyticsCohorts(c, &pb.AdminAnalyticsCohortsRequest{})
		return err
	}},
	{"AdminGetServer", func(s *Service, c context.Context) error {
		_, err := s.AdminGetServer(c, &pb.AdminGetServerRequest{Id: "s1"})
		return err
	}},
	{"AdminServerTimeline", func(s *Service, c context.Context) error {
		_, err := s.AdminServerTimeline(c, &pb.AdminServerTimelineRequest{Id: "s1"})
		return err
	}},
	{"AdminServerMetrics", func(s *Service, c context.Context) error {
		_, err := s.AdminServerMetrics(c, &pb.AdminServerMetricsRequest{Id: "s1"})
		return err
	}},
	{"AdminGetServerLogs", func(s *Service, c context.Context) error {
		_, err := s.AdminGetServerLogs(c, &pb.AdminGetServerLogsRequest{Id: "s1"})
		return err
	}},
	{"AdminListContributions", func(s *Service, c context.Context) error {
		_, err := s.AdminListContributions(c, &pb.AdminListContributionsRequest{})
		return err
	}},
}

// staffSvc builds an admin-test service where adminAcct is an admin and
// staffAcct is staff.
const staffAcct = "acc-staff"

func staffSvc() *Service {
	return newAdminSvc(&fakeAdmin{roles: map[string]string{adminAcct: "admin", staffAcct: "staff"}})
}

// reviewerAllowed names the ONLY RPCs the reviewer role may reach. Everything
// else in adminMutating+adminReadable must refuse it — including the read-only
// ones, which is the whole point: reviewer is not a weaker staff, it is a
// different, narrower thing (ADR-0082).
var reviewerAllowed = map[string]bool{
	"AdminListContributions":  true,
	"AdminReviewContribution": true,
}

const reviewerAcct = "acc-reviewer"

func reviewerSvc() *Service {
	return newAdminSvc(&fakeAdmin{roles: map[string]string{adminAcct: "admin", reviewerAcct: "reviewer"}})
}

func TestReviewerReachesOnlyTheContributionQueue(t *testing.T) {
	svc := reviewerSvc()
	for _, rpc := range append(append([]adminRPC{}, adminMutating...), adminReadable...) {
		err := rpc.call(svc, platformCtx(reviewerAcct))
		if reviewerAllowed[rpc.name] {
			// Past the gate is enough: the handler still fails on empty fakes
			// (contributions are not wired here) and that is not a refusal.
			if status.Code(err) == codes.PermissionDenied {
				t.Errorf("%s: reviewer refused by the gate", rpc.name)
			}
			continue
		}
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s: reviewer got code %v, want PermissionDenied", rpc.name, status.Code(err))
		}
	}
}

// A typo in reviewerAllowed would silently widen nothing and quietly weaken
// the test above (an RPC that no longer matches any row stops being asserted
// as allowed). Pin the keys to real, classified RPC names.
func TestReviewerAllowedNamesRealRPCs(t *testing.T) {
	known := map[string]bool{}
	for _, r := range append(append([]adminRPC{}, adminMutating...), adminReadable...) {
		known[r.name] = true
	}
	for name := range reviewerAllowed {
		if !known[name] {
			t.Errorf("reviewerAllowed names %q, which is in neither table", name)
		}
	}
}

// Staff must NOT gain the review decision when the queue's gates move off
// requireStaff/requireAdmin: the read stays open to staff, the decision does not.
// Redundant with the matrix above by construction, and kept anyway — this is
// the one pairing a careless gate swap would break silently.
func TestStaffStillCannotReviewAfterTheGateSplit(t *testing.T) {
	svc := staffSvc()
	_, err := svc.AdminReviewContribution(platformCtx(staffAcct), &pb.AdminReviewContributionRequest{Id: "c1", Approve: true})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("staff got %v on the review decision, want PermissionDenied", status.Code(err))
	}
}

func TestStaffIsRefusedByEveryMutatingAdminRPC(t *testing.T) {
	svc := staffSvc()
	for _, rpc := range adminMutating {
		if err := rpc.call(svc, platformCtx(staffAcct)); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s: staff got code %v, want PermissionDenied", rpc.name, status.Code(err))
		}
	}
}

func TestStaffPassesTheGateOnEveryReadOnlyAdminRPC(t *testing.T) {
	svc := staffSvc()
	for _, rpc := range adminReadable {
		if err := rpc.call(svc, platformCtx(staffAcct)); status.Code(err) == codes.PermissionDenied {
			t.Errorf("%s: staff refused by the gate", rpc.name)
		}
	}
}

func TestPlainUserIsRefusedByEveryAdminRPC(t *testing.T) {
	svc := newAdminSvc(&fakeAdmin{roles: map[string]string{adminAcct: "admin", "acc-plain": "user"}})
	for _, rpc := range append(append([]adminRPC{}, adminMutating...), adminReadable...) {
		if err := rpc.call(svc, platformCtx("acc-plain")); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s: plain user got code %v, want PermissionDenied", rpc.name, status.Code(err))
		}
	}
}

// The forcing function: an Admin* RPC added later must be placed in one of the
// two tables, which is the moment somebody decides whether staff may call it.
func TestEveryAdminRPCClassifiedForStaff(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range adminMutating {
		seen[r.name] = true
	}
	for _, r := range adminReadable {
		if seen[r.name] {
			t.Errorf("%s is in both tables", r.name)
		}
		seen[r.name] = true
	}
	classify := func(name string) {
		if !strings.HasPrefix(name, "Admin") && name != "MigrateServer" {
			return
		}
		if !seen[name] {
			t.Errorf("%s is unclassified for staff — add it to adminMutating or adminReadable", name)
		}
	}
	for _, m := range pb.ControlPlane_ServiceDesc.Methods {
		classify(m.MethodName)
	}
	// Streams are a SEPARATE list in the generated ServiceDesc, so iterating
	// Methods alone would let an AdminStream* RPC skip the classification both
	// role matrices are built from — the one place that decides whether staff
	// and reviewer may call it. Nothing is missed today (StreamServerLogs is
	// the only stream and is not Admin*), which is precisely why this loop has
	// to exist before the first one that is.
	for _, s := range pb.ControlPlane_ServiceDesc.Streams {
		classify(s.StreamName)
	}
}
