package discordbot

import (
	"context"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// guildFakeCP embeds stubCP (panel_test.go) for ResolveAccount/ListServers and
// adds call-capturing fakes for the guild-binding RPCs the /setup flow drives.
// Unset resolve/servers fields are fine as long as a given test path never
// reaches them (stubCP's own methods panic in that case, which is the signal
// a test wired the wrong thing).
type guildFakeCP struct {
	stubCP

	bindCalls  []bindCall
	bindErr    error
	bindResult *pb.GuildBinding

	redeemCalled bool
	redeemCode   string
	redeemGuild  string
	redeemUID    string
	redeemResult *pb.GuildBinding
	redeemErr    error

	bindingsFn func(guildID string) ([]*pb.GuildBinding, error)

	unbindCalls []unbindCall
	unbindErr   error
}

type bindCall struct {
	uid, serverID, guildID, channel string
	roles                           []string
}

type unbindCall struct{ account, serverID string }

func (g *guildFakeCP) BindGuildServer(_ context.Context, uid, serverID, guildID, channel string, roles []string) (*pb.GuildBinding, error) {
	g.bindCalls = append(g.bindCalls, bindCall{uid, serverID, guildID, channel, roles})
	if g.bindErr != nil {
		return nil, g.bindErr
	}
	if g.bindResult != nil {
		return g.bindResult, nil
	}
	return &pb.GuildBinding{ServerId: serverID, GuildId: guildID, BridgeChannelId: channel, WhitelistRoleIds: roles}, nil
}

func (g *guildFakeCP) RedeemGuildCode(_ context.Context, code, guildID, uid string) (*pb.GuildBinding, error) {
	g.redeemCalled = true
	g.redeemCode, g.redeemGuild, g.redeemUID = code, guildID, uid
	if g.redeemErr != nil {
		return nil, g.redeemErr
	}
	return g.redeemResult, nil
}

func (g *guildFakeCP) GetGuildBindings(_ context.Context, guildID string) ([]*pb.GuildBinding, error) {
	if g.bindingsFn != nil {
		return g.bindingsFn(guildID)
	}
	return nil, nil
}

func (g *guildFakeCP) UnbindGuildServer(_ context.Context, account, serverID string) error {
	g.unbindCalls = append(g.unbindCalls, unbindCall{account, serverID})
	return g.unbindErr
}

// findSelects walks the component tree and returns every SelectMenu, mirroring
// findButtons (render_test.go) for the select-menu case.
func findSelects(comps []discordgo.MessageComponent) []discordgo.SelectMenu {
	var out []discordgo.SelectMenu
	var walk func(c discordgo.MessageComponent)
	walk = func(c discordgo.MessageComponent) {
		switch v := c.(type) {
		case discordgo.Container:
			for _, ch := range v.Components {
				walk(ch)
			}
		case discordgo.ActionsRow:
			for _, ch := range v.Components {
				walk(ch)
			}
		case discordgo.SelectMenu:
			out = append(out, v)
		}
	}
	for _, c := range comps {
		walk(c)
	}
	return out
}

func selectByCustomID(sels []discordgo.SelectMenu, id string) (discordgo.SelectMenu, bool) {
	for _, s := range sels {
		if s.CustomID == id {
			return s, true
		}
	}
	return discordgo.SelectMenu{}, false
}

// --- hasManageServer ---------------------------------------------------

func TestHasManageServerTrue(t *testing.T) {
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		Member: &discordgo.Member{Permissions: discordgo.PermissionManageServer},
	}}
	if !hasManageServer(i) {
		t.Fatal("member with Manage Server should authorize")
	}
}

func TestHasManageServerFalseNoPerm(t *testing.T) {
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		Member: &discordgo.Member{Permissions: discordgo.PermissionViewChannel},
	}}
	if hasManageServer(i) {
		t.Fatal("member without Manage Server must not authorize")
	}
}

func TestHasManageServerFalseNoMember(t *testing.T) {
	// DMs (or malformed interactions) carry no Member — never authorize.
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{}}
	if hasManageServer(i) {
		t.Fatal("nil Member must not authorize")
	}
}

// --- setupCommand (the /setup slash command's decision logic) ----------

func TestSetupCommandOutsideGuild(t *testing.T) {
	cp := &guildFakeCP{}
	out, err := setupCommand(context.Background(), cp, "u1", "", true, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.comps != nil {
		t.Fatalf("DM /setup must not render a view, got %v", out.comps)
	}
	if !strings.Contains(strings.ToLower(out.text), "community server") {
		t.Fatalf("want a hint to run this in a guild, got %q", out.text)
	}
	if len(cp.bindCalls) != 0 || cp.redeemCalled {
		t.Fatal("DM /setup must not touch the CP at all")
	}
}

func TestSetupCommandWithoutManageServer(t *testing.T) {
	cp := &guildFakeCP{}
	out, err := setupCommand(context.Background(), cp, "u1", "g1", false, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.comps != nil {
		t.Fatal("refusal must be plain text, not a view")
	}
	if !strings.Contains(strings.ToLower(out.text), "manage server") {
		t.Fatalf("want a Manage Server refusal, got %q", out.text)
	}
	if len(cp.bindCalls) != 0 || cp.redeemCalled {
		t.Fatal("unauthorized /setup must not touch the CP")
	}
}

func TestSetupCommandLinkedOwnerNoCodeShowsServerSelect(t *testing.T) {
	cp := &guildFakeCP{}
	cp.stubCP.resolve = func(string) (string, error) { return "acc1", nil }
	cp.stubCP.servers = func(string) ([]*pb.Server, error) {
		return []*pb.Server{{Id: "s1", Hostname: "survival.truetick.gg", State: "running"}}, nil
	}

	out, err := setupCommand(context.Background(), cp, "u1", "g1", true, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cp.bindCalls) != 0 {
		t.Fatalf("BindGuildServer must NOT be called before a server is picked, got %+v", cp.bindCalls)
	}
	if out.comps == nil {
		t.Fatalf("want a server select view, got plain text %q", out.text)
	}
	sels := findSelects(out.comps)
	if _, ok := selectByCustomID(sels, customID("gsel", "")); !ok {
		t.Fatalf("want a gsel select menu, got %+v", sels)
	}
}

func TestSetupCommandCodePathRedeemsAndRendersConfig(t *testing.T) {
	cp := &guildFakeCP{redeemResult: &pb.GuildBinding{ServerId: "s1", GuildId: "g1", Hostname: "survival.truetick.gg", AccountId: "acc1"}}
	cp.stubCP.servers = func(string) ([]*pb.Server, error) { return nil, nil }

	out, err := setupCommand(context.Background(), cp, "u1", "g1", true, "AB12-CD34")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cp.redeemCalled {
		t.Fatal("want RedeemGuildCode called")
	}
	if cp.redeemCode != "AB12-CD34" || cp.redeemGuild != "g1" || cp.redeemUID != "u1" {
		t.Fatalf("RedeemGuildCode called with wrong args: code=%q guild=%q uid=%q", cp.redeemCode, cp.redeemGuild, cp.redeemUID)
	}
	if out.comps == nil {
		t.Fatalf("want the config view after redeem, got text %q", out.text)
	}
	if !strings.Contains(flattenText(out.comps), "survival.truetick.gg") {
		t.Fatalf("config view should name the connected server: %q", flattenText(out.comps))
	}
}

func TestSetupCommandUnlinkedNoCodeHint(t *testing.T) {
	cp := &guildFakeCP{}
	cp.stubCP.resolve = func(string) (string, error) { return "", status.Error(codes.NotFound, "no link") }

	out, err := setupCommand(context.Background(), cp, "u1", "g1", true, "")
	if err != nil {
		t.Fatalf("unlinked-no-code is not an error, got %v", err)
	}
	if out.comps != nil {
		t.Fatal("hint must be plain text")
	}
	lower := strings.ToLower(out.text)
	if !strings.Contains(lower, "code") || !strings.Contains(lower, "panel") {
		t.Fatalf("hint must mention the panel code path, got %q", out.text)
	}
}

// --- guildComponent (gsel/gchan/grole/gunb/gdone) ------------------------

func TestGuildComponentRequiresManageServer(t *testing.T) {
	cp := &guildFakeCP{}
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "gsel", "", []string{"s1"}, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cp.bindCalls) != 0 {
		t.Fatal("must not touch CP without Manage Server")
	}
	if !strings.Contains(strings.ToLower(out.text), "manage server") {
		t.Fatalf("want a Manage Server refusal, got %q", out.text)
	}
}

func TestGuildComponentGselBinds(t *testing.T) {
	cp := &guildFakeCP{}
	cp.stubCP.servers = func(string) ([]*pb.Server, error) { return nil, nil }
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "gsel", "", []string{"s1"}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cp.bindCalls) != 1 {
		t.Fatalf("want exactly 1 BindGuildServer call, got %d", len(cp.bindCalls))
	}
	got := cp.bindCalls[0]
	if got.uid != "u1" || got.serverID != "s1" || got.guildID != "g1" || got.channel != "" || got.roles != nil {
		t.Fatalf("BindGuildServer(uid,srv,guild,\"\",nil) mismatch: %+v", got)
	}
	if out.comps == nil {
		t.Fatalf("want the config view, got text %q", out.text)
	}
	sels := findSelects(out.comps)
	if _, ok := selectByCustomID(sels, customID("gchan", "s1")); !ok {
		t.Fatalf("config view missing gchan select: %+v", sels)
	}
	if _, ok := selectByCustomID(sels, customID("grole", "s1")); !ok {
		t.Fatalf("config view missing grole select: %+v", sels)
	}
	btns := findButtons(out.comps)
	if _, ok := btnByLabel(btns, "Unbind"); !ok {
		t.Fatal("config view missing Unbind button")
	}
	if _, ok := btnByLabel(btns, "Done"); !ok {
		t.Fatal("config view missing Done button")
	}
}

// TestGuildComponentGselOnBoundServerPreservesConfig pins the B2 fix: picking
// an ALREADY-BOUND server again in gsel (re-setup / re-running /setup on the
// same guild+server) must NOT wipe the existing bridge channel and whitelist
// roles — same field-preservation rationale as gchan/grole, which is why
// gsel now also looks up the current binding before upserting.
func TestGuildComponentGselOnBoundServerPreservesConfig(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1", BridgeChannelId: "chan1", WhitelistRoleIds: []string{"r1", "r2"}}}, nil
	}}
	cp.stubCP.servers = func(string) ([]*pb.Server, error) { return nil, nil }
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "gsel", "", []string{"s1"}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cp.bindCalls) != 1 {
		t.Fatalf("want exactly 1 BindGuildServer call, got %d", len(cp.bindCalls))
	}
	got := cp.bindCalls[0]
	if got.channel != "chan1" {
		t.Fatalf("re-selecting an already-bound server must preserve its bridge channel, got %q", got.channel)
	}
	if len(got.roles) != 2 || got.roles[0] != "r1" || got.roles[1] != "r2" {
		t.Fatalf("re-selecting an already-bound server must preserve its whitelist roles, got %v", got.roles)
	}
	if out.comps == nil {
		t.Fatal("want the config view re-rendered")
	}
}

// TestGuildComponentGselBindingsLookupErrorNoWipe mirrors
// TestGuildComponentGchanBindingsErrorNoWipe/GroleBindingsErrorNoWipe: a
// transient GetGuildBindings failure must abort gsel too, not proceed with
// zero values (which would upsert "", nil over a real binding it just
// couldn't see).
func TestGuildComponentGselBindingsLookupErrorNoWipe(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return nil, status.Error(codes.Unavailable, "cp down")
	}}
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "gsel", "", []string{"s1"}, true)
	if err != nil {
		t.Fatalf("transient lookup failure must be handled, not propagated: %v", err)
	}
	if len(cp.bindCalls) != 0 {
		t.Fatalf("BindGuildServer must NOT be called when the current binding can't be loaded, got %+v", cp.bindCalls)
	}
	if !strings.Contains(strings.ToLower(out.text), "try again") {
		t.Fatalf("want an honest retry reply, got %q", out.text)
	}
}

func TestGuildComponentGchanPreservesRoles(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1", BridgeChannelId: "oldchan", WhitelistRoleIds: []string{"r1", "r2"}}}, nil
	}}
	cp.stubCP.servers = func(string) ([]*pb.Server, error) { return nil, nil }
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "gchan", "s1", []string{"newchan"}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cp.bindCalls) != 1 {
		t.Fatalf("want 1 BindGuildServer call, got %d", len(cp.bindCalls))
	}
	got := cp.bindCalls[0]
	if got.channel != "newchan" {
		t.Fatalf("want the newly chosen channel, got %q", got.channel)
	}
	if len(got.roles) != 2 || got.roles[0] != "r1" || got.roles[1] != "r2" {
		t.Fatalf("roles must be preserved from the current binding, got %v", got.roles)
	}
	if out.comps == nil {
		t.Fatal("want the config view re-rendered")
	}
}

func TestGuildComponentGrolePreservesChannel(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1", BridgeChannelId: "chan1"}}, nil
	}}
	cp.stubCP.servers = func(string) ([]*pb.Server, error) { return nil, nil }
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "grole", "s1", []string{"r5", "r6"}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cp.bindCalls) != 1 {
		t.Fatalf("want 1 BindGuildServer call, got %d", len(cp.bindCalls))
	}
	got := cp.bindCalls[0]
	if got.channel != "chan1" {
		t.Fatalf("channel must be preserved from the current binding, got %q", got.channel)
	}
	if len(got.roles) != 2 || got.roles[0] != "r5" || got.roles[1] != "r6" {
		t.Fatalf("want the newly chosen roles, got %v", got.roles)
	}
	if out.comps == nil {
		t.Fatal("want the config view re-rendered")
	}
}

func TestGuildComponentGunb(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1", AccountId: "acc9", Hostname: "survival.truetick.gg"}}, nil
	}}
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "gunb", "s1", nil, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cp.unbindCalls) != 1 {
		t.Fatalf("want 1 UnbindGuildServer call, got %d", len(cp.unbindCalls))
	}
	got := cp.unbindCalls[0]
	if got.account != "acc9" || got.serverID != "s1" {
		t.Fatalf("UnbindGuildServer(binding.AccountId, serverID) mismatch: %+v", got)
	}
	if out.comps != nil {
		t.Fatal("unbind confirmation should be plain text")
	}
	if out.text == "" {
		t.Fatal("want a confirmation reply")
	}
}

func TestGuildComponentGdone(t *testing.T) {
	cp := &guildFakeCP{}
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "gdone", "s1", nil, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.text == "" {
		t.Fatal("gdone should acknowledge with a confirmation")
	}
	// gdone is a pure acknowledgment: gsel/gchan/grole already persisted the
	// config, so it must make zero CP calls.
	if len(cp.bindCalls) != 0 || cp.redeemCalled || len(cp.unbindCalls) != 0 {
		t.Fatalf("gdone must not touch the CP: bind=%d redeem=%v unbind=%d",
			len(cp.bindCalls), cp.redeemCalled, len(cp.unbindCalls))
	}
}

// --- GetGuildBindings transient-error safety -------------------------------
// A transient GetGuildBindings failure must NEVER be conflated with "no
// binding": gchan/grole would proceed with zero values and silently wipe the
// OTHER configured field (the exact thing field-preservation exists to
// prevent), and gunb would falsely report nothing is connected. Each caller
// must reply with an honest retry hint and make NO mutating CP call.

func TestGuildComponentGchanBindingsErrorNoWipe(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return nil, status.Error(codes.Unavailable, "cp down")
	}}
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "gchan", "s1", []string{"newchan"}, true)
	if err != nil {
		t.Fatalf("transient lookup failure must be handled, not propagated: %v", err)
	}
	if len(cp.bindCalls) != 0 {
		t.Fatalf("BindGuildServer must NOT be called when the current binding can't be loaded (would wipe roles), got %+v", cp.bindCalls)
	}
	if !strings.Contains(strings.ToLower(out.text), "try again") {
		t.Fatalf("want an honest retry reply, got %q", out.text)
	}
}

func TestGuildComponentGroleBindingsErrorNoWipe(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return nil, status.Error(codes.Unavailable, "cp down")
	}}
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "grole", "s1", []string{"r1"}, true)
	if err != nil {
		t.Fatalf("transient lookup failure must be handled, not propagated: %v", err)
	}
	if len(cp.bindCalls) != 0 {
		t.Fatalf("BindGuildServer must NOT be called when the current binding can't be loaded (would wipe the channel), got %+v", cp.bindCalls)
	}
	if !strings.Contains(strings.ToLower(out.text), "try again") {
		t.Fatalf("want an honest retry reply, got %q", out.text)
	}
}

func TestGuildComponentGunbBindingsErrorHonest(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return nil, status.Error(codes.Unavailable, "cp down")
	}}
	out, err := guildComponent(context.Background(), cp, "u1", "g1", "gunb", "s1", nil, true)
	if err != nil {
		t.Fatalf("transient lookup failure must be handled, not propagated: %v", err)
	}
	if len(cp.unbindCalls) != 0 {
		t.Fatalf("UnbindGuildServer must NOT be called on a lookup failure, got %+v", cp.unbindCalls)
	}
	// Must NOT claim nothing is connected — that would be a lie on a
	// transient error.
	if strings.Contains(strings.ToLower(out.text), "no truetick server") {
		t.Fatalf("transient error must not masquerade as not-connected: %q", out.text)
	}
	if !strings.Contains(strings.ToLower(out.text), "try again") {
		t.Fatalf("want an honest retry reply, got %q", out.text)
	}
}

// --- renderGuildSetup: honest current-state rendering --------------------

func TestRenderGuildSetupHonestConfiguredState(t *testing.T) {
	b := &pb.GuildBinding{ServerId: "s1", GuildId: "g1", Hostname: "survival.truetick.gg",
		BridgeChannelId: "chan1", WhitelistRoleIds: []string{"role1"}}
	comps := renderGuildSetup(b, nil)
	text := flattenText(comps)
	if !strings.Contains(text, "survival.truetick.gg") {
		t.Fatalf("missing hostname: %q", text)
	}
	if !strings.Contains(text, "chan1") {
		t.Fatalf("missing bridge channel mention: %q", text)
	}
	if !strings.Contains(text, "role1") {
		t.Fatalf("missing whitelist role mention: %q", text)
	}
}

func TestRenderGuildSetupHonestEmptyState(t *testing.T) {
	// Post-redeem / freshly bound state: no channel, no roles. The view must
	// say so honestly, never carry over stale pre-reset copy.
	b := &pb.GuildBinding{ServerId: "s1", GuildId: "g1", Hostname: "survival.truetick.gg"}
	comps := renderGuildSetup(b, nil)
	text := strings.ToLower(flattenText(comps))
	if !strings.Contains(text, "bridge off") {
		t.Fatalf("want an honest 'bridge off' empty-state, got %q", text)
	}
	if !strings.Contains(text, "manage server only") {
		t.Fatalf("want an honest 'Manage Server only' empty-state for roles, got %q", text)
	}
}

// --- routing safety net ---------------------------------------------------

func TestGuildActionPrefixDoesNotCollideWithExisting(t *testing.T) {
	// bot.go routes any action starting with "g" to handleGuildComponent
	// before the owner-path (authorizeComponent) actions below — this pins
	// that none of them accidentally start with "g".
	existing := []string{"start", "stop", "restart", "refresh", "select", "wallet", "back"}
	for _, a := range existing {
		if strings.HasPrefix(a, "g") {
			t.Fatalf("existing action %q collides with the g* guild-component prefix route", a)
		}
	}
	guildActions := []string{"gsel", "gchan", "grole", "gunb", "gdone"}
	for _, a := range guildActions {
		if !strings.HasPrefix(a, "g") {
			t.Fatalf("guild action %q should start with the g prefix", a)
		}
	}
}

// --- ephemeral invariant ---------------------------------------------------

func TestGuildRepliesAreEphemeral(t *testing.T) {
	// handleSetup/handleGuildComponent dispatch exclusively through reply/
	// respondV2 — both must always be ephemeral so guild config never leaks
	// into the public channel.
	r := replyResponse("hi")
	if r.Data.Flags&discordgo.MessageFlagsEphemeral == 0 {
		t.Fatal("text reply must be ephemeral")
	}
	v := respondV2Response([]discordgo.MessageComponent{discordgo.TextDisplay{Content: "x"}}, false)
	if v.Data.Flags&discordgo.MessageFlagsEphemeral == 0 {
		t.Fatal("V2 reply must be ephemeral")
	}
}
