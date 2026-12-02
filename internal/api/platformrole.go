package api

import (
	"context"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Platform ranks order users.role so gates express a MINIMUM. Mirrors roleRank,
// which does the same for account membership roles in caller.go.
const (
	platformRankStaff = 1 // read-only staff: sees the admin area, mutates nothing
	platformRankAdmin = 2 // full admin
)

// platformRank ranks a PLATFORM role. Unknown roles rank 0 and therefore satisfy
// nothing — a role typed into the DB but not ranked here is denied, not silently
// admitted. The 0075 CHECK keeps typos out of the column in the first place.
//
// "reviewer" (ADR-0082) is NOT ranked here, and that absence is the mechanism
// rather than an omission: every rank gate denies it, so the whole admin
// surface is closed to it by construction. It is authorized only by
// hasPlatformRole, naming it explicitly. Do not give it a rank.
func platformRank(role string) int {
	switch role {
	case "admin":
		return platformRankAdmin
	case "staff":
		return platformRankStaff
	}
	return 0
}

// platformRole returns the platform role of userID, or "" when unknown. Read
// from the DB on every call, so a grant or a revoke takes effect immediately —
// no session bump needed. A lookup error is "" (fail closed), never a retry —
// logged, since both requirePlatformRank and platformOverride route through
// this, so a DB blip here fails closed for every admin and staff caller with
// no other signal.
func (s *Service) platformRole(ctx context.Context, userID string) string {
	if userID == "" {
		return ""
	}
	role, _, err := s.members.UserSecurity(ctx, userID)
	if err != nil {
		log.Printf("platformRole: UserSecurity(%s): %v", userID, err)
		return ""
	}
	return role
}

// requirePlatformRank authorizes the caller at a minimum platform rank.
//
// The role is read for the ACTING USER (x-user-id), not for the asserted
// account. The previous gate read Admin.AccountRole(x-account-id) — SELECT role
// FROM users WHERE account_id = $1, declared :one with no ORDER BY/LIMIT — so
// the privilege hung on the ACCOUNT: any user added to an admin's account would
// have inherited it. Latent while every admin account held exactly one user;
// the staff role is what would have woken it.
//
// A caller with no acting user is refused outright. That is safe for every
// production path: the panel sends x-user-id on every call (web/lib/caller.ts),
// all Admin* RPCs are in keyDenied so ttk_ keys never reach them, and the
// Discord bot does not call the admin surface. The one non-panel caller —
// the operator's manual REST invocation of MigrateServer during a capacity
// incident (.claude/skills/moving-a-server-between-nodes/SKILL.md) — is safe
// for the same reason and no other: that runbook now sends x-user-id
// explicitly (the admin's users.id) alongside x-api-key/x-account-id. This
// gate does NOT exempt MigrateServer or any other operator path; when a
// gated RPC gains a new non-panel caller, that caller's runbook is the thing
// to fix, not this check.
//
// The refusal text stays "admin only" at every rank: the existence of a
// read-only role is not something an unauthorized caller needs to learn.
func (s *Service) requirePlatformRank(ctx context.Context, min int) error {
	if _, err := requireCaller(ctx); err != nil {
		return err
	}
	if platformRank(s.platformRole(ctx, callerUser(ctx))) < min {
		return status.Error(codes.PermissionDenied, "admin only")
	}
	return nil
}

// requireAdmin gates every MUTATING Admin* RPC. Unchanged in meaning: full
// admins only. New admin RPCs inherit this gate by default, which is why the
// staff role could be added without auditing them.
func (s *Service) requireAdmin(ctx context.Context) error {
	return s.requirePlatformRank(ctx, platformRankAdmin)
}

// requireStaff gates the READ-ONLY Admin* RPCs: full admins and staff.
func (s *Service) requireStaff(ctx context.Context) error {
	return s.requirePlatformRank(ctx, platformRankStaff)
}

// isPlatformAdmin reports whether the ACTING USER holds the full admin role —
// the same rank requireAdmin demands. staff (read-only, ADR-0078) is not.
func (s *Service) isPlatformAdmin(ctx context.Context) bool {
	return platformRank(s.platformRole(ctx, callerUser(ctx))) >= platformRankAdmin
}

// hasPlatformRole authorizes a caller by EXACT platform role, not by rank.
//
// It exists for a role that must stay OUT of the ladder. platformRank orders
// roles so a gate can express a minimum, and a minimum is exactly what a
// narrow role must not have: "reviewer" ranked between staff and admin would
// inherit the RPCs left under requireStaff (eleven at the time, fourteen with
// the analytics v2 trio) — every
// customer's wallet and ledger, the revenue analytics and the docker logs of
// any server — which is the surface ADR-0082 exists to withhold. (The twelfth
// read-only Admin* RPC, AdminListContributions, moved to requireContribRead;
// reviewer reads it anyway — it IS their queue.) So reviewer ranks 0 (denied
// by every rank gate) and reaches its two RPCs through this function instead.
//
// The role is read for the ACTING USER (x-user-id) through the same
// platformRole/UserSecurity path as requirePlatformRank, so a grant or a
// revoke takes effect on the next request and a read failure is "" — a
// refusal, never a retry. Refusal text stays "admin only" at every role:
// which roles exist is not something an unauthorized caller needs to learn.
func (s *Service) hasPlatformRole(ctx context.Context, roles ...string) error {
	if _, err := requireCaller(ctx); err != nil {
		return err
	}
	role := s.platformRole(ctx, callerUser(ctx))
	if role != "" {
		for _, want := range roles {
			if role == want {
				return nil
			}
		}
	}
	return status.Error(codes.PermissionDenied, "admin only")
}
