package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/payments"
	"mchost/internal/store"
)

// Task 4b: the instrument in limited_scope_test.go (limitedKnownGaps) found six
// RPCs gated only on "the caller's x-account-id matches the request's
// account_id" — no requireMemberOf, no ownServer. ADR-0077 gave the account a
// role, "limited", that must not reach account-wide surfaces, but these six let
// it through anyway. See .superpowers/sdd/2026-09-04-per-server-members/
// task-4b-brief.md for the rank chosen for each and why.
//
// TestClosedGapsRefuseLimitedMember pins the refusal side: an unscoped limited
// member (limitedSvcUnscoped, from limited_scope_test.go — no server_members
// row at all) must be denied by every one of the six.
func TestClosedGapsRefuseLimitedMember(t *testing.T) {
	svc := limitedSvcUnscoped()
	fd := newFakeDiscord()
	svc.SetDiscord(fd)
	// Configured so the pre-fix CreateCheckoutLink case can complete a real
	// checkout instead of stopping at FailedPrecondition — sharper evidence
	// that the gap is a live exploit, not just a missing precondition.
	svc.SetCheckout(&fakeCheckoutImpl{returnLink: payments.CheckoutLink{URL: "https://checkout.paddle.com/x", TransactionID: "txn_x"}})
	ctx := userCtx("acc-1", "lim-1")

	cases := []struct {
		name     string
		wantCode codes.Code
		call     func() error
	}{
		// ownServer masks a per-server denial as NotFound (anti-IDOR), unlike the
		// other five which fail requireMemberOf's role-rank check directly. A
		// binding is seeded on srv-a first: without the ownServer gate, this
		// call actually deletes it (DeleteGuildBinding matches on account_id
		// alone) rather than merely finding no binding to delete — seeding
		// removes that ambiguity instead of leaning on callLimited's owner-probe
		// disambiguation from limited_scope_test.go.
		{"UnbindGuildServer", codes.NotFound, func() error {
			fd.bindings["srv-a"] = store.GuildBinding{ServerID: "srv-a", GuildID: "g1", AccountID: "acc-1"}
			_, err := svc.UnbindGuildServer(ctx, &pb.UnbindGuildServerRequest{AccountId: "acc-1", ServerId: "srv-a"})
			return err
		}},
		{"CreateDiscordLinkCode", codes.PermissionDenied, func() error {
			_, err := svc.CreateDiscordLinkCode(ctx, &pb.CreateDiscordLinkCodeRequest{AccountId: "acc-1"})
			return err
		}},
		{"UnlinkDiscord", codes.PermissionDenied, func() error {
			_, err := svc.UnlinkDiscord(ctx, &pb.UnlinkDiscordRequest{AccountId: "acc-1"})
			return err
		}},
		{"GetDiscordLinkStatus", codes.PermissionDenied, func() error {
			_, err := svc.GetDiscordLinkStatus(ctx, &pb.GetDiscordLinkStatusRequest{AccountId: "acc-1"})
			return err
		}},
		{"CreateCheckoutLink", codes.PermissionDenied, func() error {
			_, err := svc.CreateCheckoutLink(ctx, &pb.CreateCheckoutLinkRequest{AccountId: "acc-1", AmountUsd: 10})
			return err
		}},
		{"GetAccountSecurity", codes.PermissionDenied, func() error {
			_, err := svc.GetAccountSecurity(ctx, &pb.GetAccountSecurityRequest{AccountId: "acc-1"})
			return err
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.call()
			if status.Code(err) != c.wantCode {
				t.Fatalf("limited member: got %v, want %v", err, c.wantCode)
			}
		})
	}
}

// gapCloseSvc builds a Service on the shared limited_acl_test.go fixture
// (limitedSvc: account acc-1, owner-1 as owner, lim-1 scoped to srv-a only)
// plus a plain "member" row (mem-1, whole-account reach, no scope needed) and
// a working Discord double, so a call that clears the gate can run to
// completion instead of panicking on a nil dependency. Fresh per subtest —
// UnbindGuildServer and UnlinkDiscord mutate store state.
func gapCloseSvc(t *testing.T) (*Service, *fakeDiscord) {
	t.Helper()
	svc, _ := limitedSvc(t)
	fm := svc.members.(*fakeMembers)
	fm.roles["acc-1"]["mem-1"] = "member"
	fd := newFakeDiscord()
	svc.SetDiscord(fd)
	return svc, fd
}

// TestClosedGapsStillAllowLegitimateCallers pins the other direction: the
// gates added for the six gaps must not move for the roles that legitimately
// used these RPCs before ADR-0077. Each case is run for a plain member
// (userCtx with role "member") AND for an owner via both shapes real traffic
// uses — a ttk_ key / the Discord bot (ownerCtx, x-actor-kind: account) and a
// panel session (userCtx with role "owner") — except CreateCheckoutLink, whose
// brief-assigned rank is "owner": the panel already restricts it to owner
// (web/app/actions.ts:1265, createCheckoutAction), so only the owner shapes
// are pinned here; TestCreateCheckoutLinkNowRefusesMember below pins that a
// member is newly refused.
func TestClosedGapsStillAllowLegitimateCallers(t *testing.T) {
	t.Run("UnbindGuildServer/member", func(t *testing.T) {
		svc, fd := gapCloseSvc(t)
		fd.bindings["srv-a"] = store.GuildBinding{ServerID: "srv-a", GuildID: "g1", AccountID: "acc-1"}
		if _, err := svc.UnbindGuildServer(userCtx("acc-1", "mem-1"), &pb.UnbindGuildServerRequest{AccountId: "acc-1", ServerId: "srv-a"}); err != nil {
			t.Fatalf("member: %v", err)
		}
	})
	t.Run("UnbindGuildServer/owner-key", func(t *testing.T) {
		svc, fd := gapCloseSvc(t)
		fd.bindings["srv-a"] = store.GuildBinding{ServerID: "srv-a", GuildID: "g1", AccountID: "acc-1"}
		if _, err := svc.UnbindGuildServer(ownerCtx("acc-1"), &pb.UnbindGuildServerRequest{AccountId: "acc-1", ServerId: "srv-a"}); err != nil {
			t.Fatalf("owner key / bot: %v", err)
		}
	})
	t.Run("UnbindGuildServer/owner-session", func(t *testing.T) {
		svc, fd := gapCloseSvc(t)
		fd.bindings["srv-a"] = store.GuildBinding{ServerID: "srv-a", GuildID: "g1", AccountID: "acc-1"}
		if _, err := svc.UnbindGuildServer(userCtx("acc-1", "owner-1"), &pb.UnbindGuildServerRequest{AccountId: "acc-1", ServerId: "srv-a"}); err != nil {
			t.Fatalf("owner session: %v", err)
		}
	})

	t.Run("CreateDiscordLinkCode/member", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		if _, err := svc.CreateDiscordLinkCode(userCtx("acc-1", "mem-1"), &pb.CreateDiscordLinkCodeRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("member: %v", err)
		}
	})
	t.Run("CreateDiscordLinkCode/owner-key", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		if _, err := svc.CreateDiscordLinkCode(ownerCtx("acc-1"), &pb.CreateDiscordLinkCodeRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("owner key / bot: %v", err)
		}
	})
	t.Run("CreateDiscordLinkCode/owner-session", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		if _, err := svc.CreateDiscordLinkCode(userCtx("acc-1", "owner-1"), &pb.CreateDiscordLinkCodeRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("owner session: %v", err)
		}
	})

	t.Run("UnlinkDiscord/member", func(t *testing.T) {
		svc, fd := gapCloseSvc(t)
		fd.links["duser-1"] = "acc-1"
		if _, err := svc.UnlinkDiscord(userCtx("acc-1", "mem-1"), &pb.UnlinkDiscordRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("member: %v", err)
		}
	})
	t.Run("UnlinkDiscord/owner-key", func(t *testing.T) {
		svc, fd := gapCloseSvc(t)
		fd.links["duser-1"] = "acc-1"
		if _, err := svc.UnlinkDiscord(ownerCtx("acc-1"), &pb.UnlinkDiscordRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("owner key / bot: %v", err)
		}
	})
	t.Run("UnlinkDiscord/owner-session", func(t *testing.T) {
		svc, fd := gapCloseSvc(t)
		fd.links["duser-1"] = "acc-1"
		if _, err := svc.UnlinkDiscord(userCtx("acc-1", "owner-1"), &pb.UnlinkDiscordRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("owner session: %v", err)
		}
	})

	t.Run("GetDiscordLinkStatus/member", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		if _, err := svc.GetDiscordLinkStatus(userCtx("acc-1", "mem-1"), &pb.GetDiscordLinkStatusRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("member: %v", err)
		}
	})
	t.Run("GetDiscordLinkStatus/owner-key", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		if _, err := svc.GetDiscordLinkStatus(ownerCtx("acc-1"), &pb.GetDiscordLinkStatusRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("owner key / bot: %v", err)
		}
	})
	t.Run("GetDiscordLinkStatus/owner-session", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		if _, err := svc.GetDiscordLinkStatus(userCtx("acc-1", "owner-1"), &pb.GetDiscordLinkStatusRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("owner session: %v", err)
		}
	})

	t.Run("CreateCheckoutLink/owner-key", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		svc.SetCheckout(&fakeCheckoutImpl{returnLink: payments.CheckoutLink{URL: "https://checkout.paddle.com/x", TransactionID: "txn_x"}})
		if _, err := svc.CreateCheckoutLink(ownerCtx("acc-1"), &pb.CreateCheckoutLinkRequest{AccountId: "acc-1", AmountUsd: 10}); err != nil {
			t.Fatalf("owner key / bot: %v", err)
		}
	})
	t.Run("CreateCheckoutLink/owner-session", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		svc.SetCheckout(&fakeCheckoutImpl{returnLink: payments.CheckoutLink{URL: "https://checkout.paddle.com/x", TransactionID: "txn_x"}})
		if _, err := svc.CreateCheckoutLink(userCtx("acc-1", "owner-1"), &pb.CreateCheckoutLinkRequest{AccountId: "acc-1", AmountUsd: 10}); err != nil {
			t.Fatalf("owner session: %v", err)
		}
	})

	t.Run("GetAccountSecurity/member", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		fa := svc.auth.(*fakeAuth)
		fa.users["mem-user"] = store.User{ID: "mem-user", AccountID: "acc-1", Email: "mem@example.test", Role: "user"}
		if _, err := svc.GetAccountSecurity(userCtx("acc-1", "mem-1"), &pb.GetAccountSecurityRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("member: %v", err)
		}
	})
	t.Run("GetAccountSecurity/owner-key", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		fa := svc.auth.(*fakeAuth)
		fa.users["owner-user"] = store.User{ID: "owner-user", AccountID: "acc-1", Email: "owner@example.test", Role: "user"}
		if _, err := svc.GetAccountSecurity(ownerCtx("acc-1"), &pb.GetAccountSecurityRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("owner key / bot: %v", err)
		}
	})
	t.Run("GetAccountSecurity/owner-session", func(t *testing.T) {
		svc, _ := gapCloseSvc(t)
		fa := svc.auth.(*fakeAuth)
		fa.users["owner-user"] = store.User{ID: "owner-user", AccountID: "acc-1", Email: "owner@example.test", Role: "user"}
		if _, err := svc.GetAccountSecurity(userCtx("acc-1", "owner-1"), &pb.GetAccountSecurityRequest{AccountId: "acc-1"}); err != nil {
			t.Fatalf("owner session: %v", err)
		}
	})
}

// TestCreateCheckoutLinkNowRefusesMember is not a "still allow" case — it pins
// the one behavior change the brief's chosen rank ("owner", symmetric with
// TopUp) introduces for a role that is NOT "limited": a plain member, who
// could open a checkout against the account before this fix, can no longer
// call the RPC directly. This is not a live panel regression — the panel's
// createCheckoutAction (web/app/actions.ts:1265) already rejects a
// non-owner session before ever calling the RPC — but it is a real change to
// what the RPC itself accepts, so it gets its own test rather than being
// silently assumed.
func TestCreateCheckoutLinkNowRefusesMember(t *testing.T) {
	svc, _ := gapCloseSvc(t)
	svc.SetCheckout(&fakeCheckoutImpl{returnLink: payments.CheckoutLink{URL: "https://checkout.paddle.com/x", TransactionID: "txn_x"}})
	_, err := svc.CreateCheckoutLink(userCtx("acc-1", "mem-1"), &pb.CreateCheckoutLinkRequest{AccountId: "acc-1", AmountUsd: 10})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member: got %v, want PermissionDenied (owner-only, symmetric with TopUp)", err)
	}
}

// UnbindGuildServer is the one gap of the six that ADR-0077 closed with
// ownServer rather than a rank gate, so the case the fix exists for is not
// "a limited member with no scope at all" (TestClosedGapsRefuseLimitedMember
// above) but "a limited member holding scope on A, reaching for B". Only this
// second case distinguishes the per-server ACL from a plain role check, and
// only it exercises DeleteGuildBinding's account_id-only filter — which would
// happily delete srv-b's binding for anyone in the account.
func TestUnbindGuildServerRefusesOutOfScopeServer(t *testing.T) {
	svc, fd := gapCloseSvc(t) // limitedSvc: lim-1 is scoped to srv-a only
	fd.bindings["srv-b"] = store.GuildBinding{ServerID: "srv-b", GuildID: "g2", AccountID: "acc-1"}

	_, err := svc.UnbindGuildServer(userCtx("acc-1", "lim-1"), &pb.UnbindGuildServerRequest{AccountId: "acc-1", ServerId: "srv-b"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("limited member unbinding an out-of-scope server: %v, want NotFound", err)
	}
	// NotFound is ownServer's existence mask, not "there was no binding": the
	// binding must still be there. Without the ownServer gate this call
	// deletes it and returns OK.
	if _, ok := fd.bindings["srv-b"]; !ok {
		t.Fatal("srv-b's binding was deleted by a member with no scope on srv-b")
	}
	// The scoped server still works for the same caller — the refusal is about
	// srv-b, not about the role being unable to unbind at all.
	fd.bindings["srv-a"] = store.GuildBinding{ServerID: "srv-a", GuildID: "g1", AccountID: "acc-1"}
	if _, err := svc.UnbindGuildServer(userCtx("acc-1", "lim-1"), &pb.UnbindGuildServerRequest{AccountId: "acc-1", ServerId: "srv-a"}); err != nil {
		t.Fatalf("limited member unbinding their OWN scoped server: %v", err)
	}
}
