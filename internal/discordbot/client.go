package discordbot

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	pb "mchost/internal/genpb/controlplane/v1"
)

// CP is the control-plane surface the bot uses. Implemented by grpcCP over the
// generated client; faked in tests.
// The API verifies the caller via the x-account-id header. The bot only ever acts
// on the linked user's OWN servers (it lists them first, so owner == the resolved
// account), so account-scoped AND server-scoped calls all carry the same resolved
// account. Methods that take an `account` forward it as x-account-id. The bot-only
// RPCs (RedeemLinkCode/ResolveAccount/ListPending/MarkDelivered) are not
// account-gated by the API and carry no account.
type CP interface {
	ListServers(ctx context.Context, accountID string) ([]*pb.Server, error)
	GetServerMetrics(ctx context.Context, account, id string) (*pb.ServerMetrics, error)
	StartServer(ctx context.Context, account, id string) (*pb.Server, error)
	StopServer(ctx context.Context, account, id string) (*pb.Server, error)
	RestartServer(ctx context.Context, account, id string) (*pb.Server, error)
	GetWallet(ctx context.Context, accountID string) (*pb.Wallet, error)
	ListLedger(ctx context.Context, accountID string, limit int32) ([]*pb.LedgerEntry, error)
	RedeemLinkCode(ctx context.Context, discordUserID, code string) (string, error)
	ResolveAccount(ctx context.Context, discordUserID string) (string, error)
	Unlink(ctx context.Context, accountID string) error
	ListPending(ctx context.Context, limit int32) ([]*pb.Notification, error)
	MarkDelivered(ctx context.Context, ids []int64) error

	// Discord community bot (B) — guild bindings, whitelist, chat bridge.
	BindGuildServer(ctx context.Context, discordUserID, serverID, guildID, bridgeChannelID string, roleIDs []string) (*pb.GuildBinding, error)
	RedeemGuildCode(ctx context.Context, code, guildID, discordUserID string) (*pb.GuildBinding, error)
	GetGuildBindings(ctx context.Context, guildID string) ([]*pb.GuildBinding, error)
	ListBridgeBindings(ctx context.Context) ([]*pb.GuildBinding, error)
	UnbindGuildServer(ctx context.Context, accountID, serverID string) error
	MarkBindingBroken(ctx context.Context, serverID string) error
	UpdateWhitelist(ctx context.Context, serverID, guildID, action, nick string) (string, error)
	SendChatMessage(ctx context.Context, serverID, author, text string) error
	StreamServerLogs(ctx context.Context, serverID string, tail int32) (LogStream, error)
}

// LogStream is the bot-facing view of a StreamServerLogs stream.
type LogStream interface {
	Recv() (lines []string, missing bool, err error)
}

// grpcCP attaches the service-auth api key to every call and adapts the
// generated client to CP.
type grpcCP struct {
	c      pb.ControlPlaneClient
	apiKey string
}

// Dial connects to the control-plane gRPC endpoint over an insecure (loopback)
// transport — mirrors how the control-plane's own gateway dials itself. The
// caller closes the returned conn.
func Dial(addr, apiKey string) (CP, *grpc.ClientConn, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, err
	}
	return &grpcCP{c: pb.NewControlPlaneClient(conn), apiKey: apiKey}, conn, nil
}

// ctx attaches the service-auth key (trusted-gateway: the bot resolves the
// account itself and is trusted by the control-plane like the panel).
func (g *grpcCP) ctx(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "x-api-key", g.apiKey)
}

// accCtx attaches the service-auth key AND the asserted caller account
// (x-account-id) so the control-plane can verify ownership of the targeted
// account/server. Used for every account-scoped and server-scoped call.
// x-actor-kind declares that the bot acts for the whole account (like a ttk_
// key), not as a specific user — see internal/api.actorKindAccount. The
// literal "account" is used here rather than importing internal/api because
// discordbot does not otherwise depend on it and adding that dependency for
// one string is not worth the coupling. The wire value is the contract; the
// API-side test in Task 4 pins it.
func (g *grpcCP) accCtx(ctx context.Context, account string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "x-api-key", g.apiKey,
		"x-account-id", account, "x-actor-kind", "account")
}

func (g *grpcCP) ListServers(ctx context.Context, accountID string) ([]*pb.Server, error) {
	r, err := g.c.ListServers(g.accCtx(ctx, accountID), &pb.ListServersRequest{AccountId: accountID})
	if err != nil {
		return nil, err
	}
	return r.Servers, nil
}

func (g *grpcCP) GetServerMetrics(ctx context.Context, account, id string) (*pb.ServerMetrics, error) {
	return g.c.GetServerMetrics(g.accCtx(ctx, account), &pb.GetServerMetricsRequest{Id: id})
}

func (g *grpcCP) StartServer(ctx context.Context, account, id string) (*pb.Server, error) {
	return g.c.StartServer(g.accCtx(ctx, account), &pb.StartServerRequest{Id: id})
}

func (g *grpcCP) StopServer(ctx context.Context, account, id string) (*pb.Server, error) {
	return g.c.StopServer(g.accCtx(ctx, account), &pb.StopServerRequest{Id: id})
}

func (g *grpcCP) RestartServer(ctx context.Context, account, id string) (*pb.Server, error) {
	return g.c.RestartServer(g.accCtx(ctx, account), &pb.RestartServerRequest{Id: id})
}

func (g *grpcCP) GetWallet(ctx context.Context, accountID string) (*pb.Wallet, error) {
	return g.c.GetWallet(g.accCtx(ctx, accountID), &pb.GetWalletRequest{AccountId: accountID})
}

func (g *grpcCP) ListLedger(ctx context.Context, accountID string, limit int32) ([]*pb.LedgerEntry, error) {
	r, err := g.c.ListLedger(g.accCtx(ctx, accountID), &pb.ListLedgerRequest{AccountId: accountID, Limit: limit})
	if err != nil {
		return nil, err
	}
	return r.Entries, nil
}

func (g *grpcCP) RedeemLinkCode(ctx context.Context, user, code string) (string, error) {
	r, err := g.c.RedeemDiscordLinkCode(g.ctx(ctx), &pb.RedeemDiscordLinkCodeRequest{DiscordUserId: user, Code: code})
	if err != nil {
		return "", err
	}
	return r.AccountId, nil
}

func (g *grpcCP) ResolveAccount(ctx context.Context, user string) (string, error) {
	r, err := g.c.ResolveDiscordAccount(g.ctx(ctx), &pb.ResolveDiscordAccountRequest{DiscordUserId: user})
	if err != nil {
		return "", err
	}
	return r.AccountId, nil
}

func (g *grpcCP) Unlink(ctx context.Context, accountID string) error {
	_, err := g.c.UnlinkDiscord(g.accCtx(ctx, accountID), &pb.UnlinkDiscordRequest{AccountId: accountID})
	return err
}

func (g *grpcCP) ListPending(ctx context.Context, limit int32) ([]*pb.Notification, error) {
	r, err := g.c.ListPendingNotifications(g.ctx(ctx), &pb.ListPendingNotificationsRequest{Limit: limit})
	if err != nil {
		return nil, err
	}
	return r.Notifications, nil
}

func (g *grpcCP) MarkDelivered(ctx context.Context, ids []int64) error {
	_, err := g.c.MarkNotificationsDelivered(g.ctx(ctx), &pb.MarkNotificationsDeliveredRequest{Ids: ids})
	return err
}

func (g *grpcCP) BindGuildServer(ctx context.Context, discordUserID, serverID, guildID, bridgeChannelID string, roleIDs []string) (*pb.GuildBinding, error) {
	r, err := g.c.BindGuildServer(g.ctx(ctx), &pb.BindGuildServerRequest{
		DiscordUserId:    discordUserID,
		ServerId:         serverID,
		GuildId:          guildID,
		BridgeChannelId:  bridgeChannelID,
		WhitelistRoleIds: roleIDs,
	})
	if err != nil {
		return nil, err
	}
	return r.Binding, nil
}

func (g *grpcCP) RedeemGuildCode(ctx context.Context, code, guildID, discordUserID string) (*pb.GuildBinding, error) {
	r, err := g.c.RedeemGuildLinkCode(g.ctx(ctx), &pb.RedeemGuildLinkCodeRequest{Code: code, GuildId: guildID, DiscordUserId: discordUserID})
	if err != nil {
		return nil, err
	}
	return r.Binding, nil
}

func (g *grpcCP) GetGuildBindings(ctx context.Context, guildID string) ([]*pb.GuildBinding, error) {
	r, err := g.c.GetGuildBindings(g.ctx(ctx), &pb.GetGuildBindingsRequest{GuildId: guildID})
	if err != nil {
		return nil, err
	}
	return r.Bindings, nil
}

func (g *grpcCP) ListBridgeBindings(ctx context.Context) ([]*pb.GuildBinding, error) {
	r, err := g.c.ListBridgeBindings(g.ctx(ctx), &pb.ListBridgeBindingsRequest{})
	if err != nil {
		return nil, err
	}
	return r.Bindings, nil
}

func (g *grpcCP) UnbindGuildServer(ctx context.Context, accountID, serverID string) error {
	_, err := g.c.UnbindGuildServer(g.accCtx(ctx, accountID), &pb.UnbindGuildServerRequest{AccountId: accountID, ServerId: serverID})
	return err
}

func (g *grpcCP) MarkBindingBroken(ctx context.Context, serverID string) error {
	_, err := g.c.MarkGuildBindingBroken(g.ctx(ctx), &pb.MarkGuildBindingBrokenRequest{ServerId: serverID})
	return err
}

func (g *grpcCP) UpdateWhitelist(ctx context.Context, serverID, guildID, action, nick string) (string, error) {
	r, err := g.c.UpdateWhitelist(g.ctx(ctx), &pb.UpdateWhitelistRequest{ServerId: serverID, GuildId: guildID, Action: action, Nick: nick})
	if err != nil {
		return "", err
	}
	return r.Output, nil
}

func (g *grpcCP) SendChatMessage(ctx context.Context, serverID, author, text string) error {
	_, err := g.c.SendChatMessage(g.ctx(ctx), &pb.SendChatMessageRequest{ServerId: serverID, Author: author, Text: text})
	return err
}

func (g *grpcCP) StreamServerLogs(ctx context.Context, serverID string, tail int32) (LogStream, error) {
	s, err := g.c.StreamServerLogs(g.ctx(ctx), &pb.StreamServerLogsRequest{ServerId: serverID, Tail: tail})
	if err != nil {
		return nil, err
	}
	return grpcLogStream{s: s}, nil
}

// grpcLogStream adapts the generated server-streaming client to LogStream.
type grpcLogStream struct {
	s pb.ControlPlane_StreamServerLogsClient
}

func (g grpcLogStream) Recv() ([]string, bool, error) {
	chunk, err := g.s.Recv()
	if err != nil {
		return nil, false, err
	}
	return chunk.Lines, chunk.ContainerMissing, nil
}
