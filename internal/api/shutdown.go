package api

import (
	"context"
	"log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/store"
)

// ServiceClosing closes the doors while TrueTick shuts down (founder,
// 2026-11-03: no money to renew the servers; every server stops on
// ServiceClosesOn). When true, no account, no server and no top-up can be
// created — through the panel, the API, the CLI or the MCP alike, since all of
// them land on these RPCs. Existing servers keep running and their owners keep
// the panel (backups, downloads) until the day. main sets it; the package
// default is false so the tests of the gated RPCs still exercise them.
var ServiceClosing = false

// ServiceClosesOn is the closing day as the error tells it — the same day the
// shutdown email (announce-shutdown) and the site banner name.
const ServiceClosesOn = "November 7, 2026"

// ServiceRequestsUntil is the last day a copy of a server's files can be
// asked for by email after the closing day — the shutdown email and the
// banner name it too.
const ServiceRequestsUntil = "December 7, 2026"

// closedForShutdown is the error a gated RPC returns while ServiceClosing; what
// names the closed thing ("sign-ups", "new servers", "top-ups").
func closedForShutdown(what string) error {
	return status.Errorf(codes.FailedPrecondition,
		"TrueTick is shutting down on %s, so %s are closed. Download your worlds from Backups before then. Questions: support@truetick.gg", ServiceClosesOn, what)
}

// FreePlanEnded closes the free plan (founder, 2026-11-05: TrueTick stays open
// for a month, but only on paid plans). When true, no free server can be
// created; existing free servers are removed by hand. main sets it; the
// package default is false so the free-tier tests still exercise that path.
var FreePlanEnded = false

// errFreePlanEnded is what a free-plan create gets while FreePlanEnded.
var errFreePlanEnded = status.Error(codes.FailedPrecondition,
	"The free plan has ended. Pick Metered or Flat to create a server.")

// UnpaidCreditEnded stops every source of credit that isn't a payment
// (founder, 2026-11-05: paid plans only, and existing unpaid credit is zeroed
// by hand): new accounts get no signup credit, a referred account gets no
// bonus on verify, and the Earn program takes no new submissions. main sets
// it; the package default is false so those paths' own tests still run.
var UnpaidCreditEnded = false

// signupCredit is the wallet credit a new account starts with.
func (s *Service) signupCredit() int64 {
	if UnpaidCreditEnded {
		return 0
	}
	return s.signupCreditMicros
}

// refereeBonus is what a referred account is credited on verifying its email.
func (s *Service) refereeBonus() int64 {
	if UnpaidCreditEnded {
		return 0
	}
	return s.referralRefereeBonusMicros
}

// errEarnEnded is what an Earn submission gets while UnpaidCreditEnded.
var errEarnEnded = status.Error(codes.FailedPrecondition, "The Earn program has ended.")

// SignupCompUntil comps every account created while it is in the future
// (founder, 2026-11-09: TrueTick closes on December 1 and its last weeks are
// free for everyone): a new account gets a 100 % discount (store.CompBps)
// ending at this instant, the same comp an admin sets by hand. Zero = off.
// main sets it; the package default is zero so signup tests see no discount.
var SignupCompUntil time.Time

// signupCompNote marks a comp set at signup, apart from one an admin set.
const signupCompNote = "free until shutdown (signup)"

// A signup comp is free capacity anyone can mint with a new address, so the
// account it lands on is capped (founder, 2026-11-09): one server, 8 GB.
// Accounts that existed before were comped by hand and keep their limits.
const (
	signupCompMaxServers int32 = 1
	signupCompMaxRamMB   int32 = 8192
)

// compNewAccount gives a just-created account the signup comp when it is on.
// Never fails the signup: the account exists either way, and an admin (or
// comp-all) can still set the comp by hand.
func (s *Service) compNewAccount(ctx context.Context, accountID string) {
	if SignupCompUntil.IsZero() || s.admin == nil || !SignupCompUntil.After(s.now()) {
		return
	}
	// The account row is already committed: a client hanging up right after
	// the response must not cancel the comp half-written.
	ctx = context.WithoutCancel(ctx)
	// Caps first: a comp without them would be uncapped free capacity.
	if err := s.admin.SetAccountMaxServers(ctx, accountID, signupCompMaxServers); err != nil {
		log.Printf("signup comp: account %s: max servers: %v (no comp)", accountID, err)
		return
	}
	if err := s.admin.SetAccountMaxRam(ctx, accountID, signupCompMaxRamMB); err != nil {
		log.Printf("signup comp: account %s: max ram: %v (no comp)", accountID, err)
		return
	}
	until := SignupCompUntil
	if err := s.admin.SetAccountDiscount(ctx, accountID, store.CompBps, &until, signupCompNote); err != nil {
		log.Printf("signup comp: account %s: %v", accountID, err)
	}
}
