package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"mchost/internal/store"
)

// callerUser returns the acting user id asserted via x-user-id metadata, or ""
// when absent. Absent no longer means "treat the caller as owner" (that
// inference closed in Task 4, per requireMemberOf) — it means PermissionDenied
// unless the caller separately declares x-actor-kind: account.
func callerUser(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get("x-user-id"); len(v) > 0 {
		return v[0]
	}
	return ""
}

// actorKindAccount marks a caller that acts for a whole account rather than as
// a specific user: a ttk_ API key or the Discord bot. Such callers legitimately
// have no x-user-id and are owner-equivalent (ttk_ keys are additionally
// scope-gated per RPC in requiredScope).
const actorKindAccount = "account"

// actorKindAssistant marks a caller acting through the in-panel AI assistant
// (must equal assistant.ActorKindAssistant in internal/assistant/tools.go —
// that package sets x-actor-kind, this one reads it). Unlike actorKindAccount
// it is NOT owner-equivalent and it is explicitly EXCLUDED from the platform
// admin/staff override in requireMemberOfRole below: the assistant acts only
// for real members of the account (ADR-0099). Without this exclusion, a
// platform admin driving the assistant on a customer account they are not a
// member of would silently resolve to "owner" on every tool call, because
// platformOverride grants any platform admin owner-equivalent access
// unconditionally (ADR-0025) — a hole the assistant must not inherit.
const actorKindAssistant = "assistant"

// actorKind returns the caller's declared kind from x-actor-kind, or "".
// Forced to actorKindAccount on the ttk_ path by applyKeyAuth (which also drops
// x-user-id). On the shared service-key path it is trusted like x-account-id and
// x-user-id — trusted-gateway: a service-key holder can assert any of the three.
func actorKind(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get("x-actor-kind"); len(v) > 0 {
		return v[0]
	}
	return ""
}

// callerAccount returns the account id the caller asserted via x-account-id
// metadata (forwarded by the gateway from the panel/bot session), or "".
func callerAccount(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get("x-account-id"); len(v) > 0 {
		return v[0]
	}
	return ""
}

// requireCaller returns the caller account or PermissionDenied if absent.
func requireCaller(ctx context.Context) (string, error) {
	if a := callerAccount(ctx); a != "" {
		return a, nil
	}
	return "", status.Error(codes.PermissionDenied, "missing caller account")
}

// roleRank orders account roles so gates can express a MINIMUM. Unknown roles
// rank 0 and therefore satisfy nothing — a new role added to the DB without
// being ranked here is denied, not silently admitted.
func roleRank(role string) int {
	switch role {
	case "owner":
		return 3
	case "member":
		return 2
	case "limited":
		// Per-server scope (ADR-0077): satisfies only gates that ask for
		// "limited" — today exactly two call sites, ownServer (below) and
		// ListServers (service.go), and BOTH pair the rank check with a
		// server_members lookup: ownServer with ServerMemberExists, ListServers
		// with ListServerIDsForMember to narrow the listing to the scope.
		// Passing this rank is therefore never an authorization on its own.
		// Every other gate asks "member"/"owner" and refuses this role without
		// naming it.
		return 1
	}
	return 0
}

// requireMemberOf authorizes the caller to act on accountID at minRole. Thin
// wrapper over requireMemberOfRole for the ~60 call sites that only care
// whether the gate passed.
func (s *Service) requireMemberOf(ctx context.Context, accountID, minRole string) error {
	_, err := s.requireMemberOfRole(ctx, accountID, minRole)
	return err
}

// requireMemberOfRole is requireMemberOf plus the RESOLVED role of the caller:
// "owner" for a caller acting for the whole account (ttk_ key, Discord bot) and
// for a platform admin acting on a customer account — both are owner-equivalent
// by ADR-0025 — else the caller's row in account_members. ownServer needs this
// to run the per-server ACL for "limited" only; no second membership lookup.
//
// minRole is "member", "owner", or "limited". The panel asserts the active
// account via x-account-id and the acting user via x-user-id (ADR-0025). Rules:
// caller's x-account-id must equal accountID; a caller that declares
// x-actor-kind: account (ttk_ key, Discord bot) is owner-equivalent; else the
// acting user (x-user-id) must be present and a member ranked at or above
// minRole. A stranger to the account gets NotFound (no cross-tenant leak),
// unless the caller holds a platform role that crosses into it (ADR-0025): an
// admin unconditionally, staff only for the read-only RPCs in staffReadable —
// see platformOverride. EXCEPT for x-actor-kind: assistant (ADR-0099), which
// never gets the override: a platform admin driving the assistant on an
// account they are not a member of stays a stranger, same NotFound as anyone
// else.
func (s *Service) requireMemberOfRole(ctx context.Context, accountID, minRole string) (string, error) {
	// roleRank's "unknown roles rank 0" is correct for a CALLER's role (denies
	// a stranger) but would silently ADMIT every ranked role if minRole itself
	// were unranked: roleRank(role) < roleRank(minRole) becomes rank(x) < 0,
	// false for any real role. Checked before any caller-specific branch
	// (including the actor-kind=account short-circuit below) so a mistyped or
	// future-unranked minRole fails closed regardless of who is calling — this
	// is a programming error, not a caller's permission state.
	if roleRank(minRole) == 0 {
		return "", status.Errorf(codes.Internal, "requireMemberOf: unranked minRole %q", minRole)
	}
	// A third-party app acting for one user (ADR-0084) has no account and must
	// never pass an account gate — its reach is the appTokenMethods allowlist.
	// The interceptor already strips x-account-id; this is defence in depth.
	if actorKind(ctx) == actorKindApp {
		return "", status.Error(codes.PermissionDenied, "not available to app tokens")
	}
	caller, err := requireCaller(ctx)
	if err != nil {
		return "", err
	}
	if caller != accountID {
		return "", status.Error(codes.PermissionDenied, "account mismatch")
	}
	// A caller that acts for the whole account (ttk_ key, Discord bot) declares
	// itself; it has no acting user by design and is owner-equivalent. ttk_ keys
	// are additionally scope-gated per RPC in requiredScope.
	if actorKind(ctx) == actorKindAccount {
		return "owner", nil
	}
	userID := callerUser(ctx)
	if userID == "" {
		// Previously: `return nil` — "legacy panel, caller is the owner". The
		// panel now always sends x-user-id (web/lib/caller.ts CallerCtx), so a
		// missing one is a bug or a forgery, not a legacy client.
		return "", status.Error(codes.PermissionDenied, "missing acting user")
	}
	role, err := s.members.Membership(ctx, accountID, userID)
	if err != nil {
		return "", status.Error(codes.Internal, "membership lookup failed")
	}
	if role == "" {
		// The assistant is excluded from the platform override (ADR-0099):
		// it acts only for real members, never for a platform admin/staff
		// role riding along on x-actor-kind: assistant.
		if actorKind(ctx) != actorKindAssistant && s.platformOverride(ctx, userID) {
			return "owner", nil // platform role acting on a customer account (ADR-0025); staff only for staffReadable RPCs
		}
		return "", status.Errorf(codes.NotFound, "account %q not found", accountID)
	}
	if roleRank(role) < roleRank(minRole) {
		if actorKind(ctx) != actorKindAssistant && s.platformOverride(ctx, userID) {
			return "owner", nil
		}
		// The panel forwards this message to the browser verbatim (apiMessage(),
		// web/app/actions.ts). Reachable now with more than one (role, minRole)
		// pair: a "limited" caller denied at a "member"/"owner" gate gets a
		// message naming its actual scope instead of the owner-only wording,
		// which would be misleading for a role that was never going to be an
		// owner.
		if role == "limited" {
			return "", status.Error(codes.PermissionDenied, "this member has access to specific servers only")
		}
		return "", status.Error(codes.PermissionDenied, "owner only")
	}
	return role, nil
}

// ownServer verifies the caller (x-account-id) owns or is a member of the account
// that owns server id and returns the record. An authenticated caller from a
// different tenant gets NotFound (no cross-tenant existence leak) REGARDLESS of
// what requireMemberOf would have said — the tenant check is ownServer's own
// decision, made before requireMemberOf runs, so it can never silently stop
// firing because requireMemberOf's internal checks got reordered. An
// unauthenticated caller (no x-account-id) always gets PermissionDenied. A
// same-tenant caller denied for a non-tenant reason (Task 4: no acting user)
// gets that PermissionDenied verbatim — masking it as NotFound would hide a
// caller-shape bug from itself, and it leaks nothing: the account already
// matches. A same-tenant caller who is simply not a member of their own
// asserted account gets the same "server not found" wording a nonexistent id
// would, not requireMemberOf's "account not found" — same code, reworded so
// the two NotFound shapes this method can produce aren't distinguishable to
// whoever reads the message (the panel forwards it to the browser verbatim).
func (s *Service) ownServer(ctx context.Context, id string) (store.Server, error) {
	// Require a caller first so unauthenticated requests are always PermissionDenied,
	// regardless of whether the server exists.
	if _, err := requireCaller(ctx); err != nil {
		return store.Server{}, err
	}
	srv, ok := s.cache.GetServer(ctx, id)
	if !ok {
		return store.Server{}, status.Errorf(codes.NotFound, "server %q not found", id)
	}
	if callerAccount(ctx) != srv.AccountID {
		// Authenticated caller from a different tenant: mask existence, whatever
		// the reason would have been.
		return store.Server{}, status.Errorf(codes.NotFound, "server %q not found", id)
	}
	// Minimum drops from "member" to "limited" — safe ONLY because the ACL
	// check below runs immediately after. A future edit that removes the ACL
	// check without raising this minimum hands every limited member the whole
	// account; TestLimitedMemberReachesOnlyScopedServer is the guard.
	role, err := s.requireMemberOfRole(ctx, srv.AccountID, "limited")
	if err != nil {
		if status.Code(err) == codes.NotFound {
			// requireMemberOfRole's only NotFound at minRole="limited" is "not a
			// member of accountID" — reword to match the id-not-found shape.
			return store.Server{}, status.Errorf(codes.NotFound, "server %q not found", id)
		}
		return store.Server{}, err // same-tenant denials are reported verbatim
	}
	if role == "limited" {
		ok, err := s.members.ServerMemberExists(ctx, srv.ID, callerUser(ctx))
		if err != nil {
			return store.Server{}, status.Error(codes.Internal, "membership lookup failed")
		}
		if !ok {
			// Same wording a nonexistent id produces: a limited member must not
			// be able to enumerate the account's servers from error text.
			return store.Server{}, status.Errorf(codes.NotFound, "server %q not found", id)
		}
	}
	return srv, nil
}

// requireSessionUser returns the acting user of a panel session: a trusted
// service-key call carrying x-user-id and NO declared actor kind. ttk_ keys
// (account) and tta_ app tokens (app) are refused — the session-only RPCs
// (consent, connected apps) must be driven by the human, not by a credential.
func (s *Service) requireSessionUser(ctx context.Context) (string, error) {
	if k := actorKind(ctx); k != "" {
		return "", status.Error(codes.PermissionDenied, "session only")
	}
	u := callerUser(ctx)
	if u == "" {
		return "", status.Error(codes.PermissionDenied, "missing acting user")
	}
	return u, nil
}
