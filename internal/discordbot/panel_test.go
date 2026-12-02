package discordbot

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// stubCP is a configurable CP for guard/routing tests. Unset funcs panic if
// called, so each test wires only what it exercises.
type stubCP struct {
	resolve func(uid string) (string, error)
	servers func(acc string) ([]*pb.Server, error)
}

func (s *stubCP) ResolveAccount(_ context.Context, uid string) (string, error) { return s.resolve(uid) }
func (s *stubCP) ListServers(_ context.Context, acc string) ([]*pb.Server, error) {
	return s.servers(acc)
}

// remaining CP methods unused here:
func (s *stubCP) GetServerMetrics(context.Context, string, string) (*pb.ServerMetrics, error) {
	return nil, nil
}
func (s *stubCP) StartServer(context.Context, string, string) (*pb.Server, error)   { return nil, nil }
func (s *stubCP) StopServer(context.Context, string, string) (*pb.Server, error)    { return nil, nil }
func (s *stubCP) RestartServer(context.Context, string, string) (*pb.Server, error) { return nil, nil }
func (s *stubCP) GetWallet(context.Context, string) (*pb.Wallet, error)             { return nil, nil }
func (s *stubCP) ListLedger(context.Context, string, int32) ([]*pb.LedgerEntry, error) {
	return nil, nil
}
func (s *stubCP) RedeemLinkCode(context.Context, string, string) (string, error) { return "", nil }
func (s *stubCP) Unlink(context.Context, string) error                           { return nil }
func (s *stubCP) ListPending(context.Context, int32) ([]*pb.Notification, error) { return nil, nil }
func (s *stubCP) MarkDelivered(context.Context, []int64) error                   { return nil }

func (s *stubCP) BindGuildServer(context.Context, string, string, string, string, []string) (*pb.GuildBinding, error) {
	return nil, nil
}
func (s *stubCP) RedeemGuildCode(context.Context, string, string, string) (*pb.GuildBinding, error) {
	return nil, nil
}
func (s *stubCP) GetGuildBindings(context.Context, string) ([]*pb.GuildBinding, error) {
	return nil, nil
}
func (s *stubCP) ListBridgeBindings(context.Context) ([]*pb.GuildBinding, error) { return nil, nil }
func (s *stubCP) UnbindGuildServer(context.Context, string, string) error        { return nil }
func (s *stubCP) MarkBindingBroken(context.Context, string) error                { return nil }
func (s *stubCP) UpdateWhitelist(context.Context, string, string, string, string) (string, error) {
	return "", nil
}
func (s *stubCP) SendChatMessage(context.Context, string, string, string) error { return nil }
func (s *stubCP) StreamServerLogs(context.Context, string, int32) (LogStream, error) {
	return nil, nil
}

func TestAuthorizeComponentOwned(t *testing.T) {
	cp := &stubCP{
		resolve: func(string) (string, error) { return "acc1", nil },
		servers: func(string) ([]*pb.Server, error) {
			return []*pb.Server{{Id: "s1", Hostname: "demo"}}, nil
		},
	}
	acc, srv, err := authorizeComponent(context.Background(), cp, "u1", "s1")
	if err != nil || acc != "acc1" || srv == nil || srv.Id != "s1" {
		t.Fatalf("owned server should authorize: acc=%q srv=%v err=%v", acc, srv, err)
	}
}

func TestAuthorizeComponentNotOwned(t *testing.T) {
	cp := &stubCP{
		resolve: func(string) (string, error) { return "acc1", nil },
		servers: func(string) ([]*pb.Server, error) {
			return []*pb.Server{{Id: "s1"}}, nil
		},
	}
	_, srv, err := authorizeComponent(context.Background(), cp, "u1", "OTHER")
	if !errors.Is(err, errNotOwned) || srv != nil {
		t.Fatalf("foreign server must be rejected, got srv=%v err=%v", srv, err)
	}
}

func TestAuthorizeComponentNotLinked(t *testing.T) {
	cp := &stubCP{
		resolve: func(string) (string, error) { return "", status.Error(codes.NotFound, "no link") },
		servers: func(string) ([]*pb.Server, error) { return nil, nil },
	}
	_, _, err := authorizeComponent(context.Background(), cp, "u1", "s1")
	if status.Code(err) != codes.NotFound {
		t.Fatalf("unlinked user should surface NotFound, got %v", err)
	}
}

func TestPickByID(t *testing.T) {
	servers := []*pb.Server{{Id: "a"}, {Id: "b"}}
	if pickByID(servers, "b") == nil || pickByID(servers, "b").Id != "b" {
		t.Fatal("pickByID should find b")
	}
	if pickByID(servers, "zzz") != nil {
		t.Fatal("pickByID should return nil for a miss")
	}
}
