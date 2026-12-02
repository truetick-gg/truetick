package api

import (
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// StreamServerLogs is the bot-facing server-streaming RPC that backs the
// Discord chat bridge's log follower (it parses join/leave/chat lines out of
// the stream to relay into Discord). Unlike SSELogHandler (HTTP, per-account
// ttk_ keys, panel-facing) this RPC is reached only over the internal trusted
// gRPC server (gsrv) via the shared service key — see APIKeyStreamInterceptor
// in auth.go for why a stream-specific interceptor was required in the first
// place (gRPC never runs a UnaryServerInterceptor for streaming calls, so
// without it this RPC would be unauthenticated).
//
// Authorization: the guild binding IS the authorization, same as
// SendChatMessage — there is no guild_id to check here (the bridge manager
// already resolved the binding when it started following the channel). A
// missing/broken/stale binding is reported as FailedPrecondition (not
// NotFound) for the same reason SendChatMessage does: from the follower's
// perspective this is a transient "can't stream right now" state, not a
// caller error about an unknown id. A binding with no bridge channel
// configured must ALSO not stream logs — the bridge channel is what makes
// this server the follower's business at all, not bare server ownership.
func (s *Service) StreamServerLogs(r *pb.StreamServerLogsRequest, stream pb.ControlPlane_StreamServerLogsServer) error {
	ctx := stream.Context()

	b, err := s.guildOpBinding(ctx, r.ServerId, "")
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return status.Error(codes.FailedPrecondition, "no chat bridge configured for this server")
		}
		return err
	}
	if b.BridgeChannelID == "" {
		return status.Error(codes.FailedPrecondition, "no chat bridge configured for this server")
	}

	lines, cursor, missing, err := s.router.ServerLogs(ctx, r.ServerId, "", int(r.Tail))
	if err != nil {
		return status.Error(codes.Internal, "logs unavailable")
	}
	if len(lines) > 0 || missing {
		if err := stream.Send(&pb.LogChunk{Lines: lines, ContainerMissing: missing}); err != nil {
			return err
		}
	}
	if missing {
		return nil
	}

	poll := s.ssePollInterval
	if poll <= 0 {
		poll = time.Second
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if srv, ok := s.cache.GetServer(ctx, r.ServerId); !ok || srv.State != "running" {
				return nil // sleeping/stopped: follower re-dials after wake
			}
			lines, cursor, missing, err = s.router.ServerLogs(ctx, r.ServerId, cursor, 0)
			if err != nil {
				return status.Error(codes.Internal, "logs unavailable")
			}
			if len(lines) > 0 || missing {
				if err := stream.Send(&pb.LogChunk{Lines: lines, ContainerMissing: missing}); err != nil {
					return err
				}
			}
			if missing {
				return nil
			}
		}
	}
}
