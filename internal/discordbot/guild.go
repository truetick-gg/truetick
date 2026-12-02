package discordbot

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// manageServerPerm is the /setup command's required Discord permission —
// only guild admins with Manage Server can connect or reconfigure a
// TrueTick server for the guild.
var manageServerPerm int64 = discordgo.PermissionManageServer

// hasManageServer reports whether the invoking member holds Manage Server in
// the guild the interaction fired in. Discord recomputes interaction
// permissions point-in-time, so every g* component handler re-checks this on
// every click — a role removed after /setup was shown must not still
// authorize a later click on the same message.
func hasManageServer(i *discordgo.InteractionCreate) bool {
	return i.Member != nil && i.Member.Permissions&discordgo.PermissionManageServer != 0
}

// guildReply is what a guild-setup flow sends back: exactly one of text (a
// plain ephemeral reply) or comps (an ephemeral V2 view) is set. The thin
// Bot.handleSetup/handleGuildComponent wrappers turn this into an actual
// Discord response via reply/respondV2 (both always ephemeral).
type guildReply struct {
	text  string
	comps []discordgo.MessageComponent
}

// setupCommand implements the /setup command's decision logic, independent
// of discordgo's session so it's directly unit-testable. guildID, hasManage,
// and code are pulled from the interaction by the Bot.handleSetup wrapper.
func setupCommand(ctx context.Context, cp CP, uid, guildID string, hasManage bool, code string) (guildReply, error) {
	if guildID == "" {
		return guildReply{text: "Run `/setup` in your community server, not a DM."}, nil
	}
	if !hasManage {
		return guildReply{text: "You need the Manage Server permission to run `/setup`."}, nil
	}

	// The code path re-links (or links) regardless of whether the caller's
	// Discord account is linked yet — the code itself proves ownership.
	if code != "" {
		binding, err := cp.RedeemGuildCode(ctx, code, guildID, uid)
		if err != nil {
			return guildReply{}, err
		}
		servers, _ := cp.ListServers(ctx, binding.AccountId)
		return guildReply{comps: renderGuildSetup(binding, servers)}, nil
	}

	acc, err := cp.ResolveAccount(ctx, uid)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return guildReply{text: "You're not linked yet. Generate a setup code in the panel " +
				"(Server → Discord), then run `/setup code:<code>` here."}, nil
		}
		return guildReply{}, err
	}
	servers, err := cp.ListServers(ctx, acc)
	if err != nil {
		return guildReply{}, err
	}
	if len(servers) == 0 {
		return guildReply{text: "You have no servers yet. Create one in the panel first."}, nil
	}
	return guildReply{comps: renderGuildServerSelect(servers)}, nil
}

// guildComponent implements the g* component actions the /setup config view
// produces: gsel (server picked), gchan (bridge channel set), grole
// (whitelist roles set), gunb (unbind), gdone (finish). Same testability
// rationale as setupCommand — hasManage is re-derived per click by the
// Bot.handleGuildComponent wrapper via hasManageServer.
func guildComponent(ctx context.Context, cp CP, uid, guildID, action, serverID string, values []string, hasManage bool) (guildReply, error) {
	if !hasManage {
		return guildReply{text: "You need the Manage Server permission to manage TrueTick setup."}, nil
	}
	switch action {
	case "gsel":
		if len(values) == 0 {
			return guildReply{text: "No server selected."}, nil
		}
		serverID := values[0]
		// Full-upsert semantics, same as gchan/grole: picking an
		// ALREADY-BOUND server again (re-running /setup to reconfigure, not
		// to bind for the first time) must carry its existing bridge channel
		// and whitelist roles through — otherwise this upsert would silently
		// wipe both. A lookup failure must abort, not proceed with zero
		// values (see currentGuildBinding's doc comment).
		cur, err := currentGuildBinding(ctx, cp, guildID, serverID)
		if err != nil {
			return guildReply{text: setupLookupFailed}, nil
		}
		var channel string
		var roles []string
		if cur != nil {
			channel = cur.BridgeChannelId
			roles = cur.WhitelistRoleIds
		}
		return bindAndRenderGuildConfig(ctx, cp, uid, serverID, guildID, channel, roles)

	case "gchan":
		if len(values) == 0 {
			return guildReply{text: "No channel selected."}, nil
		}
		// Full-upsert semantics: re-send the roles unchanged. A lookup failure
		// must abort — proceeding with zero values would silently wipe them.
		cur, err := currentGuildBinding(ctx, cp, guildID, serverID)
		if err != nil {
			return guildReply{text: setupLookupFailed}, nil
		}
		var roles []string
		if cur != nil {
			roles = cur.WhitelistRoleIds
		}
		return bindAndRenderGuildConfig(ctx, cp, uid, serverID, guildID, values[0], roles)

	case "grole":
		// Full-upsert semantics: re-send the channel unchanged. A lookup
		// failure must abort — proceeding would silently turn the bridge off.
		cur, err := currentGuildBinding(ctx, cp, guildID, serverID)
		if err != nil {
			return guildReply{text: setupLookupFailed}, nil
		}
		var channel string
		if cur != nil {
			channel = cur.BridgeChannelId
		}
		return bindAndRenderGuildConfig(ctx, cp, uid, serverID, guildID, channel, values)

	case "gunb":
		cur, err := currentGuildBinding(ctx, cp, guildID, serverID)
		if err != nil {
			// Honest: a transient lookup failure is not "nothing is connected".
			return guildReply{text: setupLookupFailed}, nil
		}
		if cur == nil {
			return guildReply{text: "No TrueTick server is connected here."}, nil
		}
		if err := cp.UnbindGuildServer(ctx, cur.AccountId, serverID); err != nil {
			return guildReply{}, err
		}
		host := cur.Hostname
		if host == "" {
			host = serverID
		}
		return guildReply{text: fmt.Sprintf("Unbound **%s** from this Discord.", host)}, nil

	case "gdone":
		return guildReply{text: "Setup saved."}, nil

	default:
		return guildReply{text: "Unknown action."}, nil
	}
}

// bindAndRenderGuildConfig calls BindGuildServer and, on success, re-renders
// the config view from the resulting binding plus the account's server list.
func bindAndRenderGuildConfig(ctx context.Context, cp CP, uid, serverID, guildID, channel string, roles []string) (guildReply, error) {
	binding, err := cp.BindGuildServer(ctx, uid, serverID, guildID, channel, roles)
	if err != nil {
		return guildReply{}, err
	}
	servers, _ := cp.ListServers(ctx, binding.AccountId)
	return guildReply{comps: renderGuildSetup(binding, servers)}, nil
}

// setupLookupFailed is the honest ephemeral reply when the current binding
// can't be loaded: no mutation happened, the admin just retries.
const setupLookupFailed = "Couldn't load the current setup. Try again in a moment."

// currentGuildBinding looks up guildID's existing binding for serverID.
// (nil, nil) means genuinely not found; a non-nil error means the lookup
// itself failed and MUST NOT be treated as "no binding" — BindGuildServer is
// a full upsert (Task 3), so gchan/grole proceeding on a failed lookup would
// silently wipe the field they're not touching, and gunb would falsely
// report nothing is connected.
func currentGuildBinding(ctx context.Context, cp CP, guildID, serverID string) (*pb.GuildBinding, error) {
	bindings, err := cp.GetGuildBindings(ctx, guildID)
	if err != nil {
		return nil, err
	}
	for _, b := range bindings {
		if b.ServerId == serverID {
			return b, nil
		}
	}
	return nil, nil
}

// handleSetup is the discordgo glue for /setup: pulls the interaction's
// guild/permission/option state, defers to setupCommand's pure logic, and
// sends the result ephemerally.
func (b *Bot) handleSetup(ctx context.Context, i *discordgo.InteractionCreate) {
	out, err := setupCommand(ctx, b.cp, userID(i), i.GuildID, hasManageServer(i), optString(i, "code"))
	if err != nil {
		b.reply(i, mapError(err))
		return
	}
	if out.comps != nil {
		b.respondV2(i, out.comps, false)
		return
	}
	b.reply(i, out.text)
}

// handleGuildComponent is the discordgo glue for g* component clicks:
// defers to guildComponent's pure logic and sends the result ephemerally,
// updating the message the component is attached to.
func (b *Bot) handleGuildComponent(ctx context.Context, i *discordgo.InteractionCreate, action, serverID string) {
	data := i.MessageComponentData()
	out, err := guildComponent(ctx, b.cp, userID(i), i.GuildID, action, serverID, data.Values, hasManageServer(i))
	if err != nil {
		b.reply(i, mapError(err))
		return
	}
	if out.comps != nil {
		b.respondV2(i, out.comps, true)
		return
	}
	b.reply(i, out.text)
}

// statusCooldownWindow is the minimum gap between two public /status posts in
// the same channel — repeated posts within the window would spam the channel
// with duplicate live status, so only the first gets the public embed.
const statusCooldownWindow = 10 * time.Second

// statusCooldown rate-limits public /status posts per Discord channel.
// Injectable clock (now) so tests never sleep.
type statusCooldown struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time
}

func newStatusCooldown() *statusCooldown {
	return &statusCooldown{last: make(map[string]time.Time), now: time.Now}
}

// allow reports whether a /status call in channelID may proceed right now. A
// true result stamps the current time, so it's the NEXT call within the
// window that gets rejected, not this one.
func (c *statusCooldown) allow(channelID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if last, ok := c.last[channelID]; ok && now.Sub(last) < statusCooldownWindow {
		return false
	}
	c.last[channelID] = now
	return true
}

// guildStatusResult is what guildStatusCommand computes, decoupled from
// discordgo so it's directly unit-testable (same rationale as guildReply for
// setupCommand/guildComponent). Exactly one of cooldownHit, errText, or comps
// is meaningful when handled is true.
type guildStatusResult struct {
	handled     bool                         // false => no usable binding (or a DM); fall through to the legacy owner path
	cooldownHit bool                         // true => reply with the ephemeral cooldown nudge, no public post
	errText     string                       // non-empty => reply with this ephemeral text, no public post
	comps       []discordgo.MessageComponent // the public view to post
}

// guildStatusCommand implements /status's public guild-binding path: any
// guild member — linked or not — gets an honest, read-only status view for
// the guild's bound server. The binding itself is the authorization, so this
// NEVER calls ResolveAccount; metrics are fetched with the BINDING's own
// account (binding.AccountId), not any resolved caller account. With no
// hostOpt, defaults to the guild's first binding; a non-empty hostOpt must
// name one of the bindings' hostnames (in any case), or it's an honest "no
// such server" error — never a silent fallback to a different bound server.
func guildStatusCommand(ctx context.Context, cp CP, cd *statusCooldown, guildID, channelID, hostOpt string) guildStatusResult {
	if guildID == "" {
		return guildStatusResult{handled: false}
	}
	bindings, err := cp.GetGuildBindings(ctx, guildID)
	if err != nil || len(bindings) == 0 {
		return guildStatusResult{handled: false}
	}

	binding, ok := pickGuildBinding(bindings, hostOpt)
	if !ok {
		return guildStatusResult{handled: true, errText: "No such server. Try `/servers`."}
	}

	if !cd.allow(channelID) {
		return guildStatusResult{handled: true, cooldownHit: true}
	}

	servers, err := cp.ListServers(ctx, binding.AccountId)
	if err != nil {
		return guildStatusResult{handled: true, errText: mapError(err)}
	}
	srv := pickByID(servers, binding.ServerId)
	if srv == nil {
		return guildStatusResult{handled: true, errText: "No such server. Try `/servers`."}
	}
	m, _ := cp.GetServerMetrics(ctx, binding.AccountId, srv.Id)
	return guildStatusResult{handled: true, comps: renderGuildStatus(srv, m)}
}

// guildAutocompleteChoices turns a guild's bindings into autocomplete
// choices for the `server` option, capped at Discord's 25-choice limit —
// used before ResolveAccount so an unlinked guild member still gets
// suggestions for /status.
func guildAutocompleteChoices(bindings []*pb.GuildBinding) []*discordgo.ApplicationCommandOptionChoice {
	var choices []*discordgo.ApplicationCommandOptionChoice
	for _, bd := range bindings {
		if len(choices) >= 25 {
			break
		}
		choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: bd.Hostname, Value: bd.Hostname})
	}
	return choices
}

// pickGuildBinding selects the binding a guild-scoped command should operate
// on: an empty hostOpt defaults to the first binding (callers only invoke this
// with a non-empty bindings slice), a non-empty hostOpt must name one of the
// bindings' hostnames (in any case — see sameHost) — a miss is reported as
// ok=false rather than silently falling back to a DIFFERENT bound server than
// the one asked for. Shared by guildStatusCommand and whitelistCommand.
func pickGuildBinding(bindings []*pb.GuildBinding, hostOpt string) (binding *pb.GuildBinding, ok bool) {
	if strings.TrimSpace(hostOpt) == "" {
		if len(bindings) == 0 {
			return nil, false
		}
		return bindings[0], true
	}
	for _, bd := range bindings {
		if sameHost(hostOpt, bd.Hostname) {
			return bd, true
		}
	}
	return nil, false
}

// ---- /whitelist add|remove (Task 11) --------------------------------------

// nickRe pre-validates a Minecraft username on the bot side before ever
// calling the control plane — the same rule the CP itself enforces
// (internal/api/discordguild.go nickRe): Mojang's 3-16 char ASCII
// letters/digits/underscore rule. This is a fast, honest local refusal for
// the common case of a typo'd name, not a security boundary — the CP
// re-validates regardless.
var nickRe = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)

// validNick reports whether nick is a syntactically valid Minecraft username.
func validNick(nick string) bool {
	return nickRe.MatchString(nick)
}

// whitelistResult is what whitelistCommand computes, decoupled from
// discordgo (same rationale as guildReply/guildStatusResult). ephemeral
// distinguishes a refusal/error (shown only to the invoking moderator) from a
// success (posted publicly, mentioning only that moderator).
type whitelistResult struct {
	ephemeral bool
	text      string
}

// rolesOverlap reports whether any of memberRoles is in allowed. An empty
// allowed list (no whitelist roles configured on the binding) never
// overlaps — only Manage Server authorizes in that case.
func rolesOverlap(memberRoles, allowed []string) bool {
	if len(allowed) == 0 {
		return false
	}
	set := make(map[string]bool, len(allowed))
	for _, r := range allowed {
		set[r] = true
	}
	for _, r := range memberRoles {
		if set[r] {
			return true
		}
	}
	return false
}

// whitelistRoleGateText is the ephemeral refusal for a /whitelist caller with
// neither Manage Server nor one of the binding's configured roles. Rendering
// the role ids as literal <@&id> mentions is safe here — the reply is always
// ephemeral, so Discord never actually pings the role.
func whitelistRoleGateText(roleIDs []string) string {
	if len(roleIDs) == 0 {
		return "Only Manage Server can manage the whitelist here (no roles configured)."
	}
	mentions := make([]string, len(roleIDs))
	for idx, r := range roleIDs {
		mentions[idx] = "<@&" + r + ">"
	}
	return "You need one of these roles (or Manage Server) to manage the whitelist: " + strings.Join(mentions, " ")
}

// whitelistCommand implements /whitelist add|remove's decision logic:
// resolve the guild's bound server (optionally by hostname, same honest
// pick-by-hostname rule as guildStatusCommand — no silent fallback to a
// different bound server), role-gate the caller (one of
// binding.WhitelistRoleIds, or Manage Server — Manage Server ALWAYS
// authorizes even when roles are configured), pre-validate the nick
// (validNick), then call UpdateWhitelist and map any error via
// mapWhitelistError.
func whitelistCommand(ctx context.Context, cp CP, guildID, uid string, memberRoles []string, hasManage bool, action, nick, hostOpt string) whitelistResult {
	if guildID == "" {
		return whitelistResult{ephemeral: true, text: "Run `/whitelist` in your community server, not a DM."}
	}
	bindings, err := cp.GetGuildBindings(ctx, guildID)
	if err != nil {
		// A transient lookup failure is not "no server connected" — same
		// honesty rule as currentGuildBinding.
		return whitelistResult{ephemeral: true, text: setupLookupFailed}
	}
	if len(bindings) == 0 {
		return whitelistResult{ephemeral: true, text: "No server connected. Ask an admin to run `/setup`."}
	}
	binding, ok := pickGuildBinding(bindings, hostOpt)
	if !ok {
		return whitelistResult{ephemeral: true, text: "No such server. Try `/servers`."}
	}

	if !hasManage && !rolesOverlap(memberRoles, binding.WhitelistRoleIds) {
		return whitelistResult{ephemeral: true, text: whitelistRoleGateText(binding.WhitelistRoleIds)}
	}

	if !validNick(nick) {
		return whitelistResult{ephemeral: true, text: "That doesn't look like a Minecraft nickname."}
	}

	output, err := cp.UpdateWhitelist(ctx, binding.ServerId, guildID, action, nick)
	if err != nil {
		return whitelistResult{ephemeral: true, text: mapWhitelistError(err)}
	}
	// The RCON reply is the ground truth (hard rule 5): a call can return
	// with no error yet not have actually changed anything — vanilla answers
	// "That player does not exist" for an unknown/mistyped nick (online-mode)
	// with no error, and "already whitelisted"/"not whitelisted" are no-ops
	// too. Only vanilla's own success phrasing authorizes the public claim;
	// anything else must be relayed ephemerally, verbatim — it's the only
	// honest thing we know.
	if !whitelistOutputConfirmsSuccess(output) {
		return whitelistResult{ephemeral: true, text: output}
	}
	verb := "added to"
	if action == "remove" {
		verb = "removed from"
	}
	return whitelistResult{text: fmt.Sprintf("✅ %s %s the whitelist by <@%s>", nick, verb, uid)}
}

// whitelistOutputConfirmsSuccess reports whether output is vanilla's own
// success phrasing for `whitelist add|remove` — "Added X to the whitelist" /
// "Removed X from the whitelist". Any other reply (unknown player, already/
// not whitelisted, or anything else) is NOT success, regardless of whether
// the RCON call itself returned an error.
func whitelistOutputConfirmsSuccess(output string) bool {
	return strings.Contains(output, "Added") || strings.Contains(output, "Removed")
}

// whitelistSubcommandOptions pulls the invoked add/remove subcommand name and
// its nested nick/server options out of the interaction. /whitelist's schema
// puts the invoked subcommand as the single top-level option
// (i.ApplicationCommandData().Options[0]); nick and server live one level
// deeper, under THAT option's own Options — not the top-level Options
// optString reads for flat commands like /status.
func whitelistSubcommandOptions(i *discordgo.InteractionCreate) (action, nick, server string) {
	data := i.ApplicationCommandData()
	if len(data.Options) == 0 {
		return "", "", ""
	}
	sub := data.Options[0]
	action = sub.Name
	for _, o := range sub.Options {
		switch o.Name {
		case "nick":
			nick = o.StringValue()
		case "server":
			server = o.StringValue()
		}
	}
	return action, nick, server
}

// handleWhitelist is the discordgo glue for /whitelist add|remove: parses the
// subcommand's nick/server options, defers to whitelistCommand's pure logic,
// and either replies ephemerally (refusal/error) or posts the success
// publicly via replyPublic, mentioning only the invoking moderator.
func (b *Bot) handleWhitelist(ctx context.Context, i *discordgo.InteractionCreate) {
	action, nick, host := whitelistSubcommandOptions(i)
	var roles []string
	if i.Member != nil {
		roles = i.Member.Roles
	}
	uid := userID(i)
	res := whitelistCommand(ctx, b.cp, i.GuildID, uid, roles, hasManageServer(i), action, nick, host)
	if res.ephemeral {
		b.reply(i, res.text)
		return
	}
	b.replyPublic(i, res.text, uid)
}
