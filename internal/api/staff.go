package api

import (
	"context"

	pb "mchost/internal/genpb/controlplane/v1"
)

// staffReadable is the entire surface a read-only staff caller may reach on a
// CUSTOMER account through the platform override. It is not a scope catalog:
// outside the read-only Admin* RPCs this is everything staff can touch, so it
// stays exactly as small as the admin pages require.
//
// Today that is /dashboard/admin/accounts/[id], which reads a customer's
// wallet, ledger and limits with x-account-id set to the customer.
// ListServerDomains (spec 2026-09-08-custom-domains-design.md, task 5) is
// added for the same reason ahead of any admin UI reading it — a support
// caller needs to see what a customer configured, on the same x-account-id
// path — not because a page exists yet. The admin server pages otherwise
// need nothing here — they call Admin* RPCs with the admin's own account.
//
// TestStaffReadableIsReadOnly proves every entry is classified read-only in
// scopeByMethod.
//
// ListServerDomains (spec 2026-09-08-custom-domains-design.md) is this
// entry's first SERVER-scoped RPC, and it deliberately accepts the
// consequence the rest of this comment used to warn against: requireMemberOfRole's
// override resolves a matching staff caller to role "owner", never "limited"
// (see its ADR-0025 clause) — same as a full admin — so ownServer's
// `role == "limited"` per-server-ACL branch never runs for staff, and a
// staff caller allowed onto this method can read ANY server's domains in the
// account, not just one it was scoped to. That is the same shape the three
// account-scoped entries above already have (GetWallet/ListLedger/
// GetAccountLimits answer for the WHOLE account, not one resource inside it)
// — support needs to see everything on a customer's server the same way it
// already needs to see everything in their wallet. A future entry that
// genuinely needs per-server narrowing (unlike this one) would need a
// different mechanism than staffReadable to get it.
var staffReadable = map[string]bool{
	pb.ControlPlane_GetWallet_FullMethodName:         true,
	pb.ControlPlane_ListLedger_FullMethodName:        true,
	pb.ControlPlane_GetAccountLimits_FullMethodName:  true,
	pb.ControlPlane_ListServerDomains_FullMethodName: true,
}

// platformOverride reports whether a platform role lets userID act on an
// account they are not a member of.
//
// A full admin may, unconditionally — ADR-0025, unchanged. Staff may only for
// the RPCs in staffReadable, decided from the method stamped by the interceptor
// (rpcmethod.go). No stamp means the request did not pass the interceptor, and
// that is a denial: this is the ONLY path by which a staff caller reaches a
// customer account at all, so narrowing it here narrows it everywhere.
func (s *Service) platformOverride(ctx context.Context, userID string) bool {
	switch platformRank(s.platformRole(ctx, userID)) {
	case platformRankAdmin:
		return true
	case platformRankStaff:
		m, ok := methodFromCtx(ctx)
		return ok && staffReadable[m]
	}
	return false
}
