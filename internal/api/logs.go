package api

import (
	"context"
	"time"

	pb "mchost/internal/genpb/controlplane/v1"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GetServerLogs returns a tail of the server's container console output (docker
// logs). Read-only: it does not meter, wake, or gate on running state — docker
// logs work on a stopped/crashed container, which is the whole point for debugging.
func (s *Service) GetServerLogs(ctx context.Context, r *pb.GetServerLogsRequest) (*pb.GetServerLogsResponse, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err // unauth → PermissionDenied; foreign → NotFound (masked)
	}
	lines, cursor, missing, err := s.router.ServerLogs(ctx, r.Id, sanitizeCursor(r.Cursor), clampTail(int(r.Tail)))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "logs: %v", err)
	}
	return &pb.GetServerLogsResponse{Lines: lines, Cursor: cursor, ContainerMissing: missing}, nil
}

// sanitizeCursor keeps a valid RFC3339Nano timestamp or "" (treated as first load).
// The cursor is client-supplied and flows into docker's --since; rejecting garbage
// keeps that boundary clean.
func sanitizeCursor(c string) string {
	if c == "" {
		return ""
	}
	if _, err := time.Parse(time.RFC3339Nano, c); err != nil {
		return ""
	}
	return c
}

func clampTail(t int) int {
	if t <= 0 || t > 2000 {
		return 500
	}
	return t
}
