package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// guildBindingPB converts a store.GuildBinding to its protobuf representation.
func guildBindingPB(b store.GuildBinding) *pb.GuildBinding {
	return &pb.GuildBinding{
		ServerId:         b.ServerID,
		GuildId:          b.GuildID,
		AccountId:        b.AccountID,
		BridgeChannelId:  b.BridgeChannelID,
		WhitelistRoleIds: b.WhitelistRoleIDs,
		Broken:           b.Broken,
		Hostname:         b.Hostname,
	}
}

// BindGuildServer is the bot-facing /setup owner path (Discord community bot
// epic): resolve the calling Discord user to an account via the control
// plane's own link table (never trust r.DiscordUserId as an ownership claim
// by itself), verify that account owns server_id, and upsert the binding.
func (s *Service) BindGuildServer(ctx context.Context, r *pb.BindGuildServerRequest) (*pb.BindGuildServerResponse, error) {
	if r.DiscordUserId == "" || r.ServerId == "" || r.GuildId == "" {
		return nil, status.Error(codes.InvalidArgument, "discord_user_id, server_id, guild_id required")
	}
	acc, err := s.discord.ResolveDiscordAccount(ctx, r.DiscordUserId)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, store.ErrInvalidLinkCode) {
		return nil, status.Error(codes.FailedPrecondition, "discord account not linked. Use /link first")
	}
	if err != nil {
		log.Printf("BindGuildServer: resolve %q: %v", r.DiscordUserId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	srv, ok := s.cache.GetServer(ctx, r.ServerId)
	if !ok || srv.AccountID != acc {
		return nil, status.Error(codes.PermissionDenied, "server not found or not owned by this account")
	}
	b := store.GuildBinding{
		ServerID:         r.ServerId,
		GuildID:          r.GuildId,
		AccountID:        acc,
		BridgeChannelID:  r.BridgeChannelId,
		WhitelistRoleIDs: r.WhitelistRoleIds,
		CreatedBy:        r.DiscordUserId,
	}
	if err := s.discord.UpsertGuildBinding(ctx, b); err != nil {
		log.Printf("BindGuildServer: upsert %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	got, err := s.discord.GetGuildBinding(ctx, r.ServerId)
	if err != nil {
		log.Printf("BindGuildServer: get %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.BindGuildServerResponse{Binding: guildBindingPB(got)}, nil
}

// RedeemGuildLinkCode is the bot-facing delegation path: the code (minted by
// CreateGuildLinkCode from the panel) already carries the server+account
// pair, so redeeming it just needs a valid discord_user_id to stamp as
// created_by. Reuses the same per-Discord-user redeem rate limiter as
// RedeemDiscordLinkCode (discord.go) — bearer link codes are guessable.
func (s *Service) RedeemGuildLinkCode(ctx context.Context, r *pb.RedeemGuildLinkCodeRequest) (*pb.RedeemGuildLinkCodeResponse, error) {
	if r.DiscordUserId == "" || r.Code == "" || r.GuildId == "" {
		return nil, status.Error(codes.InvalidArgument, "discord_user_id, code, guild_id required")
	}
	lim := s.redeemLimiter()
	limit, window := s.redeemLimits()
	now := time.Now()
	if !lim.allow(r.DiscordUserId, limit, now) {
		return nil, status.Error(codes.ResourceExhausted, "too many attempts, try later")
	}
	serverID, accountID, err := s.discord.RedeemGuildLinkCode(ctx, r.Code)
	switch {
	case errors.Is(err, store.ErrInvalidLinkCode):
		lim.recordFailure(r.DiscordUserId, window, now)
		return nil, status.Error(codes.NotFound, "invalid or expired code")
	case err != nil:
		log.Printf("RedeemGuildLinkCode: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	b := store.GuildBinding{
		ServerID:  serverID,
		GuildID:   r.GuildId,
		AccountID: accountID,
		CreatedBy: r.DiscordUserId,
	}
	if err := s.discord.UpsertGuildBinding(ctx, b); err != nil {
		log.Printf("RedeemGuildLinkCode: upsert %q: %v", serverID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	got, err := s.discord.GetGuildBinding(ctx, serverID)
	if err != nil {
		log.Printf("RedeemGuildLinkCode: get %q: %v", serverID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	lim.clear(r.DiscordUserId)
	return &pb.RedeemGuildLinkCodeResponse{Binding: guildBindingPB(got)}, nil
}

// CreateGuildLinkCode is the panel-facing /setup delegation path: the owner
// mints a short-lived code in the dashboard and pastes it into the bot's
// /setup command, which redeems it via RedeemGuildLinkCode above.
func (s *Service) CreateGuildLinkCode(ctx context.Context, r *pb.CreateGuildLinkCodeRequest) (*pb.CreateGuildLinkCodeResponse, error) {
	if r.AccountId == "" || r.ServerId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id and server_id required")
	}
	caller, err := requireCaller(ctx)
	if err != nil {
		return nil, err
	}
	if caller != r.AccountId {
		return nil, status.Error(codes.PermissionDenied, "account mismatch")
	}
	// ownServer masks a foreign/missing server_id as NotFound (anti-IDOR: no
	// cross-tenant existence leak) — same convention as SetBedrockCrossplay.
	// caller == r.AccountId is already asserted above, so its membership check
	// is equivalent to scoping by r.AccountId.
	if _, err := s.ownServer(ctx, r.ServerId); err != nil {
		return nil, err
	}
	code, err := genLinkCode(rand.Reader)
	if err != nil {
		log.Printf("CreateGuildLinkCode: genLinkCode: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if err := s.discord.CreateGuildLinkCode(ctx, code, r.ServerId, r.AccountId, time.Now().Add(linkCodeTTL)); err != nil {
		log.Printf("CreateGuildLinkCode: %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.CreateGuildLinkCodeResponse{Code: code, ExpiresInSeconds: int64(linkCodeTTL / time.Second)}, nil
}

// GetServerGuildBinding is the panel-facing read of a server's guild binding.
// Ownership is checked against the live cache via ownServer (not just the
// stored binding's account_id) so a caller can never see a binding for a
// server_id it doesn't currently own (account-scoping — CLAUDE.md hard rule
// 7); a foreign/missing server_id is masked as NotFound (anti-IDOR).
func (s *Service) GetServerGuildBinding(ctx context.Context, r *pb.GetServerGuildBindingRequest) (*pb.GetServerGuildBindingResponse, error) {
	if r.AccountId == "" || r.ServerId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id and server_id required")
	}
	caller, err := requireCaller(ctx)
	if err != nil {
		return nil, err
	}
	if caller != r.AccountId {
		return nil, status.Error(codes.PermissionDenied, "account mismatch")
	}
	if _, err := s.ownServer(ctx, r.ServerId); err != nil {
		return nil, err
	}
	b, err := s.discord.GetGuildBinding(ctx, r.ServerId)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return &pb.GetServerGuildBindingResponse{Bound: false}, nil
	case errors.Is(err, store.ErrGuildBindingStale):
		// A stale binding (server changed owner since /setup) is invisible to
		// the new owner's panel — it isn't theirs to see or manage.
		return &pb.GetServerGuildBindingResponse{Bound: false}, nil
	case err != nil:
		log.Printf("GetServerGuildBinding: %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.GetServerGuildBindingResponse{Bound: true, Binding: guildBindingPB(b)}, nil
}

// UnbindGuildServer is the panel-facing removal of a server's guild binding.
// DeleteGuildBinding itself is account-scoped (WHERE server_id AND
// account_id), which stops a foreign ACCOUNT — but ADR-0077 put a role inside
// the account, "limited", that must not reach every server the account owns.
// DeleteGuildBinding's account_id filter says nothing about that: it happily
// deletes a binding for a server_id the caller's account owns but the caller
// themselves has no server_members row for. ownServer below is what actually
// enforces the per-server boundary — same as its siblings CreateGuildLinkCode
// and GetServerGuildBinding above.
func (s *Service) UnbindGuildServer(ctx context.Context, r *pb.UnbindGuildServerRequest) (*pb.UnbindGuildServerResponse, error) {
	if r.AccountId == "" || r.ServerId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id and server_id required")
	}
	caller, err := requireCaller(ctx)
	if err != nil {
		return nil, err
	}
	if caller != r.AccountId {
		return nil, status.Error(codes.PermissionDenied, "account mismatch")
	}
	if _, err := s.ownServer(ctx, r.ServerId); err != nil {
		return nil, err
	}
	n, err := s.discord.DeleteGuildBinding(ctx, r.ServerId, r.AccountId)
	if err != nil {
		log.Printf("UnbindGuildServer: %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if n == 0 {
		return nil, status.Error(codes.NotFound, "binding not found")
	}
	return &pb.UnbindGuildServerResponse{}, nil
}

// GetGuildBindings is the bot-facing read of every binding for a guild (e.g.
// to populate /whitelist's server autocomplete). Guild-scoped, not
// account-scoped — the guild_id itself is the authorization boundary the
// Discord bot already enforces (only members of that guild can invoke it).
// Stale rows are already filtered out at the store/SQL level.
func (s *Service) GetGuildBindings(ctx context.Context, r *pb.GetGuildBindingsRequest) (*pb.GetGuildBindingsResponse, error) {
	if r.GuildId == "" {
		return nil, status.Error(codes.InvalidArgument, "guild_id required")
	}
	rows, err := s.discord.ListGuildBindings(ctx, r.GuildId)
	if err != nil {
		log.Printf("GetGuildBindings: %q: %v", r.GuildId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.GetGuildBindingsResponse{}
	for _, b := range rows {
		out.Bindings = append(out.Bindings, guildBindingPB(b))
	}
	return out, nil
}

// ListBridgeBindings returns every non-broken binding with a bridge channel
// configured — the set the bridge manager keeps a chat-relay follower
// running for. Stale rows are already filtered out at the store/SQL level.
func (s *Service) ListBridgeBindings(ctx context.Context, _ *pb.ListBridgeBindingsRequest) (*pb.ListBridgeBindingsResponse, error) {
	rows, err := s.discord.ListBridgeBindings(ctx)
	if err != nil {
		log.Printf("ListBridgeBindings: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListBridgeBindingsResponse{}
	for _, b := range rows {
		out.Bindings = append(out.Bindings, guildBindingPB(b))
	}
	return out, nil
}

// MarkGuildBindingBroken flags a binding as broken (e.g. the bridge follower
// can no longer reach the server) and notifies the owning account via the
// same outbox the Discord bot polls (ListPendingNotifications). A missing
// binding is a no-op — nothing to mark or notify.
func (s *Service) MarkGuildBindingBroken(ctx context.Context, r *pb.MarkGuildBindingBrokenRequest) (*pb.MarkGuildBindingBrokenResponse, error) {
	if r.ServerId == "" {
		return nil, status.Error(codes.InvalidArgument, "server_id required")
	}
	b, err := s.discord.GetGuildBinding(ctx, r.ServerId)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return &pb.MarkGuildBindingBrokenResponse{}, nil
	case err != nil && !errors.Is(err, store.ErrGuildBindingStale):
		// A stale binding (err == ErrGuildBindingStale) still carries the
		// binding data — fall through and mark it anyway.
		log.Printf("MarkGuildBindingBroken: get %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if err := s.discord.MarkGuildBindingBroken(ctx, r.ServerId); err != nil {
		log.Printf("MarkGuildBindingBroken: mark %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if err := s.discord.InsertNotification(ctx, store.Notification{
		AccountID: b.AccountID,
		Kind:      "guild_binding_broken",
		ServerID:  b.ServerID,
		DedupKey:  "guild_broken:" + b.ServerID,
		Payload:   map[string]string{"hostname": b.Hostname, "guild_id": b.GuildID},
	}); err != nil {
		log.Printf("MarkGuildBindingBroken: notify %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.MarkGuildBindingBrokenResponse{}, nil
}

// ---- Task 4: in-game operations over cluster RCON (UpdateWhitelist, SendChatMessage) ----

// nickRe is Mojang's own username rule: 3-16 chars, ASCII letters/digits/underscore.
var nickRe = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)

// validNick reports whether nick is a syntactically valid Minecraft username.
func validNick(nick string) bool {
	return nickRe.MatchString(nick)
}

// tellrawPart is one JSON element of a Minecraft /tellraw text-component
// array. This is a struct (ordered fields), not a map: json.Marshal of a
// map[string]string sorts keys alphabetically ("color" before "text"), which
// would not match the fixed wire format Minecraft/tests expect.
type tellrawPart struct {
	Text  string `json:"text"`
	Color string `json:"color"`
}

// tellrawCmd builds the /tellraw command that relays one Discord chat
// message into the Minecraft server's chat as a colored, "[D] "-prefixed
// line. author and text are expected to already be sanitized (sanitizeAuthor
// / sanitizeChatText) — json.Marshal itself neutralizes any quote/brace
// injection attempt in either by escaping it as inert JSON string data, so a
// hostile Discord message can never inject a new array element or otherwise
// break out of its `text` field.
func tellrawCmd(author, text string) string {
	parts := []tellrawPart{
		{Text: "[D] ", Color: "gray"},
		{Text: author + ": ", Color: "aqua"},
		{Text: text, Color: "white"},
	}
	b, _ := json.Marshal(parts) // marshal of a fixed struct slice cannot fail
	return "tellraw @a " + string(b)
}

// sanitizeText strips control characters (replacing each with a space),
// collapses whitespace runs to a single space, and truncates to maxRunes.
// Shared by sanitizeChatText (256) and sanitizeAuthor (32).
func sanitizeText(s string, maxRunes int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxRunes {
		s = string(r[:maxRunes])
	}
	return s
}

// sanitizeChatText cleans a Discord message body before it becomes /tellraw
// text: strips control characters, collapses whitespace, caps at 256 runes.
func sanitizeChatText(s string) string { return sanitizeText(s, 256) }

// sanitizeAuthor applies the same cleanup as sanitizeChatText but caps at 32
// runes — Discord display names can run far longer than a tellraw line
// should dedicate to an author tag.
func sanitizeAuthor(s string) string { return sanitizeText(s, 32) }

// guildOpBinding is the shared gate for the bot's in-game operations
// (UpdateWhitelist, SendChatMessage): loads the binding for serverID and
// enforces that it exists, is usable, and — when guildID != "" — belongs to
// the calling guild.
//
// Error mapping:
//   - no binding                                             → NotFound
//   - guildID != "" and binding.GuildID != guildID            → PermissionDenied
//   - binding.Broken, or stale (owner changed since /setup —  → FailedPrecondition
//     store.ErrGuildBindingStale) — a stale binding is just as
//     unusable as an explicitly-broken one until re-/setup.
func (s *Service) guildOpBinding(ctx context.Context, serverID, guildID string) (store.GuildBinding, error) {
	b, err := s.discord.GetGuildBinding(ctx, serverID)
	stale := errors.Is(err, store.ErrGuildBindingStale)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return store.GuildBinding{}, status.Error(codes.NotFound, "no guild binding for this server")
	case err != nil && !stale:
		log.Printf("guildOpBinding: get %q: %v", serverID, err)
		return store.GuildBinding{}, status.Error(codes.Internal, "internal error")
	}
	if guildID != "" && b.GuildID != guildID {
		return store.GuildBinding{}, status.Error(codes.PermissionDenied, "this server is bound to a different guild")
	}
	if stale || b.Broken {
		return store.GuildBinding{}, status.Error(codes.FailedPrecondition, "guild binding is broken — re-run /setup")
	}
	return b, nil
}

// UpdateWhitelist is the bot-facing /whitelist add|remove command: validates
// the nick/action, gates on the guild binding, requires the server to be
// awake (RCON only reaches a running container), then runs
// `whitelist <action> <nick>` over RCON and passes the raw reply back to the
// bot for display.
func (s *Service) UpdateWhitelist(ctx context.Context, r *pb.UpdateWhitelistRequest) (*pb.UpdateWhitelistResponse, error) {
	if !validNick(r.Nick) {
		return nil, status.Error(codes.InvalidArgument, "invalid Minecraft nickname")
	}
	if r.Action != "add" && r.Action != "remove" {
		return nil, status.Error(codes.InvalidArgument, `action must be "add" or "remove"`)
	}
	if _, err := s.guildOpBinding(ctx, r.ServerId, r.GuildId); err != nil {
		return nil, err
	}
	srv, ok := s.cache.GetServer(ctx, r.ServerId)
	if !ok || srv.State != "running" {
		return nil, status.Error(codes.FailedPrecondition, "server is sleeping — whitelist works while it's awake")
	}
	out, err := s.router.RunCommand(ctx, r.ServerId, "whitelist "+r.Action+" "+r.Nick)
	if err != nil {
		log.Printf("UpdateWhitelist: RunCommand %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.UpdateWhitelistResponse{Output: out}, nil
}

// SendChatMessage relays one Discord chat message into the bound server's
// game chat via RCON /tellraw. Unlike UpdateWhitelist there is no guild_id to
// check here (the bridge follower already resolved the binding when it
// started following the channel), so a missing/unusable binding — same as a
// binding with no bridge channel configured — is reported as
// FailedPrecondition rather than NotFound: from the follower's perspective
// this is a transient "can't relay right now" state, not a caller error
// about an unknown id.
func (s *Service) SendChatMessage(ctx context.Context, r *pb.SendChatMessageRequest) (*pb.SendChatMessageResponse, error) {
	b, err := s.guildOpBinding(ctx, r.ServerId, "")
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, status.Error(codes.FailedPrecondition, "no chat bridge configured for this server")
		}
		return nil, err
	}
	if b.BridgeChannelID == "" {
		return nil, status.Error(codes.FailedPrecondition, "no chat bridge configured for this server")
	}
	srv, ok := s.cache.GetServer(ctx, r.ServerId)
	if !ok || srv.State != "running" {
		return nil, status.Error(codes.FailedPrecondition, "server is sleeping")
	}
	cmd := tellrawCmd(sanitizeAuthor(r.Author), sanitizeChatText(r.Text))
	if _, err := s.router.RunCommand(ctx, r.ServerId, cmd); err != nil {
		log.Printf("SendChatMessage: RunCommand %q: %v", r.ServerId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.SendChatMessageResponse{}, nil
}
