package api

import (
	"context"
	"errors"
	"log"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/provision"
	"mchost/internal/store"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SetExternalBackendPortRange wires the config'd public port band (main.go).
func (s *Service) SetExternalBackendPortRange(from, to int) { s.extPortFrom, s.extPortTo = from, to }

// SetExternalBackend enables or disables the deterministic PUBLIC port an
// external Velocity/BungeeCord proxy (on another host) dials to reach this
// server as a backend, bypassing hostname routing (2026-07-21 design). Enable
// is flat-only + Paper-family; disable is always allowed (never plan-gated,
// mirroring bedrockDisable — e.g. after a downgrade with the flag already
// on). Both directions are idempotent.
func (s *Service) SetExternalBackend(ctx context.Context, r *pb.SetExternalBackendRequest) (*pb.Server, error) {
	if r.ServerId == "" || r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "server_id and account_id are required")
	}
	// account_id is asserted explicitly (unlike AddServerPort, which only takes
	// the server id): validate it against the caller's own account up front, so
	// a caller naming an account that isn't theirs is rejected without leaking
	// whether server_id exists (mirrors SetBedrockCrossplay/CreateServer).
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}

	var updated store.Server
	err := s.ctl.WithServerLock(r.ServerId, func() error {
		srv, ok := s.cache.GetServer(ctx, r.ServerId)
		if !ok || srv.AccountID != r.AccountId {
			// Either genuinely missing, or server_id belongs to a different
			// account than the (already-authorized) account_id — mask both as
			// NotFound (no cross-tenant existence leak), same as
			// SetBedrockCrossplay/ownServer.
			return status.Errorf(codes.NotFound, "server %q not found", r.ServerId)
		}

		if r.Enabled {
			if srv.ExternalBackendPort > 0 {
				// Already enabled — idempotent no-op. NEVER re-allocate: the
				// port is pinned in an EXTERNAL proxy's config on another host we
				// can't push updates to, so a silent port change on a re-click
				// (double-submit / retry) would break that config invisibly
				// (Task 5 review). Return the current state unchanged.
				updated = srv
				return nil
			}
			if srv.Plan != "flat" {
				return status.Error(codes.FailedPrecondition, "external backend requires the flat plan")
			}
			// EXACT same predicate SetBedrockCrossplay uses — a backend an
			// external Velocity forwards to must be Paper-family (modern
			// forwarding), and the copy must never claim it's on while it
			// can't be. Do not hand-roll a divergent check here (2026-07-21
			// bedrock review finding: two separately maintained checks is how
			// FABRIC once slipped past a hand-rolled "type != VANILLA" gate).
			if !provision.PaperFamilyPlain(srv.Type, srv.ModpackPlatform) {
				return status.Error(codes.FailedPrecondition, "external backend requires a Paper or Purpur server")
			}
			if _, err := s.cache.SetExternalBackend(ctx, r.ServerId, true, s.extPortFrom, s.extPortTo); err != nil {
				// Task 1's store returns the sentinel bare on the
				// definitive-full path and %w-wrapped on the retry-exhausted
				// path — errors.Is covers both.
				if errors.Is(err, store.ErrExternalPortsExhausted) {
					return status.Error(codes.ResourceExhausted, "no free external backend port on this node; contact support")
				}
				log.Printf("SetExternalBackend enable %q: %v", r.ServerId, err)
				return status.Error(codes.Internal, "internal error")
			}
		} else {
			if _, err := s.cache.SetExternalBackend(ctx, r.ServerId, false, s.extPortFrom, s.extPortTo); err != nil {
				log.Printf("SetExternalBackend disable %q: %v", r.ServerId, err)
				return status.Error(codes.Internal, "internal error")
			}
		}

		updated, _ = s.cache.GetServer(ctx, r.ServerId) // re-read with the fresh port
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.toPB(ctx, updated), nil
}
