package api

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// guildCodeEntry is the guild-link-code payload (serverID, accountID) the
// fake stores under a minted code (Task 1: CreateGuildLinkCode/RedeemGuildLinkCode).
type guildCodeEntry struct{ serverID, accountID string }

// The eight Task-1 guild-binding store methods, attached to *fakeDiscord
// (defined in discord_test.go) so the SAME fake used across both files
// satisfies the whole (extended) Discord interface.

func (f *fakeDiscord) UpsertGuildBinding(_ context.Context, b store.GuildBinding) error {
	f.bindings[b.ServerID] = b
	delete(f.stale, b.ServerID) // re-upsert repairs staleness, per the store contract
	return nil
}

func (f *fakeDiscord) GetGuildBinding(_ context.Context, serverID string) (store.GuildBinding, error) {
	b, ok := f.bindings[serverID]
	if !ok {
		return store.GuildBinding{}, pgx.ErrNoRows
	}
	if f.stale[serverID] {
		return b, store.ErrGuildBindingStale
	}
	return b, nil
}

func (f *fakeDiscord) ListGuildBindings(_ context.Context, guildID string) ([]store.GuildBinding, error) {
	var out []store.GuildBinding
	for _, b := range f.bindings {
		if b.GuildID == guildID {
			out = append(out, b)
		}
	}
	return out, nil
}

func (f *fakeDiscord) ListBridgeBindings(_ context.Context) ([]store.GuildBinding, error) {
	var out []store.GuildBinding
	for _, b := range f.bindings {
		out = append(out, b)
	}
	return out, nil
}

func (f *fakeDiscord) DeleteGuildBinding(_ context.Context, serverID, accountID string) (int64, error) {
	b, ok := f.bindings[serverID]
	if !ok || b.AccountID != accountID {
		return 0, nil
	}
	delete(f.bindings, serverID)
	return 1, nil
}

func (f *fakeDiscord) MarkGuildBindingBroken(_ context.Context, serverID string) error {
	b, ok := f.bindings[serverID]
	if !ok {
		return nil // mirrors the store: an UPDATE affecting 0 rows isn't an error
	}
	b.Broken = true
	f.bindings[serverID] = b
	return nil
}

func (f *fakeDiscord) CreateGuildLinkCode(_ context.Context, code, serverID, accountID string, _ time.Time) error {
	f.guildCodes[code] = guildCodeEntry{serverID, accountID}
	return nil
}

func (f *fakeDiscord) RedeemGuildLinkCode(_ context.Context, code string) (string, string, error) {
	e, ok := f.guildCodes[code]
	if !ok {
		return "", "", store.ErrInvalidLinkCode
	}
	delete(f.guildCodes, code)
	return e.serverID, e.accountID, nil
}

// ---- BindGuildServer ----

func TestBindGuildServerUnlinkedDiscordUser(t *testing.T) {
	fd := newFakeDiscord()
	fc := &fakeCache{m: map[string]store.Server{}}
	s := &Service{discord: fd, cache: fc}

	_, err := s.BindGuildServer(context.Background(), &pb.BindGuildServerRequest{
		DiscordUserId: "u1", ServerId: "s1", GuildId: "g1",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for unlinked discord user, got %v", err)
	}
}

func TestBindGuildServerOtherAccountOwnsServer(t *testing.T) {
	fd := newFakeDiscord()
	fd.links["u1"] = "acc1"
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc-other", Hostname: "demo"},
	}}
	s := &Service{discord: fd, cache: fc}

	_, err := s.BindGuildServer(context.Background(), &pb.BindGuildServerRequest{
		DiscordUserId: "u1", ServerId: "s1", GuildId: "g1",
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied for foreign server, got %v", err)
	}
}

func TestBindGuildServerHappyPath(t *testing.T) {
	fd := newFakeDiscord()
	fd.links["u1"] = "acc1"
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1", Hostname: "demo.truetick.gg"},
	}}
	s := &Service{discord: fd, cache: fc}

	resp, err := s.BindGuildServer(context.Background(), &pb.BindGuildServerRequest{
		DiscordUserId: "u1", ServerId: "s1", GuildId: "g1",
		BridgeChannelId: "chan1", WhitelistRoleIds: []string{"r1", "r2"},
	})
	if err != nil {
		t.Fatalf("BindGuildServer: %v", err)
	}
	if resp.Binding == nil || resp.Binding.ServerId != "s1" || resp.Binding.GuildId != "g1" ||
		resp.Binding.AccountId != "acc1" || resp.Binding.BridgeChannelId != "chan1" ||
		len(resp.Binding.WhitelistRoleIds) != 2 {
		t.Fatalf("bad binding in response: %+v", resp.Binding)
	}
	stored, ok := fd.bindings["s1"]
	if !ok || stored.CreatedBy != "u1" {
		t.Fatalf("upsert not recorded: %+v ok=%v", stored, ok)
	}
}

// ---- RedeemGuildLinkCode (guild) ----

func TestRedeemGuildLinkCodeInvalid(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}

	_, err := s.RedeemGuildLinkCode(context.Background(), &pb.RedeemGuildLinkCodeRequest{
		DiscordUserId: "u1", Code: "NOPE-0000", GuildId: "g1",
	})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for bad code, got %v", err)
	}
	// The failure must count against the shared per-Discord-user redeem limiter
	// (same limiter TestRedeemRateLimited exercises for bot-A).
	s.redeemLimit = 1
	_, err = s.RedeemGuildLinkCode(context.Background(), &pb.RedeemGuildLinkCodeRequest{
		DiscordUserId: "u1", Code: "NOPE-0000", GuildId: "g1",
	})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want ResourceExhausted after limit reached, got %v", err)
	}
}

func TestRedeemGuildLinkCodeHappyPath(t *testing.T) {
	fd := newFakeDiscord()
	fd.guildCodes["ABCD-1234"] = guildCodeEntry{serverID: "s1", accountID: "acc1"}
	s := &Service{discord: fd}

	resp, err := s.RedeemGuildLinkCode(context.Background(), &pb.RedeemGuildLinkCodeRequest{
		DiscordUserId: "u1", Code: "ABCD-1234", GuildId: "g1",
	})
	if err != nil {
		t.Fatalf("RedeemGuildLinkCode: %v", err)
	}
	if resp.Binding == nil || resp.Binding.ServerId != "s1" || resp.Binding.AccountId != "acc1" || resp.Binding.GuildId != "g1" {
		t.Fatalf("bad binding in response: %+v", resp.Binding)
	}
	stored, ok := fd.bindings["s1"]
	if !ok || stored.GuildID != "g1" || stored.CreatedBy != "u1" {
		t.Fatalf("upsert not recorded correctly: %+v ok=%v", stored, ok)
	}
}

// ---- CreateGuildLinkCode (panel) ----

func TestCreateGuildLinkCodeCallerMismatch(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}
	ctx := ownerCtx("acc1")

	_, err := s.CreateGuildLinkCode(ctx, &pb.CreateGuildLinkCodeRequest{AccountId: "acc2", ServerId: "s1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied for caller mismatch, got %v", err)
	}
}

func TestCreateGuildLinkCodeForeignServer(t *testing.T) {
	fd := newFakeDiscord()
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc-other"},
	}}
	s := &Service{discord: fd, cache: fc}
	ctx := ownerCtx("acc1")

	// Foreign server_id is masked as NotFound (anti-IDOR convention, ownServer):
	// an authenticated caller from another tenant must not learn the id exists.
	_, err := s.CreateGuildLinkCode(ctx, &pb.CreateGuildLinkCodeRequest{AccountId: "acc1", ServerId: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for foreign server, got %v", err)
	}
	// A genuinely missing server_id is indistinguishable: also NotFound.
	_, err = s.CreateGuildLinkCode(ctx, &pb.CreateGuildLinkCodeRequest{AccountId: "acc1", ServerId: "s-missing"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for missing server, got %v", err)
	}
}

func TestCreateGuildLinkCodeHappyPath(t *testing.T) {
	fd := newFakeDiscord()
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1"},
	}}
	s := &Service{discord: fd, cache: fc}
	ctx := ownerCtx("acc1")

	resp, err := s.CreateGuildLinkCode(ctx, &pb.CreateGuildLinkCodeRequest{AccountId: "acc1", ServerId: "s1"})
	if err != nil {
		t.Fatalf("CreateGuildLinkCode: %v", err)
	}
	if len(resp.Code) != 9 || resp.Code[4] != '-' {
		t.Fatalf("bad code format %q", resp.Code)
	}
	if resp.ExpiresInSeconds != 600 {
		t.Fatalf("want TTL 600s, got %d", resp.ExpiresInSeconds)
	}
	if _, ok := fd.guildCodes[resp.Code]; !ok {
		t.Fatalf("code not recorded in store")
	}
}

// ---- GetServerGuildBinding ----

func TestGetServerGuildBindingCallerMismatch(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}
	ctx := ownerCtx("acc1")

	_, err := s.GetServerGuildBinding(ctx, &pb.GetServerGuildBindingRequest{AccountId: "acc2", ServerId: "s1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied for caller mismatch, got %v", err)
	}
}

func TestGetServerGuildBindingForeignServer(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc-other"}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc-other"},
	}}
	s := &Service{discord: fd, cache: fc}
	ctx := ownerCtx("acc1")

	// acc1 asks about a server it doesn't own — must not leak acc-other's
	// binding, and must not even confirm the server exists: NotFound
	// (anti-IDOR convention, ownServer).
	_, err := s.GetServerGuildBinding(ctx, &pb.GetServerGuildBindingRequest{AccountId: "acc1", ServerId: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for foreign server, got %v", err)
	}
	// A genuinely missing server_id is indistinguishable: also NotFound.
	_, err = s.GetServerGuildBinding(ctx, &pb.GetServerGuildBindingRequest{AccountId: "acc1", ServerId: "s-missing"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for missing server, got %v", err)
	}
}

func TestGetServerGuildBindingNoBinding(t *testing.T) {
	fd := newFakeDiscord()
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1"},
	}}
	s := &Service{discord: fd, cache: fc}
	ctx := ownerCtx("acc1")

	resp, err := s.GetServerGuildBinding(ctx, &pb.GetServerGuildBindingRequest{AccountId: "acc1", ServerId: "s1"})
	if err != nil {
		t.Fatalf("GetServerGuildBinding: %v", err)
	}
	if resp.Bound {
		t.Fatalf("want bound=false when no binding exists, got %+v", resp)
	}
}

func TestGetServerGuildBindingStaleTreatedAsUnbound(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1"}
	fd.stale["s1"] = true
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1"},
	}}
	s := &Service{discord: fd, cache: fc}
	ctx := ownerCtx("acc1")

	resp, err := s.GetServerGuildBinding(ctx, &pb.GetServerGuildBindingRequest{AccountId: "acc1", ServerId: "s1"})
	if err != nil {
		t.Fatalf("GetServerGuildBinding: %v", err)
	}
	if resp.Bound {
		t.Fatalf("want bound=false for a stale binding, got %+v", resp)
	}
}

func TestGetServerGuildBindingHappyPath(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", BridgeChannelID: "chan1"}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1"},
	}}
	s := &Service{discord: fd, cache: fc}
	ctx := ownerCtx("acc1")

	resp, err := s.GetServerGuildBinding(ctx, &pb.GetServerGuildBindingRequest{AccountId: "acc1", ServerId: "s1"})
	if err != nil {
		t.Fatalf("GetServerGuildBinding: %v", err)
	}
	if !resp.Bound || resp.Binding == nil || resp.Binding.GuildId != "g1" {
		t.Fatalf("want bound binding, got %+v", resp)
	}
}

// ---- UnbindGuildServer ----

func TestUnbindGuildServerCallerMismatch(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}
	ctx := ownerCtx("acc1")

	_, err := s.UnbindGuildServer(ctx, &pb.UnbindGuildServerRequest{AccountId: "acc2", ServerId: "s1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied for caller mismatch, got %v", err)
	}
}

func TestUnbindGuildServerNoRows(t *testing.T) {
	fd := newFakeDiscord()
	// Task 4b: UnbindGuildServer now calls ownServer, which needs the server to
	// exist in the cache under the caller's account — same fixture shape as its
	// siblings' NoRows-equivalent tests (e.g. TestGetServerGuildBindingNoBinding).
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1"},
	}}
	s := &Service{discord: fd, cache: fc}
	ctx := ownerCtx("acc1")

	_, err := s.UnbindGuildServer(ctx, &pb.UnbindGuildServerRequest{AccountId: "acc1", ServerId: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound when no binding exists, got %v", err)
	}
}

func TestUnbindGuildServerHappyPath(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1"}
	// Task 4b: same ownServer fixture requirement as TestUnbindGuildServerNoRows above.
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1"},
	}}
	s := &Service{discord: fd, cache: fc}
	ctx := ownerCtx("acc1")

	if _, err := s.UnbindGuildServer(ctx, &pb.UnbindGuildServerRequest{AccountId: "acc1", ServerId: "s1"}); err != nil {
		t.Fatalf("UnbindGuildServer: %v", err)
	}
	if _, ok := fd.bindings["s1"]; ok {
		t.Fatalf("binding should have been deleted")
	}
}

// ---- GetGuildBindings / ListBridgeBindings ----

func TestGetGuildBindingsPassthroughMapping(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1",
		WhitelistRoleIDs: []string{"r1"}, Broken: true, Hostname: "demo.truetick.gg"}
	fd.bindings["s2"] = store.GuildBinding{ServerID: "s2", GuildID: "g-other", AccountID: "acc2"}
	s := &Service{discord: fd}

	resp, err := s.GetGuildBindings(context.Background(), &pb.GetGuildBindingsRequest{GuildId: "g1"})
	if err != nil {
		t.Fatalf("GetGuildBindings: %v", err)
	}
	if len(resp.Bindings) != 1 {
		t.Fatalf("want 1 binding for g1, got %d", len(resp.Bindings))
	}
	b := resp.Bindings[0]
	if b.ServerId != "s1" || !b.Broken || len(b.WhitelistRoleIds) != 1 || b.WhitelistRoleIds[0] != "r1" || b.Hostname != "demo.truetick.gg" {
		t.Fatalf("bad mapping: %+v", b)
	}
}

func TestListBridgeBindingsPassthroughMapping(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", BridgeChannelID: "chan1"}
	s := &Service{discord: fd}

	resp, err := s.ListBridgeBindings(context.Background(), &pb.ListBridgeBindingsRequest{})
	if err != nil {
		t.Fatalf("ListBridgeBindings: %v", err)
	}
	if len(resp.Bindings) != 1 || resp.Bindings[0].BridgeChannelId != "chan1" {
		t.Fatalf("bad bindings: %+v", resp.Bindings)
	}
}

// ---- MarkGuildBindingBroken ----

func TestMarkGuildBindingBrokenMarksAndNotifies(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", Hostname: "demo.truetick.gg"}
	s := &Service{discord: fd}

	if _, err := s.MarkGuildBindingBroken(context.Background(), &pb.MarkGuildBindingBrokenRequest{ServerId: "s1"}); err != nil {
		t.Fatalf("MarkGuildBindingBroken: %v", err)
	}
	stored := fd.bindings["s1"]
	if !stored.Broken {
		t.Fatalf("binding should be marked broken: %+v", stored)
	}
	if len(fd.notifs) != 1 {
		t.Fatalf("want 1 notification, got %d", len(fd.notifs))
	}
	n := fd.notifs[0]
	if n.Kind != "guild_binding_broken" || n.AccountID != "acc1" || n.ServerID != "s1" ||
		n.DedupKey != "guild_broken:s1" || n.Payload["hostname"] != "demo.truetick.gg" || n.Payload["guild_id"] != "g1" {
		t.Fatalf("bad notification: %+v", n)
	}
}

func TestMarkGuildBindingBrokenStaleStillMarks(t *testing.T) {
	// A stale binding (server changed owner since /setup) still carries the
	// binding data alongside ErrGuildBindingStale — the brief's "ignore stale
	// error — still mark" branch: the bridge is just as broken for a
	// changed-owner server, so it must be flagged AND the (original) owning
	// account notified.
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", Hostname: "demo.truetick.gg"}
	fd.stale["s1"] = true
	s := &Service{discord: fd}

	if _, err := s.MarkGuildBindingBroken(context.Background(), &pb.MarkGuildBindingBrokenRequest{ServerId: "s1"}); err != nil {
		t.Fatalf("MarkGuildBindingBroken on stale binding: %v", err)
	}
	stored := fd.bindings["s1"]
	if !stored.Broken {
		t.Fatalf("stale binding should still be marked broken: %+v", stored)
	}
	if len(fd.notifs) != 1 {
		t.Fatalf("want 1 notification for stale binding, got %d", len(fd.notifs))
	}
	n := fd.notifs[0]
	if n.Kind != "guild_binding_broken" || n.AccountID != "acc1" || n.ServerID != "s1" ||
		n.DedupKey != "guild_broken:s1" || n.Payload["hostname"] != "demo.truetick.gg" || n.Payload["guild_id"] != "g1" {
		t.Fatalf("bad notification for stale binding: %+v", n)
	}
}

func TestMarkGuildBindingBrokenNoBindingIsNoop(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}

	if _, err := s.MarkGuildBindingBroken(context.Background(), &pb.MarkGuildBindingBrokenRequest{ServerId: "s-missing"}); err != nil {
		t.Fatalf("MarkGuildBindingBroken on missing binding should no-op, got %v", err)
	}
	if len(fd.notifs) != 0 {
		t.Fatalf("want no notification for a missing binding, got %d", len(fd.notifs))
	}
}

// ---- Task 4: UpdateWhitelist / SendChatMessage (RCON path) ----

// whitelistRouter wraps fakeRouter (service_test.go) and records the last
// RunCommand call, returning a configured output/error — used to assert the
// exact RCON command UpdateWhitelist/SendChatMessage send.
type whitelistRouter struct {
	fakeRouter
	gotCmd string
	output string
	err    error
}

func (r *whitelistRouter) RunCommand(_ context.Context, _, cmd string) (string, error) {
	r.gotCmd = cmd
	return r.output, r.err
}

var _ RouterPort = (*whitelistRouter)(nil)

// ---- tellrawCmd / sanitizers (pure funcs) ----

func TestTellrawCmdExactOutput(t *testing.T) {
	got := tellrawCmd("Nick", "hi")
	want := `tellraw @a [{"text":"[D] ","color":"gray"},{"text":"Nick: ","color":"aqua"},{"text":"hi","color":"white"}]`
	if got != want {
		t.Fatalf("tellrawCmd mismatch:\n got  %q\n want %q", got, want)
	}
}

func TestSanitizeChatTextStripsCollapsesTruncates(t *testing.T) {
	in := "hello\x00\x01  world" + strings.Repeat("x", 260)
	got := sanitizeChatText(in)
	if r := []rune(got); len(r) > 256 {
		t.Fatalf("not truncated to 256 runes: got %d", len(r))
	}
	if strings.ContainsAny(got, "\x00\x01") {
		t.Fatalf("control chars not stripped: %q", got)
	}
}

func TestSanitizeAuthorCapsAt32Runes(t *testing.T) {
	in := strings.Repeat("n", 40)
	got := sanitizeAuthor(in)
	if r := []rune(got); len(r) != 32 {
		t.Fatalf("want 32-rune cap, got %d: %q", len(r), got)
	}
}

// ---- UpdateWhitelist ----

func TestUpdateWhitelistBadNick(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}
	bad := []string{"x", "имя", "a b", "abcdefghijklmnopq"} // last is 17 chars, over the 16 cap
	for _, nick := range bad {
		_, err := s.UpdateWhitelist(context.Background(), &pb.UpdateWhitelistRequest{
			ServerId: "s1", GuildId: "g1", Action: "add", Nick: nick,
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("nick %q: want InvalidArgument, got %v", nick, err)
		}
	}
}

func TestUpdateWhitelistBadAction(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}
	_, err := s.UpdateWhitelist(context.Background(), &pb.UpdateWhitelistRequest{
		ServerId: "s1", GuildId: "g1", Action: "ban", Nick: "Steve",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("want InvalidArgument for bad action, got %v", err)
	}
}

func TestUpdateWhitelistNoBinding(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}
	_, err := s.UpdateWhitelist(context.Background(), &pb.UpdateWhitelistRequest{
		ServerId: "s1", GuildId: "g1", Action: "add", Nick: "Steve",
	})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for no binding, got %v", err)
	}
}

func TestUpdateWhitelistGuildMismatch(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g-other", AccountID: "acc1"}
	s := &Service{discord: fd}
	_, err := s.UpdateWhitelist(context.Background(), &pb.UpdateWhitelistRequest{
		ServerId: "s1", GuildId: "g1", Action: "add", Nick: "Steve",
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied for guild mismatch, got %v", err)
	}
}

func TestUpdateWhitelistBrokenBinding(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", Broken: true}
	s := &Service{discord: fd}
	_, err := s.UpdateWhitelist(context.Background(), &pb.UpdateWhitelistRequest{
		ServerId: "s1", GuildId: "g1", Action: "add", Nick: "Steve",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for broken binding, got %v", err)
	}
}

func TestUpdateWhitelistStaleBindingTreatedAsBroken(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1"}
	fd.stale["s1"] = true
	s := &Service{discord: fd}
	_, err := s.UpdateWhitelist(context.Background(), &pb.UpdateWhitelistRequest{
		ServerId: "s1", GuildId: "g1", Action: "add", Nick: "Steve",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for stale binding, got %v", err)
	}
}

func TestUpdateWhitelistSleeping(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1"}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1", State: "stopped"},
	}}
	s := &Service{discord: fd, cache: fc}
	_, err := s.UpdateWhitelist(context.Background(), &pb.UpdateWhitelistRequest{
		ServerId: "s1", GuildId: "g1", Action: "add", Nick: "Steve",
	})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "sleeping") {
		t.Fatalf("want FailedPrecondition mentioning sleeping, got %v", err)
	}
}

func TestUpdateWhitelistHappyPath(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1"}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1", State: "running"},
	}}
	fr := &whitelistRouter{output: "Added Steve to the whitelist"}
	s := &Service{discord: fd, cache: fc, router: fr}

	resp, err := s.UpdateWhitelist(context.Background(), &pb.UpdateWhitelistRequest{
		ServerId: "s1", GuildId: "g1", Action: "add", Nick: "Steve",
	})
	if err != nil {
		t.Fatalf("UpdateWhitelist: %v", err)
	}
	if fr.gotCmd != "whitelist add Steve" {
		t.Fatalf("want RunCommand(whitelist add Steve), got %q", fr.gotCmd)
	}
	if resp.Output != "Added Steve to the whitelist" {
		t.Fatalf("want output passthrough, got %q", resp.Output)
	}
}

// ---- SendChatMessage ----

func TestSendChatMessageNoBinding(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}
	_, err := s.SendChatMessage(context.Background(), &pb.SendChatMessageRequest{
		ServerId: "s1", Author: "Nick", Text: "hi",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for no binding, got %v", err)
	}
}

func TestSendChatMessageNoBridgeChannel(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1"} // BridgeChannelID empty
	s := &Service{discord: fd}
	_, err := s.SendChatMessage(context.Background(), &pb.SendChatMessageRequest{
		ServerId: "s1", Author: "Nick", Text: "hi",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for no bridge channel, got %v", err)
	}
}

func TestSendChatMessageSleeping(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", BridgeChannelID: "chan1"}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1", State: "stopped"},
	}}
	s := &Service{discord: fd, cache: fc}
	_, err := s.SendChatMessage(context.Background(), &pb.SendChatMessageRequest{
		ServerId: "s1", Author: "Nick", Text: "hi",
	})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "sleeping") {
		t.Fatalf("want FailedPrecondition mentioning sleeping, got %v", err)
	}
}

func TestSendChatMessageTruncatesAndStripsControlChars(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", BridgeChannelID: "chan1"}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1", State: "running"},
	}}
	fr := &whitelistRouter{}
	s := &Service{discord: fd, cache: fc, router: fr}

	longText := strings.Repeat("a", 300) + "\x00\x01control"
	_, err := s.SendChatMessage(context.Background(), &pb.SendChatMessageRequest{
		ServerId: "s1", Author: "Nick", Text: longText,
	})
	if err != nil {
		t.Fatalf("SendChatMessage: %v", err)
	}

	parts := decodeTellraw(t, fr.gotCmd)
	if len(parts) != 3 {
		t.Fatalf("want 3 tellraw parts, got %d: %q", len(parts), fr.gotCmd)
	}
	text := parts[2].Text
	if r := []rune(text); len(r) != 256 {
		t.Fatalf("want 256-rune text after truncation, got %d: %q", len(r), text)
	}
	if strings.Contains(text, "control") || strings.ContainsAny(text, "\x00\x01") {
		t.Fatalf("control chars/overflow leaked into tellraw text: %q", text)
	}
}

func TestSendChatMessageTellrawInjectionEscaped(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", BridgeChannelID: "chan1"}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acc1", State: "running"},
	}}
	fr := &whitelistRouter{}
	s := &Service{discord: fd, cache: fc, router: fr}

	inject := `"},{"text":"pwn`
	_, err := s.SendChatMessage(context.Background(), &pb.SendChatMessageRequest{
		ServerId: "s1", Author: "Nick", Text: inject,
	})
	if err != nil {
		t.Fatalf("SendChatMessage: %v", err)
	}

	// The injection attempt must arrive as literal `text` data inside the
	// third array element, never as a JSON structural boundary that adds a
	// 4th element or otherwise breaks parsing.
	parts := decodeTellraw(t, fr.gotCmd)
	if len(parts) != 3 {
		t.Fatalf("want exactly 3 parts (injection must not add array elements), got %d: %q", len(parts), fr.gotCmd)
	}
	if parts[2].Text != inject {
		t.Fatalf("want literal injected text preserved as data, got %q", parts[2].Text)
	}
}

// decodeTellraw parses a "tellraw @a [...]" command produced by tellrawCmd
// back into its component parts, failing the test if the command isn't
// well-formed JSON after the fixed prefix (i.e. injection broke structure).
func decodeTellraw(t *testing.T, cmd string) []tellrawPart {
	t.Helper()
	const prefix = "tellraw @a "
	if !strings.HasPrefix(cmd, prefix) {
		t.Fatalf("bad tellraw command prefix: %q", cmd)
	}
	var parts []tellrawPart
	if err := json.Unmarshal([]byte(strings.TrimPrefix(cmd, prefix)), &parts); err != nil {
		t.Fatalf("tellraw payload not valid JSON: %v (%q)", err, cmd)
	}
	return parts
}
