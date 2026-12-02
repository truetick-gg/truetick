package api

import (
	"context"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// SetWakeOnJoin toggles join-triggered wake for a server (owner-gated).
// Manual starts (panel/API/CLI) are never affected: the flag gates only the
// edge join path (proxy fast-kick + the waker-closure sentinel). Audited.
func (s *Service) SetWakeOnJoin(ctx context.Context, r *pb.SetWakeOnJoinRequest) (*pb.Server, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}
	updated, err := s.cache.SetWakeOnJoin(ctx, r.Id, r.Enabled)
	if err != nil {
		log.Printf("SetWakeOnJoin: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	detail := "disabled"
	if r.Enabled {
		detail = "enabled"
	}
	s.recordAudit(ctx, r.Id, "settings.wake_on_join", detail)
	return s.toPB(ctx, updated), nil
}
