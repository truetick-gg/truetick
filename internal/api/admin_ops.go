package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// AdminOpsStore is the subset of *store.Store the admin-ops RPCs and freeze
// pre-checks need (admin-ops, slice 3). Satisfied by *store.Store.
type AdminOpsStore interface {
	AccountFrozen(ctx context.Context, accountID string) (bool, string, error)
	SetAccountFrozen(ctx context.Context, accountID, reason string, frozen bool) error
	InsertNotification(ctx context.Context, n store.Notification) error
}

// SetAdminOpsStore wires the admin-ops store (optional dependency, same
// convention as SetForensicsStore). nil (the default) means the freeze
// pre-checks in CreateServer/StartServer/RestartServer are skipped — existing
// tests and deployments that never call this setter are unaffected.
func (s *Service) SetAdminOpsStore(a AdminOpsStore) { s.adminOps = a }

// frozenPrecheck returns a FailedPrecondition error when account is frozen. A
// nil adminOps or a store read error skips the check silently (fail-OPEN):
// freeze is operator tooling, not a security boundary, so a transient DB
// error must never brick starts/creates platform-wide. This is a friendly,
// early exit only — lifecycle.ErrAccountFrozen (the admit()/AuthorizeWake
// gates) remains the authoritative enforcement point on every wake path.
func (s *Service) frozenPrecheck(ctx context.Context, accountID string) error {
	if s.adminOps == nil {
		return nil
	}
	frozen, _, err := s.adminOps.AccountFrozen(ctx, accountID)
	if err != nil || !frozen {
		return nil
	}
	return status.Error(codes.FailedPrecondition, "account is suspended. Contact support")
}

// recordOpsEvent persists a system event in a best-effort, fire-and-forget
// manner (same convention as recordAudit in audit.go): a nil forensics store
// or an insert error is only logged, never propagated — an admin-ops action
// (e.g. the freeze stop-loop below) must not fail because the forensic log
// couldn't be written.
func (s *Service) recordOpsEvent(ctx context.Context, serverID, accountID, kind, detail string) {
	if s.forensics == nil {
		return
	}
	if err := s.forensics.RecordServerEvent(ctx, store.ServerEvent{
		ServerID: serverID, AccountID: accountID, Kind: kind, Detail: detail,
	}); err != nil {
		log.Printf("ops event %s/%s %q: %v", serverID, kind, detail, err)
	}
}

// AdminSetAccountFrozen freezes or unfreezes an account (admin-ops, slice 3).
// Freezing requires a non-empty reason (sanitized into the audit note/log)
// and stops every currently-running (or in-flight-starting — see the
// stop-loop below) server owned by the account: the flat biller skips frozen
// accounts entirely (no charge AND no hibernate enforcement — see
// internal/billing), so this stop-loop is the ONLY thing that actually stops
// a frozen account's running servers. Each server is best-effort: a Hibernate
// error on one server is logged loudly and the loop continues to the rest
// (one stuck container must not leave the others running indefinitely).
// servers_stopped counts only the successful stops. Unfreezing never touches
// the router; reason is optional.
func (s *Service) AdminSetAccountFrozen(ctx context.Context, r *pb.AdminSetAccountFrozenRequest) (*pb.AdminSetAccountFrozenResponse, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id is required")
	}
	if s.adminOps == nil {
		log.Printf("AdminSetAccountFrozen: adminOps store not wired")
		return nil, status.Error(codes.Internal, "internal error")
	}
	reason := sanitizeAuditText(r.Reason)
	if r.Frozen && reason == "" {
		return nil, status.Error(codes.InvalidArgument, "reason is required when freezing")
	}
	if err := s.adminOps.SetAccountFrozen(ctx, r.AccountId, reason, r.Frozen); err != nil {
		log.Printf("AdminSetAccountFrozen: %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.AdminSetAccountFrozenResponse{Frozen: r.Frozen}
	if r.Frozen {
		// Stop every running server; best-effort per server — one stuck stop must
		// not leave the rest running.
		servers, err := s.cache.ListServers(ctx)
		if err != nil {
			log.Printf("AdminSetAccountFrozen: list: %v", err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		for _, srv := range servers {
			// Include "starting": a wake in-flight past the admit gate must not
			// survive a freeze — otherwise it completes and the server runs
			// UNBILLED FOREVER (the flat biller skips frozen accounts entirely,
			// including its own hibernate-enforcement, and the idle culler exempts
			// flat plans). This makes the RPC's wall-clock cost worst-case as long
			// as an in-flight boot: router.Hibernate blocks on the per-server lock,
			// so it simply waits out the wake and then stops it (semantically
			// correct, just slower). The loop stays best-effort, and
			// AdminSetAccountFrozen is idempotent — re-running it re-executes the
			// stop-loop, so any straggler server is the runbook remedy for a
			// slow/stuck stop.
			if srv.AccountID != r.AccountId || (srv.State != "running" && srv.State != "starting") {
				continue
			}
			if err := s.router.Hibernate(ctx, srv.ID); err != nil {
				log.Printf("AdminSetAccountFrozen: freeze stop %s: %v", srv.ID, err)
				continue
			}
			out.ServersStopped++
			s.recordAuditFor(ctx, srv.ID, r.AccountId, "power.stop", "account frozen")
			s.recordOpsEvent(ctx, srv.ID, r.AccountId, "admin.stop", "account frozen")
		}
	}
	verb := map[bool]string{true: "frozen", false: "unfrozen"}[r.Frozen]
	log.Printf("admin account %s: account=%s by=%s reason=%q stopped=%d", verb, r.AccountId, callerAccount(ctx), reason, out.ServersStopped)
	return out, nil
}

// AdminResizeServerRam changes a server's RAM allocation from the admin
// console (admin-ops, slice 3). The admin path obeys the same no-oversell
// invariant as create/wake: it re-checks the target node's capacity before
// writing, subtracting the server's OWN current reservation first for every
// state the node accounting (registry.RunningAllocationForNode) counts as
// active — i.e. every state except hibernated/install_failed/start_failed —
// otherwise the server would be charged twice against itself (once for its
// existing size, once for the new one), or, for an installing server,
// spuriously refused because its own reservation wasn't credited back (a
// starting/stopping server no longer reaches this code path at all — see the
// mid-transition refusal below). A hibernated (or install/start-failed)
// server holds no node reservation right now, so its check is a plain "does
// the new size fit in what's free" — no credit-back needed.
func (s *Service) AdminResizeServerRam(ctx context.Context, r *pb.AdminResizeServerRamRequest) (*pb.Server, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	ramMb := int(r.RamMb)
	if err := validResizeRam(ramMb); err != nil {
		return nil, err
	}
	srv, ok := s.cache.GetServer(ctx, r.ServerId)
	if !ok {
		return nil, status.Error(codes.NotFound, "server not found")
	}
	if err := resizeStateGate(srv); err != nil {
		return nil, err
	}
	if ramMb == srv.RamMB {
		return s.toPB(ctx, srv), nil // no-op
	}
	if err := s.resizeAdmission(srv, ramMb); err != nil {
		return nil, err
	}
	updated, err := s.cache.SetServerRam(ctx, r.ServerId, ramMb)
	if err != nil {
		log.Printf("AdminResizeServerRam: %q %d: %v", r.ServerId, ramMb, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	detail := fmt.Sprintf("%d→%d MB", srv.RamMB, ramMb)
	s.recordAuditFor(ctx, r.ServerId, srv.AccountID, "settings.resize", detail)
	s.recordOpsEvent(ctx, r.ServerId, srv.AccountID, "admin.resize", detail)
	s.notifyOwner(ctx, srv, "ram_resized", strconv.Itoa(ramMb), map[string]string{"old": strconv.Itoa(srv.RamMB), "new": strconv.Itoa(ramMb), "hostname": srv.Hostname})
	if srv.State == "running" {
		// Immediate apply (design decision): one restart; PreStart's EnsureCurrent
		// sees the env drift and recreates the container with the new limits.
		if err := s.router.Restart(ctx, r.ServerId); err != nil {
			log.Printf("AdminResizeServerRam restart %s: %v", r.ServerId, err)
			return nil, status.Errorf(codes.Internal, "ram updated but restart failed: %v — start or restart it to apply the new RAM", err)
		}
	}
	return s.toPB(ctx, updated), nil
}

// notifyOwner is a nil-safe, best-effort InsertNotification wrapper for
// admin-ops actions that affect a server the admin doesn't own: a nil
// adminOps (setter never called) or an insert error only logs, never
// propagates — an admin action must not fail because the owner-facing
// notification outbox couldn't be written. The dedup key coalesces repeats of
// the same kind on the same server within an hourly UTC bucket, mirroring the
// OnTransition hook's dedup form (cmd/controlplane/main.go) — but ALSO
// includes dedupVal (e.g. the new RAM value) so that two distinct actions of
// the same kind on the same server in the same hour (two different-sized
// resizes) are not incorrectly collapsed into one notification.
func (s *Service) notifyOwner(ctx context.Context, srv store.Server, kind, dedupVal string, payload map[string]string) {
	if s.adminOps == nil {
		return
	}
	dedup := kind + ":" + srv.ID + ":" + dedupVal + ":" + time.Now().UTC().Format("2006-01-02T15")
	if err := s.adminOps.InsertNotification(ctx, store.Notification{
		AccountID: srv.AccountID,
		Kind:      kind,
		ServerID:  srv.ID,
		Payload:   payload,
		DedupKey:  dedup,
	}); err != nil {
		log.Printf("notify %s %s: %v", kind, srv.ID, err)
	}
}

// adminFrozenPrecheck is frozenPrecheck's admin-facing counterpart: same
// fail-open contract (a nil adminOps or a store read error skips the check
// silently — freeze is operator tooling, not a security boundary), but with
// an actionable message for the operator instead of frozenPrecheck's
// owner-facing "contact support" text — the admin console IS support, so
// telling the admin to "contact support" would be absurd; telling them to
// unfreeze the account (one click away in the same console) is the useful
// message.
func (s *Service) adminFrozenPrecheck(ctx context.Context, accountID string) error {
	if s.adminOps == nil {
		return nil
	}
	frozen, _, err := s.adminOps.AccountFrozen(ctx, accountID)
	if err != nil || !frozen {
		return nil
	}
	return status.Error(codes.FailedPrecondition, "account is frozen — unfreeze first")
}

// adminPowerLifecycleErr maps the errors.Is cascade from a router.StartAsync/
// Restart failure to a client status, mirroring StartServer's/RestartServer's
// cascades (service.go) with one deliberate difference: ErrAccountFrozen gets
// the admin-actionable "unfreeze first" message (see adminFrozenPrecheck)
// instead of the owner-facing "contact support" text. full selects
// StartServer's complete cascade (incl. ErrNodeLowOnDisk/ErrOverQuota, which
// only apply to a fresh admit — a start); RestartServer's cascade omits both,
// so restart callers pass full=false. Returns nil when err doesn't match any
// known lifecycle sentinel — the caller then logs the raw error and returns
// Internal.
func adminPowerLifecycleErr(err error, full bool) error {
	switch {
	case errors.Is(err, lifecycle.ErrAccountFrozen):
		return status.Error(codes.FailedPrecondition, "account is frozen — unfreeze first")
	case errors.Is(err, lifecycle.ErrServerMoving):
		// Node-transfer gate (task 5 review finding 5): mirrors StartServer's/
		// RestartServer's cascades (service.go) — the operator is the most
		// likely person to press Start during a rebalance.
		return status.Error(codes.FailedPrecondition, lifecycle.ErrServerMovingText)
	case errors.Is(err, lifecycle.ErrNodeAtCapacity):
		return status.Error(codes.ResourceExhausted, "node at capacity")
	case full && errors.Is(err, lifecycle.ErrNodeLowOnDisk):
		return status.Error(codes.ResourceExhausted, "node is low on disk")
	case full && errors.Is(err, lifecycle.ErrOverQuota):
		return status.Error(codes.FailedPrecondition, "server is over its disk quota. Delete files; it's rechecked every few minutes")
	case errors.Is(err, lifecycle.ErrInsufficientBalance):
		return status.Error(codes.FailedPrecondition, "top up your wallet to start this server")
	case errors.Is(err, lifecycle.ErrEmailNotVerified):
		return status.Error(codes.FailedPrecondition, "verify your email to start this server")
	case errors.Is(err, lifecycle.ErrFreeGrantExhausted):
		return status.Error(codes.FailedPrecondition, "this month's free hours are used up")
	case errors.Is(err, lifecycle.ErrFreePoolBusy):
		return status.Error(codes.ResourceExhausted, "free pool is busy. Try again soon")
	case errors.Is(err, lifecycle.ErrSpendCapReached):
		return status.Error(codes.FailedPrecondition, "monthly spend cap reached")
	default:
		return nil
	}
}

// AdminServerPower starts, stops, or restarts a server from the admin console
// (admin-ops, slice 3, Task 5). Each action mirrors its owner RPC's core
// exactly (StartServer/StopServer/RestartServer, service.go) minus the
// ownership check — requireAdmin replaces ownServer/requireMemberOf. The
// wallet-positive and email-verification gates in the start branch are KEPT,
// not skipped, for the admin path: an admin-triggered start of an unpaid or
// unverified account's server would still burn metered service the account
// can't be billed for, so the admin sees the exact same honest refusal the
// owner would — the admin isn't a backdoor around billing/verification
// policy. The frozen pre-check is also kept (on both start and restart,
// mirroring the owner handlers' ordering — a freeze always wins, checked
// before any other gate), but via adminFrozenPrecheck's admin-actionable
// message instead of frozenPrecheck's.
func (s *Service) AdminServerPower(ctx context.Context, r *pb.AdminServerPowerRequest) (*pb.Server, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	switch r.Action {
	case "start", "stop", "restart":
	default:
		return nil, status.Error(codes.InvalidArgument, `action must be "start", "stop", or "restart"`)
	}
	srv, ok := s.cache.GetServer(ctx, r.ServerId)
	if !ok {
		return nil, status.Error(codes.NotFound, "server not found")
	}

	switch r.Action {
	case "start":
		if err := s.adminFrozenPrecheck(ctx, srv.AccountID); err != nil {
			return nil, err
		}
		// Balance gate (ADR-0020): mirrors StartServer.
		pos, err := s.accountFunded(ctx, srv.AccountID)
		if err != nil {
			log.Printf("AdminServerPower start: balance %q: %v", r.ServerId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if !pos {
			return nil, status.Error(codes.FailedPrecondition, "top up your wallet to start this server")
		}
		// Email-verification gate (ADR-0020 layer 2): mirrors StartServer.
		if s.emailVerifyRequired {
			verified, err := s.auth.EmailVerified(ctx, srv.AccountID)
			if err != nil {
				log.Printf("AdminServerPower start: email-verified %q: %v", r.ServerId, err)
				return nil, status.Error(codes.Internal, "internal error")
			}
			if !verified {
				return nil, status.Error(codes.FailedPrecondition, "verify your email to start this server")
			}
		}
		if err := s.router.StartAsync(ctx, r.ServerId); err != nil {
			if mapped := adminPowerLifecycleErr(err, true); mapped != nil {
				return nil, mapped
			}
			log.Printf("AdminServerPower start: %q: %v", r.ServerId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
	case "stop":
		if err := s.router.HibernateAsync(ctx, r.ServerId); err != nil {
			log.Printf("AdminServerPower stop: %q: %v", r.ServerId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
	case "restart":
		if srv.State != "running" {
			return nil, status.Error(codes.FailedPrecondition, "restart needs a running server")
		}
		if err := s.adminFrozenPrecheck(ctx, srv.AccountID); err != nil {
			return nil, err
		}
		if err := s.router.RestartAsync(ctx, r.ServerId); err != nil {
			if mapped := adminPowerLifecycleErr(err, false); mapped != nil {
				return nil, mapped
			}
			log.Printf("AdminServerPower restart: %q: %v", r.ServerId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
	}

	s.recordAuditFor(ctx, r.ServerId, srv.AccountID, "power."+r.Action, "admin")
	updated, ok := s.cache.GetServer(ctx, r.ServerId)
	if !ok {
		return nil, status.Error(codes.NotFound, "server not found")
	}
	return s.toPB(ctx, updated), nil
}

// AdminSetServerPlan switches a server between metered and flat billing from
// the admin console (admin-ops, slice 3, Task 5). The guarded core
// (setServerPlanLocked) is shared with the owner path's SetServerPlan
// byte-for-byte; this handler only swaps the authorization (requireAdmin
// instead of ownServer+requireMemberOf) and the audit attribution
// (recordAuditFor to the server's own account, detail suffixed "(admin)").
//
// The server row is read once before acquiring the lock (NotFound if
// missing) and read AGAIN inside the lock for the guarded core: the second
// read is what makes the state guard race-free against a concurrent
// wake-on-join between the first read and lock acquisition — the same
// property s.ctl.WithServerLock gives the owner path, where ownServer's fetch
// happens inside the lock's closure.
func (s *Service) AdminSetServerPlan(ctx context.Context, r *pb.AdminSetServerPlanRequest) (*pb.Server, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := validPlanTarget(r.Plan); err != nil {
		return nil, err
	}
	srv, ok := s.cache.GetServer(ctx, r.ServerId)
	if !ok {
		return nil, status.Error(codes.NotFound, "server not found")
	}
	var updated store.Server
	var wasFree bool
	var nodeID string
	err := s.ctl.WithServerLock(r.ServerId, func() error {
		cur, ok := s.cache.GetServer(ctx, r.ServerId)
		if !ok {
			return status.Error(codes.NotFound, "server not found")
		}
		var lerr error
		updated, wasFree, nodeID, lerr = s.setServerPlanLocked(ctx, cur, r.Plan)
		return lerr
	})
	if err != nil {
		return nil, err
	}
	if wasFree {
		s.notifyNextWaitlisted(ctx, s.regionForNode(nodeID))
	}
	s.recordAuditFor(ctx, r.ServerId, srv.AccountID, "settings.plan", r.Plan+" (admin)")
	return s.toPB(ctx, updated), nil
}

// AdminSetServerVersion changes a stopped server's core type and Minecraft
// version from the admin console (admin-ops, slice 3, Task 5). It runs the
// owner path's version change (runVersionChange: its checks, the snapshot
// "Before version change" and the write, detached and under the lock since R-N4
// B8), with the activity-log lines written for the server's account; see
// AdminSetServerPlan's doc for why the server row is read both before AND
// inside the lock.
func (s *Service) AdminSetServerVersion(ctx context.Context, r *pb.AdminSetServerVersionRequest) (*pb.Server, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if !validServerTypes[r.Type] {
		return nil, status.Error(codes.InvalidArgument, errInvalidServerType)
	}
	if r.Version == "" {
		return nil, status.Error(codes.InvalidArgument, "version is required")
	}
	if err := s.checkVersionRequest(ctx, r.Type, r.Version); err != nil {
		return nil, err
	}
	srv, ok := s.cache.GetServer(ctx, r.ServerId)
	if !ok {
		return nil, status.Error(codes.NotFound, "server not found")
	}
	// Same guard as the owner's change (R-N4 B2): the pre-change snapshot must
	// not run beside a restore, reset or another snapshot. A live server is
	// refused before the guard, as for the owner (see destructiveOp).
	if liveState(srv.State) {
		return nil, status.Error(codes.FailedPrecondition, versionStoppedFirstText)
	}
	release, ok := s.ops.TryAcquire(r.ServerId)
	if !ok {
		return nil, opBusyErr()
	}
	updated, err := s.runVersionChange(ctx, release, versionChange{
		id: r.ServerId, typ: r.Type, version: r.Version,
		accountID: srv.AccountID,
		detail:    r.Type + " " + r.Version,
		suffix:    " (admin)",
		read: func(ctx context.Context) (store.Server, error) {
			cur, ok := s.cache.GetServer(ctx, r.ServerId)
			if !ok {
				return store.Server{}, status.Error(codes.NotFound, "server not found")
			}
			return cur, nil
		},
	})
	if err != nil {
		return nil, err
	}
	return s.toPB(ctx, updated), nil
}
