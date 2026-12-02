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

// whitelistFakeCP is a self-contained fake for /whitelist tests: embeds
// stubCP (whose ResolveAccount/ListServers panic if called — whitelistCommand
// must never touch either, same authorization rationale as guildFakeCP/
// statusFakeCP) and adds GetGuildBindings/UpdateWhitelist fakes with call
// capture.
type whitelistFakeCP struct {
	stubCP

	bindingsFn func(guildID string) ([]*pb.GuildBinding, error)

	updateFn    func(serverID, guildID, action, nick string) (string, error)
	updateCalls []updateWhitelistCall
}

type updateWhitelistCall struct{ serverID, guildID, action, nick string }

func (w *whitelistFakeCP) GetGuildBindings(_ context.Context, guildID string) ([]*pb.GuildBinding, error) {
	if w.bindingsFn != nil {
		return w.bindingsFn(guildID)
	}
	return nil, nil
}

func (w *whitelistFakeCP) UpdateWhitelist(_ context.Context, serverID, guildID, action, nick string) (string, error) {
	w.updateCalls = append(w.updateCalls, updateWhitelistCall{serverID, guildID, action, nick})
	if w.updateFn != nil {
		return w.updateFn(serverID, guildID, action, nick)
	}
	return "", nil
}

// --- whitelistCommand: guild/binding resolution ----------------------------

func TestWhitelistCommandOutsideGuildEphemeralRefusal(t *testing.T) {
	cp := &whitelistFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		t.Fatal("must not query bindings for an empty guildID (DM)")
		return nil, nil
	}}
	res := whitelistCommand(context.Background(), cp, "", "u1", nil, false, "add", "Steve", "")
	if !res.ephemeral {
		t.Fatal("outside a guild must be an ephemeral refusal")
	}
	if !strings.Contains(strings.ToLower(res.text), "community server") {
		t.Fatalf("want a hint to run this in a guild, got %q", res.text)
	}
	if len(cp.updateCalls) != 0 {
		t.Fatal("must not call UpdateWhitelist for a DM")
	}
}

func TestWhitelistCommandNoBindingEphemeralAskForSetup(t *testing.T) {
	cp := &whitelistFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) { return nil, nil }}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, false, "add", "Steve", "")
	if !res.ephemeral {
		t.Fatal("no server connected must be an ephemeral refusal")
	}
	lower := strings.ToLower(res.text)
	if !strings.Contains(lower, "no server connected") || !strings.Contains(lower, "/setup") {
		t.Fatalf("want the no-binding hint, got %q", res.text)
	}
	if len(cp.updateCalls) != 0 {
		t.Fatal("must not call UpdateWhitelist without a binding")
	}
}

func TestWhitelistCommandBindingsLookupErrorHonestRetryNotNoBinding(t *testing.T) {
	// A transient GetGuildBindings failure must not be conflated with "no
	// binding configured" — same honesty rule as currentGuildBinding.
	cp := &whitelistFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return nil, status.Error(codes.Unavailable, "cp down")
	}}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, false, "add", "Steve", "")
	if !res.ephemeral {
		t.Fatal("a lookup failure must be an ephemeral reply")
	}
	if strings.Contains(strings.ToLower(res.text), "no server connected") {
		t.Fatalf("a transient lookup error must not claim nothing is connected: %q", res.text)
	}
	if len(cp.updateCalls) != 0 {
		t.Fatal("must not call UpdateWhitelist on a lookup failure")
	}
}

func TestWhitelistCommandHostnameMismatchHonestErrorNoFallback(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", Hostname: "survival.truetick.gg", WhitelistRoleIds: nil}}
	cp := &whitelistFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil }}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "add", "Steve", "typo.truetick.gg")
	if !res.ephemeral {
		t.Fatal("an unmatched hostname must be an ephemeral error")
	}
	if res.text == "" {
		t.Fatal("want an honest 'no such server' error")
	}
	if len(cp.updateCalls) != 0 {
		t.Fatal("must not call UpdateWhitelist for an unmatched hostname (no silent fallback to a different bound server)")
	}
}

// --- whitelistCommand: role gate -------------------------------------------

func TestWhitelistCommandRoleGateDeniesWithoutRoleOrManage(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1", WhitelistRoleIds: []string{"r1", "r2"}}}
	cp := &whitelistFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil }}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", []string{"r9"}, false, "add", "Steve", "")
	if !res.ephemeral {
		t.Fatal("caller without a configured role or Manage Server must be refused")
	}
	if !strings.Contains(res.text, "<@&r1>") || !strings.Contains(res.text, "<@&r2>") {
		t.Fatalf("refusal must list the configured role ids as mentions, got %q", res.text)
	}
	if len(cp.updateCalls) != 0 {
		t.Fatal("must not call UpdateWhitelist when the role gate denies")
	}
}

func TestWhitelistCommandNoRolesConfiguredOnlyManageServerAllowed(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1"}} // WhitelistRoleIds empty
	cp := &whitelistFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil }}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", []string{"r9"}, false, "add", "Steve", "")
	if !res.ephemeral {
		t.Fatal("with no roles configured, a non-Manage-Server caller must be refused")
	}
	if len(cp.updateCalls) != 0 {
		t.Fatal("must not call UpdateWhitelist when the role gate denies")
	}
}

func TestWhitelistCommandRoleOverlapAllowsAndCallsUpdateWhitelist(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1", WhitelistRoleIds: []string{"r1", "r2"}}}
	cp := &whitelistFakeCP{
		bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil },
		updateFn: func(string, string, string, string) (string, error) {
			return "Added Steve to the whitelist", nil
		},
	}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", []string{"r5", "r2"}, false, "add", "Steve", "")
	if res.ephemeral {
		t.Fatalf("caller holding one of the configured roles should be allowed, got refusal %q", res.text)
	}
	if len(cp.updateCalls) != 1 {
		t.Fatalf("want exactly 1 UpdateWhitelist call, got %d", len(cp.updateCalls))
	}
	got := cp.updateCalls[0]
	if got.serverID != "s1" || got.guildID != "g1" || got.action != "add" || got.nick != "Steve" {
		t.Fatalf("UpdateWhitelist(serverID,guildID,action,nick) mismatch: %+v", got)
	}
}

func TestWhitelistCommandManageServerAlwaysAllowedEvenWithRolesConfigured(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1", WhitelistRoleIds: []string{"r1"}}}
	cp := &whitelistFakeCP{
		bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil },
		updateFn: func(string, string, string, string) (string, error) {
			return "Removed Steve from the whitelist", nil
		},
	}
	// Caller holds none of the configured roles, but has Manage Server.
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "remove", "Steve", "")
	if res.ephemeral {
		t.Fatalf("Manage Server must always authorize, got refusal %q", res.text)
	}
	if len(cp.updateCalls) != 1 {
		t.Fatalf("want exactly 1 UpdateWhitelist call, got %d", len(cp.updateCalls))
	}
}

// --- whitelistCommand: nick pre-validation ---------------------------------

func TestWhitelistCommandInvalidNickLocalRefusalNoCPCall(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1"}}
	cp := &whitelistFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil }}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "add", "a!", "")
	if !res.ephemeral {
		t.Fatal("an invalid nick must be an ephemeral refusal")
	}
	if res.text != "That doesn't look like a Minecraft nickname." {
		t.Fatalf("want the exact honest nick-refusal copy, got %q", res.text)
	}
	if len(cp.updateCalls) != 0 {
		t.Fatal("an invalid nick must be refused locally without ever calling the control plane")
	}
}

// --- whitelistCommand: success wording, traced to the actual RCON output ---
// (B3) The RCON reply is the ground truth: vanilla answers "That player does
// not exist" (unknown/mistyped nick, online-mode) with NO error, so a public
// "added" claim without checking the output would be false — hard rule 5.
// Success is ONLY vanilla's own "Added X to the whitelist"/"Removed X from
// the whitelist" phrasing; anything else must be an ephemeral relay of the
// raw output, never a public post.

func TestWhitelistCommandSuccessAddPublicWording(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1"}}
	cp := &whitelistFakeCP{
		bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil },
		updateFn: func(string, string, string, string) (string, error) {
			return "Added Steve to the whitelist", nil
		},
	}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "add", "Steve", "")
	if res.ephemeral {
		t.Fatalf("success must be public, got ephemeral %q", res.text)
	}
	want := "✅ Steve added to the whitelist by <@u1>"
	if res.text != want {
		t.Fatalf("want %q, got %q", want, res.text)
	}
}

func TestWhitelistCommandSuccessRemovePublicWording(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1"}}
	cp := &whitelistFakeCP{
		bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil },
		updateFn: func(string, string, string, string) (string, error) {
			return "Removed Steve from the whitelist", nil
		},
	}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "remove", "Steve", "")
	if res.ephemeral {
		t.Fatalf("success must be public, got ephemeral %q", res.text)
	}
	want := "✅ Steve removed from the whitelist by <@u1>"
	if res.text != want {
		t.Fatalf("want %q, got %q", want, res.text)
	}
}

func TestWhitelistCommandOutputPlayerDoesNotExistEphemeralRelaysVerbatim(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1"}}
	cp := &whitelistFakeCP{
		bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil },
		updateFn: func(string, string, string, string) (string, error) {
			// Vanilla's actual reply for an unknown/mistyped nick — NOT an
			// error, so the RCON call itself succeeds with no err.
			return "That player does not exist", nil
		},
	}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "add", "Stve", "")
	if !res.ephemeral {
		t.Fatalf("an unrecognized RCON reply must never be posted publicly, got public %q", res.text)
	}
	if res.text != "That player does not exist" {
		t.Fatalf("want the raw server output relayed verbatim, got %q", res.text)
	}
}

func TestWhitelistCommandOutputAlreadyWhitelistedEphemeralRelaysVerbatim(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1"}}
	cp := &whitelistFakeCP{
		bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil },
		updateFn: func(string, string, string, string) (string, error) {
			return "Player is already whitelisted", nil
		},
	}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "add", "Steve", "")
	if !res.ephemeral {
		t.Fatalf("a no-op RCON reply must never be posted publicly as if it succeeded, got public %q", res.text)
	}
	if res.text != "Player is already whitelisted" {
		t.Fatalf("want the raw server output relayed verbatim, got %q", res.text)
	}
}

func TestWhitelistCommandOutputNotWhitelistedEphemeralRelaysVerbatim(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1"}}
	cp := &whitelistFakeCP{
		bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil },
		updateFn: func(string, string, string, string) (string, error) {
			return "Player is not whitelisted", nil
		},
	}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "remove", "Steve", "")
	if !res.ephemeral {
		t.Fatalf("a no-op RCON reply must never be posted publicly as if it succeeded, got public %q", res.text)
	}
	if res.text != "Player is not whitelisted" {
		t.Fatalf("want the raw server output relayed verbatim, got %q", res.text)
	}
}

// --- whitelistCommand: CP error mapping (sleeping vs broken) ----------------

func TestWhitelistCommandCPFailedPreconditionSleepingMapsToSleepingCopy(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1"}}
	cp := &whitelistFakeCP{
		bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil },
		updateFn: func(string, string, string, string) (string, error) {
			return "", status.Error(codes.FailedPrecondition, "server is sleeping — whitelist works while it's awake")
		},
	}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "add", "Steve", "")
	if !res.ephemeral {
		t.Fatal("a CP error must be an ephemeral reply")
	}
	if res.text != "Server is sleeping. The whitelist works while it's awake." {
		t.Fatalf("want the sleeping copy, got %q", res.text)
	}
}

func TestWhitelistCommandCPFailedPreconditionBrokenMapsToResetupCopy(t *testing.T) {
	bindings := []*pb.GuildBinding{{ServerId: "s1", GuildId: "g1"}}
	cp := &whitelistFakeCP{
		bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil },
		updateFn: func(string, string, string, string) (string, error) {
			return "", status.Error(codes.FailedPrecondition, "guild binding is broken — re-run /setup")
		},
	}
	res := whitelistCommand(context.Background(), cp, "g1", "u1", nil, true, "add", "Steve", "")
	if !res.ephemeral {
		t.Fatal("a CP error must be an ephemeral reply")
	}
	// Must NOT show the "sleeping" copy for a broken/stale binding — the
	// server might well be awake; it's the Discord link that's broken.
	if strings.Contains(res.text, "sleeping") {
		t.Fatalf("broken binding must not be shown the sleeping copy: %q", res.text)
	}
	want := "This server's Discord link needs re-setup. Ask an admin to run /setup."
	if res.text != want {
		t.Fatalf("want %q, got %q", want, res.text)
	}
}

// --- mapWhitelistError: direct unit coverage of the mapping table ----------

func TestMapWhitelistErrorInvalidArgument(t *testing.T) {
	got := mapWhitelistError(status.Error(codes.InvalidArgument, "invalid Minecraft nickname"))
	if got != "That doesn't look like a Minecraft nickname." {
		t.Fatalf("got %q", got)
	}
}

func TestMapWhitelistErrorFailedPreconditionSleeping(t *testing.T) {
	got := mapWhitelistError(status.Error(codes.FailedPrecondition, "server is sleeping — whitelist works while it's awake"))
	if got != "Server is sleeping. The whitelist works while it's awake." {
		t.Fatalf("got %q", got)
	}
}

func TestMapWhitelistErrorFailedPreconditionOther(t *testing.T) {
	got := mapWhitelistError(status.Error(codes.FailedPrecondition, "guild binding is broken — re-run /setup"))
	if got != "This server's Discord link needs re-setup. Ask an admin to run /setup." {
		t.Fatalf("got %q", got)
	}
}

func TestMapWhitelistErrorDefaultFallsThroughToMapError(t *testing.T) {
	got := mapWhitelistError(status.Error(codes.NotFound, "no guild binding for this server"))
	if got != mapError(status.Error(codes.NotFound, "no guild binding for this server")) {
		t.Fatalf("want the shared mapError fallback for unhandled codes, got %q", got)
	}
}

// --- replyPublicResponse: public success reply, mention-restricted ---------

func TestReplyPublicResponseNotEphemeral(t *testing.T) {
	r := replyPublicResponse("✅ Steve added to the whitelist by <@u1>", "u1")
	if r.Data.Flags&discordgo.MessageFlagsEphemeral != 0 {
		t.Fatal("the /whitelist success reply must be public, not ephemeral")
	}
	if r.Data.Flags&discordgo.MessageFlagsIsComponentsV2 != 0 {
		t.Fatal("the /whitelist success reply must be plain, not Components V2")
	}
}

func TestReplyPublicResponseMentionsOnlyTheModerator(t *testing.T) {
	r := replyPublicResponse("✅ Steve added to the whitelist by <@u1>", "u1")
	if r.Data.AllowedMentions == nil {
		t.Fatal("want AllowedMentions set (restricting pings)")
	}
	if len(r.Data.AllowedMentions.Users) != 1 || r.Data.AllowedMentions.Users[0] != "u1" {
		t.Fatalf("want AllowedMentions.Users == [\"u1\"], got %+v", r.Data.AllowedMentions.Users)
	}
	if len(r.Data.AllowedMentions.Parse) != 0 || len(r.Data.AllowedMentions.Roles) != 0 {
		t.Fatalf("must not blanket-allow any other mention type, got %+v", r.Data.AllowedMentions)
	}
}

// --- whitelistSubcommandOptions: discordgo subcommand-shape parsing --------

func TestWhitelistSubcommandOptionsParsesAddWithNickAndServer(t *testing.T) {
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		Type: discordgo.InteractionApplicationCommand,
		Data: discordgo.ApplicationCommandInteractionData{
			Name: "whitelist",
			Options: []*discordgo.ApplicationCommandInteractionDataOption{
				{
					Name: "add", Type: discordgo.ApplicationCommandOptionSubCommand,
					Options: []*discordgo.ApplicationCommandInteractionDataOption{
						{Name: "nick", Type: discordgo.ApplicationCommandOptionString, Value: "Steve"},
						{Name: "server", Type: discordgo.ApplicationCommandOptionString, Value: "survival.truetick.gg"},
					},
				},
			},
		},
	}}
	action, nick, server := whitelistSubcommandOptions(i)
	if action != "add" || nick != "Steve" || server != "survival.truetick.gg" {
		t.Fatalf("got action=%q nick=%q server=%q", action, nick, server)
	}
}

func TestWhitelistSubcommandOptionsParsesRemoveWithoutServer(t *testing.T) {
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		Type: discordgo.InteractionApplicationCommand,
		Data: discordgo.ApplicationCommandInteractionData{
			Name: "whitelist",
			Options: []*discordgo.ApplicationCommandInteractionDataOption{
				{
					Name: "remove", Type: discordgo.ApplicationCommandOptionSubCommand,
					Options: []*discordgo.ApplicationCommandInteractionDataOption{
						{Name: "nick", Type: discordgo.ApplicationCommandOptionString, Value: "Steve"},
					},
				},
			},
		},
	}}
	action, nick, server := whitelistSubcommandOptions(i)
	if action != "remove" || nick != "Steve" || server != "" {
		t.Fatalf("got action=%q nick=%q server=%q", action, nick, server)
	}
}

// --- commands schema: /whitelist add|remove --------------------------------

func TestWhitelistCommandSchemaHasAddAndRemoveWithNickAndServer(t *testing.T) {
	var whitelistCmd *discordgo.ApplicationCommand
	for _, c := range commands {
		if c.Name == "whitelist" {
			whitelistCmd = c
			break
		}
	}
	if whitelistCmd == nil {
		t.Fatal("want a /whitelist command registered")
	}
	if whitelistCmd.DefaultMemberPermissions != nil {
		t.Fatal("role gating for /whitelist is ours, not Discord's — DefaultMemberPermissions must be nil")
	}
	if len(whitelistCmd.Options) != 2 {
		t.Fatalf("want exactly 2 subcommands (add, remove), got %d", len(whitelistCmd.Options))
	}
	for _, sub := range whitelistCmd.Options {
		if sub.Type != discordgo.ApplicationCommandOptionSubCommand {
			t.Fatalf("want %q to be a subcommand, got type %v", sub.Name, sub.Type)
		}
		if sub.Name != "add" && sub.Name != "remove" {
			t.Fatalf("unexpected subcommand %q", sub.Name)
		}
		var nickOpt, serverOpt *discordgo.ApplicationCommandOption
		for _, o := range sub.Options {
			switch o.Name {
			case "nick":
				nickOpt = o
			case "server":
				serverOpt = o
			}
		}
		if nickOpt == nil || !nickOpt.Required {
			t.Fatalf("%q: want a required nick option, got %+v", sub.Name, nickOpt)
		}
		if serverOpt == nil || serverOpt.Required || !serverOpt.Autocomplete {
			t.Fatalf("%q: want an optional, autocomplete server option, got %+v", sub.Name, serverOpt)
		}
	}
}
