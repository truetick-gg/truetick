package api

import (
	"context"
	"log"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/provision"
	"mchost/internal/store"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Bedrock crossplay is a one-click bundle: the servers.bedrock_crossplay flag
// (which provision.BuildEnv turns into the itzg PLUGINS env installing Geyser +
// Floodgate from GeyserMC's download service) plus the 19132/udp extra port.
//
// It used to be DERIVED from two Modrinth managed-mod rows. That could never
// work on Paper — Modrinth's floodgate project has no paper builds at all and
// every geyser paper build is beta while itzg resolves release — so enabling
// crossplay reliably killed the boot in mc-image-helper before Java started
// (2026-07-21). The flag is now the single source of truth, and BuildEnv reads
// the same flag the panel shows, so it still cannot drift from reality.
const (
	// bedrockPort is the Bedrock/RakNet listen port Geyser exposes.
	bedrockPort      = 19132
	bedrockPortProto = "udp"
	bedrockPortLabel = "Bedrock"
)

// SetBedrockCrossplay atomically enables or disables the Bedrock crossplay
// bundle on a flat-plan server: it flips the bedrock_crossplay flag and
// orchestrates the same AddServerPort/DeleteServerPort primitives the
// extra-ports feature uses — same gate order, same server-lock. Crossplay
// itself stays flat-only: a sleeping metered server can't be woken by a
// Bedrock/RakNet packet, so metered crossplay isn't offered. This is no
// longer "the same rule as extra ports" — ADR-0055 (2026-07-28) opened
// ordinary extra ports to metered; crossplay and the external-backend-port
// RPC are the two paths that deliberately did NOT follow, because both bypass
// the wake proxy. Both directions here are idempotent.
func (s *Service) SetBedrockCrossplay(ctx context.Context, r *pb.SetBedrockCrossplayRequest) (*pb.Server, error) {
	if r.ServerId == "" || r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "server_id and account_id are required")
	}
	// account_id is asserted explicitly (unlike AddServerPort, which only takes
	// the server id): validate it against the caller's own account up front, so
	// a caller naming an account that isn't theirs is rejected without leaking
	// whether server_id exists (mirrors CreateServer/GetWallet).
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}

	var updated store.Server
	err := s.ctl.WithServerLock(r.ServerId, func() error {
		srv, ok := s.cache.GetServer(ctx, r.ServerId)
		if !ok || srv.AccountID != r.AccountId {
			// Either genuinely missing, or server_id belongs to a different
			// account than the (already-authorized) account_id — mask both as
			// NotFound (no cross-tenant existence leak), same as ownServer.
			return status.Errorf(codes.NotFound, "server %q not found", r.ServerId)
		}

		if r.Enabled {
			if srv.Plan != "flat" {
				return status.Error(codes.FailedPrecondition, "Bedrock crossplay requires the flat plan")
			}
			// This gate must mirror provision.PaperFamilyPlain EXACTLY — that is
			// the same predicate provision.bedrockBundleEnabled uses to decide
			// whether BuildEnv actually emits the PLUGINS install. Two separately
			// maintained checks here (type != VANILLA, modpack != "") is what let
			// a flat FABRIC/FORGE/NEOFORGE server pass this RPC, get the flag and
			// the 19132/udp port, and have the panel claim "Enabled — Geyser +
			// Floodgate installed" while BuildEnv silently installed nothing
			// (2026-07-21 review finding). A single shared predicate makes that
			// divergence impossible instead of merely unlikely.
			if !provision.PaperFamilyPlain(srv.Type, srv.ModpackPlatform) {
				return status.Error(codes.FailedPrecondition, "Bedrock crossplay requires a Paper or Purpur server")
			}
			if err := s.bedrockEnable(ctx, r.ServerId); err != nil {
				return err
			}
		} else {
			if err := s.bedrockDisable(ctx, r.ServerId); err != nil {
				return err
			}
		}

		updated, _ = s.cache.GetServer(ctx, r.ServerId) // re-read with mods/ports hydrated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.toPB(ctx, updated), nil
}

// bedrockEnable sets the flag and adds the 19132/udp port if missing.
// Idempotent. Check-then-mutate: the port-limit check runs BEFORE any mutation,
// so a call that fails never leaves the flag on with no port to match — there is
// no rollback machinery here.
func (s *Service) bedrockEnable(ctx context.Context, serverID string) error {
	ports, err := s.cache.ListServerPorts(ctx, serverID)
	if err != nil {
		log.Printf("SetBedrockCrossplay: ListServerPorts %q: %v", serverID, err)
		return status.Error(codes.Internal, "internal error")
	}
	portExists := false
	for _, p := range ports {
		if p.Proto == bedrockPortProto && p.ContainerPort == bedrockPort {
			portExists = true
			break
		}
	}
	if !portExists {
		n, err := s.cache.CountServerPorts(ctx, serverID)
		if err != nil {
			log.Printf("SetBedrockCrossplay: CountServerPorts %q: %v", serverID, err)
			return status.Error(codes.Internal, "internal error")
		}
		if s.maxExtraPortsPerServer > 0 && int(n) >= s.maxExtraPortsPerServer {
			return status.Errorf(codes.FailedPrecondition, "extra port limit reached (%d)", s.maxExtraPortsPerServer)
		}
	}

	// All checks passed — mutate from here on.
	if _, err := s.cache.SetBedrockCrossplay(ctx, serverID, true); err != nil {
		log.Printf("SetBedrockCrossplay: SetBedrockCrossplay %q: %v", serverID, err)
		return status.Error(codes.Internal, "internal error")
	}
	if portExists {
		return nil
	}
	slot, err := s.nextFreeSlot(ctx, serverID)
	if err != nil {
		log.Printf("SetBedrockCrossplay: nextFreeSlot %q: %v", serverID, err)
		return status.Error(codes.Internal, "internal error")
	}
	if err := s.cache.AddServerPort(ctx, store.ServerPort{
		ServerID: serverID, Slot: slot, Proto: bedrockPortProto, ContainerPort: bedrockPort, Label: bedrockPortLabel,
	}); err != nil {
		log.Printf("SetBedrockCrossplay: AddServerPort %q: %v", serverID, err)
		return status.Error(codes.Internal, "internal error")
	}
	return nil
}

// bedrockDisable clears the flag and removes the 19132/udp port if present.
// Idempotent, and deliberately NOT plan-gated: turning crossplay off must always
// be possible (e.g. after a downgrade), mirroring RemoveServerPort.
func (s *Service) bedrockDisable(ctx context.Context, serverID string) error {
	if _, err := s.cache.SetBedrockCrossplay(ctx, serverID, false); err != nil {
		log.Printf("SetBedrockCrossplay: SetBedrockCrossplay %q: %v", serverID, err)
		return status.Error(codes.Internal, "internal error")
	}
	ports, err := s.cache.ListServerPorts(ctx, serverID)
	if err != nil {
		log.Printf("SetBedrockCrossplay: ListServerPorts %q: %v", serverID, err)
		return status.Error(codes.Internal, "internal error")
	}
	for _, p := range ports {
		if p.Proto == bedrockPortProto && p.ContainerPort == bedrockPort {
			if _, err := s.cache.DeleteServerPort(ctx, serverID, p.Slot); err != nil {
				log.Printf("SetBedrockCrossplay: DeleteServerPort %q slot %d: %v", serverID, p.Slot, err)
				return status.Error(codes.Internal, "internal error")
			}
			break // slots are unique; only one 19132/udp entry can exist
		}
	}
	return nil
}
