package api

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/jackc/pgx/v5"

	"mchost/internal/email"
	"mchost/internal/store"
)

// paidReapWarnAfter is how long a HIBERNATED paid (metered or flat) server
// may sit unstarted before its owner gets the one warning email.
const paidReapWarnAfter = 53 * 24 * time.Hour

// paidReapAfter is how long unstarted before it is backed up and removed — and
// never sooner than paidReapAfter - paidReapWarnAfter (7 days) after that
// email (reapPolicy.reapDue). The founder's rule of 2026-10-30: "больше 60 —
// удаляем", whatever the balance: a sleeping server is not charged
// (billing.FlatBiller and the meter charge running servers only), and the
// wallet is not touched.
const paidReapAfter = 60 * 24 * time.Hour

// paidReapFrom is the day Terms §5 starts allowing it: announced by email
// and on /terms at least 14 days ahead (Terms §8; announce-terms checks the
// margin, web/components/marketing/TermsChangeNotice.tsx names the same
// day). Before it the paid sweep does nothing at all — no warning either,
// since the warning already says the server will be removed.
var paidReapFrom = PaidReapFrom

// PaidReapFrom is paidReapFrom, for announce-terms: it refuses to announce
// any other day.
var PaidReapFrom = time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)

// paidReapPolicy is the paid plans' idle rule. Unlike the free tier's, nothing
// waits on the slot, so there is no afterReap; and a platform admin's servers
// (the founder's own test and demo servers, ADR-0105's TickWait reference
// servers) are left out — the founder removes those himself.
var paidReapPolicy = reapPolicy{
	warnAfter:       paidReapWarnAfter,
	after:           paidReapAfter,
	idleSince:       paidIdleSince,
	warnsPerPass:    paidReapWarnsPerPass,
	covers:          func(srv store.Server) bool { return srv.Plan != "free" },
	exempt:          paidReapExempt,
	warnContent:     email.IdleReapWarnContent,
	sweepLog:        "ReapIdlePaidServers",
	warnLog:         "warnPaidServerReap",
	noun:            "paid server",
	reaper:          "idle-server reaper",
	unwarnedSubject: "Paid servers the reaper cannot warn are not being removed",
	unwarnedPage:    "so until one can be sent they stay, asleep, on their nodes' disks",
}

// paidReapWarnsPerPass caps the warnings one daily pass sends: the first pass
// after paidReapFrom finds every server already 53+ days asleep at once, and
// the mail plan's daily limit is shared with sign-up and password mail.
const paidReapWarnsPerPass = 20

// paidIdleSince is when a paid server's idle stretch began: the latest of
// its last start that came up (last_active_at), its last stop
// (last_stopped_at — so months of running end one day idle, not months), and
// the last Start anyone with access asked for, whether it came up or was
// refused (start_requested_at: an owner, or support on their behalf, who
// asked for it hasn't abandoned it). created_at for a server that never ran.
func paidIdleSince(srv store.Server) time.Time {
	t := effectiveLastActive(srv)
	for _, at := range []*time.Time{srv.LastStoppedAt, srv.StartRequestedAt} {
		if at != nil && at.After(t) {
			t = *at
		}
	}
	return t
}

// paidReapExempt keeps out of the paid sweep what it must not remove, asked
// at the list read, before the warning and under the lock. Anything it cannot
// answer counts as exempt: the reaper skips what it cannot vouch for.
//   - a platform admin's servers: the founder removes those himself;
//   - an owner with an unverified email: no notice, no reliable warning;
//   - a frozen account's: it is under review, and can't start them anyway;
//   - a server with a managed database: the final backup holds the files,
//     not the database, so removing it would lose what the backup can't bring
//     back.
func paidReapExempt(ctx context.Context, s *Service, srv store.Server) bool {
	u, err := s.auth.GetUserByAccount(ctx, srv.AccountID)
	if err != nil {
		log.Printf("ReapIdlePaidServers: %q: resolve owner of account %q: %v (skipped)", srv.ID, srv.AccountID, err)
		return true
	}
	if u.Role == "admin" {
		return true
	}
	// An owner whose address was never verified gets neither the Terms
	// notice (announce-terms reaches verified owners only) nor a warning we
	// can trust to arrive.
	if !u.EmailVerified {
		return true
	}
	if s.adminOps != nil {
		frozen, _, ferr := s.adminOps.AccountFrozen(ctx, srv.AccountID)
		if ferr != nil {
			log.Printf("ReapIdlePaidServers: %q: frozen check: %v (skipped)", srv.ID, ferr)
			return true
		}
		if frozen {
			return true
		}
	}
	if s.databaseStore != nil {
		if _, derr := s.databaseStore.GetServerDatabase(ctx, srv.ID); derr == nil {
			return true
		} else if !errors.Is(derr, pgx.ErrNoRows) {
			log.Printf("ReapIdlePaidServers: %q: database check: %v (skipped)", srv.ID, derr)
			return true
		}
	}
	return false
}

// ReapIdleServers is the daily idle sweep main runs (runFreeReapSweep): the
// free tier's, then the paid plans'.
func (s *Service) ReapIdleServers(ctx context.Context) {
	s.ReapUnusedFreeServers(ctx)
	s.ReapIdlePaidServers(ctx)
}

// ReapIdlePaidServers is the paid twin of ReapUnusedFreeServers, run by the
// same daily sweep: warn the owner of a HIBERNATED metered or flat server
// nobody has started for paidReapWarnAfter, and back up and remove it once it
// is paidReapAfter idle and was warned 7+ days earlier. Every guard of the
// free reaper applies (warn-once per idle stretch, no reap without a sent
// warning, re-check under the server lock and the operation guard, backup
// before deprovision, the backup kept). Before paidReapFrom it does nothing.
func (s *Service) ReapIdlePaidServers(ctx context.Context) {
	if s.now().Before(paidReapFrom) {
		return
	}
	s.sweepIdle(ctx, paidReapPolicy)
}
