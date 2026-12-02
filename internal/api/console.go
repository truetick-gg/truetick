package api

import (
	"context"
	"log"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/mccmd"
)

// isLifecycleCommand reports whether cmd is a stop/restart that must go through
// the lifecycle, not raw RCON: leading slashes and "namespace:" prefixes
// (minecraft:stop, bukkit:restart, …) never bypass the gate (L-5), nor does
// "execute … run stop". Shared with the assistant's run_command (mccmd).
func isLifecycleCommand(cmd string) bool { return mccmd.Lifecycle(cmd) }

func (s *Service) RunCommand(ctx context.Context, r *pb.RunCommandRequest) (*pb.RunCommandResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	cmd := strings.TrimSpace(r.Command)
	if cmd == "" {
		return nil, status.Error(codes.InvalidArgument, "command required")
	}
	// One command per call. Console delivery is `echo "$@" > fifo`, so an
	// embedded newline would push a SECOND command through — past the
	// lifecycle gate below, which only ever inspects the first verb.
	if strings.ContainsAny(cmd, "\r\n") {
		return nil, status.Error(codes.InvalidArgument, "one command per line")
	}
	if isLifecycleCommand(cmd) {
		return nil, status.Error(codes.InvalidArgument, "use the Stop button: RCON stop bypasses lifecycle")
	}
	if srv.State != "running" {
		return nil, status.Error(codes.FailedPrecondition, "start the server first")
	}
	// prefer_console is opt-in (see the proto comment): only the panel sets it.
	// Every other caller — SDK/CLI/MCP, the paid ttk_ "console" scope — keeps the
	// synchronous RCON reply it was promised; the console path returns an EMPTY
	// output by design and would silently break them otherwise.
	if r.PreferConsole {
		out, delivery, err := s.router.RunConsoleCommand(ctx, r.Id, cmd)
		if err != nil {
			log.Printf("RunCommand: %q: %v", r.Id, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		return &pb.RunCommandResponse{Output: out, Delivery: delivery}, nil
	}
	out, err := s.router.RunCommand(ctx, r.Id, cmd)
	if err != nil {
		log.Printf("RunCommand: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.RunCommandResponse{Output: out, Delivery: "rcon"}, nil
}
