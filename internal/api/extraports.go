package api

import (
	"context"
	"log"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// AddServerPort adds an extra host port to a paid-plan server (flat or metered,
// ADR-0055; free is refused). On metered the port answers only while the server
// is awake — traffic on it never wakes a sleeping server. The host port is
// derived (provision.ExtraHostPort), not stored. Applies on next start/restart
// via EnsureCurrent (on every node, incl. remote agents).
func (s *Service) AddServerPort(ctx context.Context, r *pb.AddServerPortRequest) (*pb.Server, error) {
	if r.Proto != "tcp" && r.Proto != "udp" {
		return nil, status.Error(codes.InvalidArgument, `proto must be "tcp" or "udp"`)
	}
	if r.ContainerPort < 1 || r.ContainerPort > 65535 {
		return nil, status.Error(codes.InvalidArgument, "container_port must be 1..65535")
	}
	if r.ContainerPort == 25565 || r.ContainerPort == 25575 {
		return nil, status.Error(codes.InvalidArgument, "container port 25565 and 25575 are reserved (game/RCON)")
	}
	if len([]rune(r.Label)) > 40 {
		return nil, status.Error(codes.InvalidArgument, "label too long (max 40)")
	}
	var updated store.Server
	err := s.ctl.WithServerLock(r.Id, func() error {
		srv, err := s.ownServer(ctx, r.Id)
		if err != nil {
			return err
		}
		// Plan gate (ADR-0055): an allowlist, not a blocklist. Extra ports are a
		// paid-plan primitive — a public binding sits past the DDoS edge — so
		// anything that isn't flat or metered is refused by default (free, or an
		// unrecognized/future plan value), rather than silently admitted because
		// it merely isn't "free" (branch-review Finding 7a, 2026-07-28). Metered
		// is allowed — the port is simply closed while the server sleeps
		// (Hibernate stops the container), and the panel shows that state rather
		// than promising availability. Traffic on an extra port still cannot wake
		// a server; the wake-dependent paths (Bedrock crossplay, external backend
		// port) therefore stay flat-only in their own RPCs.
		if srv.Plan != "flat" && srv.Plan != "metered" {
			return status.Error(codes.FailedPrecondition, "extra ports need a paid plan")
		}
		// Email-verification gate for metered (ADR-0020 layer 2), same closure and
		// same emailVerifyRequired condition as StartServer: on flat the payment is
		// itself the signal, on metered a throwaway account would otherwise open a
		// public UDP binding for free.
		if srv.Plan == "metered" && s.emailVerifyRequired {
			ok, verr := s.auth.EmailVerified(ctx, srv.AccountID)
			if verr != nil {
				log.Printf("AddServerPort email-verified %q: %v", r.Id, verr)
				return status.Error(codes.Internal, "internal error")
			}
			if !ok {
				return status.Error(codes.FailedPrecondition, "verify your email to add ports")
			}
		}
		n, err := s.cache.CountServerPorts(ctx, r.Id)
		if err != nil {
			log.Printf("AddServerPort count %q: %v", r.Id, err)
			return status.Error(codes.Internal, "internal error")
		}
		if s.maxExtraPortsPerServer > 0 && int(n) >= s.maxExtraPortsPerServer {
			return status.Errorf(codes.FailedPrecondition, "extra port limit reached (%d)", s.maxExtraPortsPerServer)
		}
		slot, err := s.nextFreeSlot(ctx, r.Id)
		if err != nil {
			return status.Error(codes.Internal, "internal error")
		}
		if err := s.cache.AddServerPort(ctx, store.ServerPort{
			ServerID: r.Id, Slot: slot, Proto: r.Proto, ContainerPort: int(r.ContainerPort), Label: r.Label,
		}); err != nil {
			log.Printf("AddServerPort %q: %v", r.Id, err)
			return status.Error(codes.Internal, "internal error")
		}
		updated, _ = s.cache.GetServer(ctx, r.Id) // re-read with ports hydrated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.toPB(ctx, updated), nil
}

// RemoveServerPort deletes the extra port at the given slot.
func (s *Service) RemoveServerPort(ctx context.Context, r *pb.RemoveServerPortRequest) (*pb.Server, error) {
	var updated store.Server
	err := s.ctl.WithServerLock(r.Id, func() error {
		srv, err := s.ownServer(ctx, r.Id)
		if err != nil {
			return err
		}
		if _, derr := s.cache.DeleteServerPort(ctx, r.Id, int(r.Slot)); derr != nil {
			log.Printf("RemoveServerPort %q slot %d: %v", r.Id, r.Slot, derr)
			return status.Error(codes.Internal, "internal error")
		}
		_ = srv
		updated, _ = s.cache.GetServer(ctx, r.Id)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.toPB(ctx, updated), nil
}

// nextFreeSlot returns the smallest slot index not already used by the server.
func (s *Service) nextFreeSlot(ctx context.Context, id string) (int, error) {
	ports, err := s.cache.ListServerPorts(ctx, id)
	if err != nil {
		return 0, err
	}
	used := map[int]bool{}
	for _, p := range ports {
		used[p.Slot] = true
	}
	for slot := 0; ; slot++ {
		if !used[slot] {
			return slot, nil
		}
	}
}
