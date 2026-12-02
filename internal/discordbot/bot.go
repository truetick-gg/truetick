package discordbot

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// Bot is the discordgo glue: a thin adapter that resolves the account from the
// Discord user, calls the control-plane via CP, and replies ephemerally. All
// non-trivial logic lives in format.go / notify.go (which are unit-tested).
type Bot struct {
	cp             CP
	dg             *discordgo.Session
	panelURL       string
	markPNG        string
	statusCooldown *statusCooldown

	// Discord→game chat bridge (Task 12). bridge is nil until SetBridge is
	// called (Task 13's wiring, once the bridge.Manager exists) — a nil
	// bridge makes HandleMessageCreate a no-op, so the bot can run before the
	// bridge feature is wired. react is injectable (like Notifier.send) so
	// tests capture reactions without a live discordgo session; New wires it
	// to the real session.
	bridge  BridgeLookup
	limiter *userLimiter
	react   func(channelID, messageID, emoji string) error
}

func New(cp CP, dg *discordgo.Session, panelURL, markPNG string) *Bot {
	b := &Bot{cp: cp, dg: dg, panelURL: panelURL, markPNG: markPNG,
		statusCooldown: newStatusCooldown(), limiter: newUserLimiter(time.Now)}
	b.react = b.reactSender()
	return b
}

// commands is the slash-command schema (server option uses autocomplete).
var commands = []*discordgo.ApplicationCommand{
	{Name: "link", Description: "Link your TrueTick account", Options: []*discordgo.ApplicationCommandOption{
		{Type: discordgo.ApplicationCommandOptionString, Name: "code", Description: "Code from the panel", Required: true},
	}},
	{Name: "unlink", Description: "Unlink your TrueTick account"},
	{Name: "panel", Description: "Open the server control panel", Options: []*discordgo.ApplicationCommandOption{{
		Type: discordgo.ApplicationCommandOptionString, Name: "server",
		Description: "Server hostname (optional)", Required: false, Autocomplete: true,
	}}},
	{Name: "servers", Description: "List your servers"},
	{Name: "status", Description: "Show a server's status", Options: serverOption()},
	{Name: "start", Description: "Start a server", Options: serverOption()},
	{Name: "stop", Description: "Stop a server", Options: serverOption()},
	{Name: "restart", Description: "Restart a server", Options: serverOption()},
	{Name: "wallet", Description: "Show your balance"},
	{Name: "setup", Description: "Connect a TrueTick server to this guild",
		DefaultMemberPermissions: &manageServerPerm,
		Options: []*discordgo.ApplicationCommandOption{{
			Type: discordgo.ApplicationCommandOptionString, Name: "code",
			Description: "Setup code from the panel (optional)", Required: false,
		}}},
	{Name: "whitelist", Description: "Manage the server whitelist",
		// Role gating is ours (binding.WhitelistRoleIds + Manage Server), not
		// Discord's — leave DefaultMemberPermissions nil so any guild member
		// can invoke it; whitelistCommand does the authorization.
		DefaultMemberPermissions: nil,
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "add",
				Description: "Add a player to the whitelist", Options: whitelistArgs()},
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "remove",
				Description: "Remove a player from the whitelist", Options: whitelistArgs()},
		}},
}

func serverOption() []*discordgo.ApplicationCommandOption {
	return []*discordgo.ApplicationCommandOption{{
		Type: discordgo.ApplicationCommandOptionString, Name: "server",
		Description: "Server hostname", Required: true, Autocomplete: true,
	}}
}

// whitelistArgs is the shared option set for /whitelist add and /whitelist
// remove: a required nick plus an optional, autocomplete server hostname
// (for guilds with more than one bound server).
func whitelistArgs() []*discordgo.ApplicationCommandOption {
	return []*discordgo.ApplicationCommandOption{
		{Type: discordgo.ApplicationCommandOptionString, Name: "nick",
			Description: "Minecraft username", Required: true},
		{Type: discordgo.ApplicationCommandOptionString, Name: "server",
			Description: "Server hostname (optional)", Required: false, Autocomplete: true},
	}
}

// RegisterHandlers wires the interaction handler before dg.Open().
func (b *Bot) RegisterHandlers() {
	b.dg.AddHandler(func(_ *discordgo.Session, i *discordgo.InteractionCreate) {
		switch i.Type {
		case discordgo.InteractionApplicationCommand:
			b.handleCommand(i)
		case discordgo.InteractionApplicationCommandAutocomplete:
			b.handleAutocomplete(i)
		case discordgo.InteractionMessageComponent:
			b.handleComponent(i)
		}
	})
}

// RegisterCommands registers slash commands globally (after Open).
func (b *Bot) RegisterCommands() error {
	_, err := b.dg.ApplicationCommandBulkOverwrite(b.dg.State.User.ID, "", commands)
	return err
}

// reply sends an ephemeral text response.
func (b *Bot) reply(i *discordgo.InteractionCreate, text string) {
	_ = b.dg.InteractionRespond(i.Interaction, replyResponse(text))
}

// replyResponse builds the response reply sends. Split out from reply so
// the ephemeral flag is unit-testable without a live discordgo session.
func replyResponse(text string) *discordgo.InteractionResponse {
	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Content: text, Flags: discordgo.MessageFlagsEphemeral},
	}
}

// respondV2 replies with Components V2. update=true edits the message the
// component is attached to (button clicks); false sends a fresh ephemeral reply.
func (b *Bot) respondV2(i *discordgo.InteractionCreate, comps []discordgo.MessageComponent, update bool) {
	_ = b.dg.InteractionRespond(i.Interaction, respondV2Response(comps, update))
}

// respondV2Response builds the response respondV2 sends. Split out from
// respondV2 so the ephemeral flag is unit-testable without a live discordgo
// session.
func respondV2Response(comps []discordgo.MessageComponent, update bool) *discordgo.InteractionResponse {
	typ := discordgo.InteractionResponseChannelMessageWithSource
	if update {
		typ = discordgo.InteractionResponseUpdateMessage
	}
	return &discordgo.InteractionResponse{
		Type: typ,
		Data: &discordgo.InteractionResponseData{
			Flags:      discordgo.MessageFlagsEphemeral | discordgo.MessageFlagsIsComponentsV2,
			Components: comps,
		},
	}
}

// respondV2Public replies with Components V2 WITHOUT the ephemeral flag — the
// public counterpart to respondV2, used by /status's guild-binding path so
// everyone in the channel sees the same honest status the caller does.
func (b *Bot) respondV2Public(i *discordgo.InteractionCreate, comps []discordgo.MessageComponent) {
	_ = b.dg.InteractionRespond(i.Interaction, respondV2PublicResponse(comps))
}

// respondV2PublicResponse builds the response respondV2Public sends. Split
// out so the (deliberately absent) ephemeral flag is unit-testable without a
// live discordgo session — mirrors respondV2Response.
func respondV2PublicResponse(comps []discordgo.MessageComponent) *discordgo.InteractionResponse {
	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:      discordgo.MessageFlagsIsComponentsV2,
			Components: comps,
		},
	}
}

// replyPublic sends a plain (non-V2), public text response, mentioning only
// mentionUserID — the /whitelist success reply so the whole channel sees the
// change, without the invoking moderator's mention pinging anyone else and
// without the whitelisted nick (game data, not a Discord id) accidentally
// resolving as a mention.
func (b *Bot) replyPublic(i *discordgo.InteractionCreate, text, mentionUserID string) {
	_ = b.dg.InteractionRespond(i.Interaction, replyPublicResponse(text, mentionUserID))
}

// replyPublicResponse builds the response replyPublic sends. Split out so
// the (deliberately absent) ephemeral flag and the mention restriction are
// unit-testable without a live discordgo session — mirrors respondV2Response/
// respondV2PublicResponse.
func replyPublicResponse(text, mentionUserID string) *discordgo.InteractionResponse {
	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content:         text,
			AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{mentionUserID}},
		},
	}
}

// buildPanelView gathers the live data renderPanel needs for one server.
func (b *Bot) buildPanelView(ctx context.Context, account string, srv *pb.Server, servers []*pb.Server, errMsg string) PanelView {
	m, _ := b.cp.GetServerMetrics(ctx, account, srv.Id)
	return PanelView{Server: srv, Metrics: m, Servers: servers, PanelURL: b.panelURL, MarkPNG: b.markPNG, Err: errMsg}
}

// handleComponent handles button/select clicks: parse the custom_id, re-verify
// ownership of the clicking user, run the action, and re-render the panel.
func (b *Bot) handleComponent(i *discordgo.InteractionCreate) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	data := i.MessageComponentData()
	action, serverID, ok := parseCustomID(data.CustomID)
	if !ok {
		b.reply(i, "Unknown action.")
		return
	}
	uid := userID(i)

	// Guild config actions (gsel/gchan/grole/gunb/gdone, from the /setup
	// flow) authorize via hasManageServer + CP-side ownership, not via this
	// account's server list — route them before the owner-path checks below.
	// None of the existing actions (start/stop/restart/refresh/select/
	// wallet/back) start with "g" (pinned by TestGuildActionPrefixDoesNot-
	// CollideWithExisting), so this prefix check can't misroute them.
	if strings.HasPrefix(action, "g") {
		b.handleGuildComponent(ctx, i, action, serverID)
		return
	}

	// Wallet needs an account but no server. serverID carries the originating
	// panel so the wallet view's Back button can return there.
	if action == "wallet" {
		acc, err := b.cp.ResolveAccount(ctx, uid)
		if err != nil {
			b.replyAuthErr(i, err)
			return
		}
		w, err := b.cp.GetWallet(ctx, acc)
		if err != nil {
			b.reply(i, mapError(err))
			return
		}
		ledger, _ := b.cp.ListLedger(ctx, acc, 5)
		b.respondV2(i, renderWalletV2(w, ledger, b.panelURL, b.markPNG, serverID), true)
		return
	}

	// Back returns to the previous screen: a server panel (serverID set) or the
	// servers list (serverID ""). Re-verifies ownership for the panel case.
	if action == "back" {
		if serverID == "" {
			acc, err := b.cp.ResolveAccount(ctx, uid)
			if err != nil {
				b.replyAuthErr(i, err)
				return
			}
			servers, err := b.cp.ListServers(ctx, acc)
			if err != nil {
				b.reply(i, mapError(err))
				return
			}
			b.respondV2(i, renderServersV2(servers, b.panelURL, b.markPNG), true)
			return
		}
		account, srv, err := authorizeComponent(ctx, b.cp, uid, serverID)
		if err != nil {
			b.replyAuthErr(i, err)
			return
		}
		servers, _ := b.cp.ListServers(ctx, account)
		b.respondV2(i, renderPanel(b.buildPanelView(ctx, account, srv, servers, "")), true)
		return
	}

	// A select carries the chosen server id in Values[0].
	if action == "select" && len(data.Values) > 0 {
		serverID = data.Values[0]
	}

	account, srv, err := authorizeComponent(ctx, b.cp, uid, serverID)
	if err != nil {
		b.replyAuthErr(i, err)
		return
	}

	var actErr error
	switch action {
	case "start":
		_, actErr = b.cp.StartServer(ctx, account, srv.Id)
	case "stop":
		_, actErr = b.cp.StopServer(ctx, account, srv.Id)
	case "restart":
		_, actErr = b.cp.RestartServer(ctx, account, srv.Id)
	case "refresh", "select":
		// no side effect — just re-render below
	}

	// Re-fetch so the panel reflects the post-action state.
	servers, _ := b.cp.ListServers(ctx, account)
	if s2 := pickByID(servers, srv.Id); s2 != nil {
		srv = s2
	}
	b.respondV2(i, renderPanel(b.buildPanelView(ctx, account, srv, servers, mapError(actErr))), true)
}

// replyAuthErr maps guard/resolve errors to friendly ephemeral text.
func (b *Bot) replyAuthErr(i *discordgo.InteractionCreate, err error) {
	switch {
	case errors.Is(err, errNotOwned):
		b.reply(i, "No such server. Try `/servers`.")
	case status.Code(err) == codes.NotFound:
		b.reply(i, "You're not linked yet. In the panel → Profile → Link Discord, then run `/link <code>` here.")
	default:
		b.reply(i, mapError(err))
	}
}

// userID returns the invoking user's id (works in DM and guild).
func userID(i *discordgo.InteractionCreate) string {
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User.ID
	}
	if i.User != nil {
		return i.User.ID
	}
	return ""
}

func optString(i *discordgo.InteractionCreate, name string) string {
	for _, o := range i.ApplicationCommandData().Options {
		if o.Name == name {
			return o.StringValue()
		}
	}
	return ""
}

func (b *Bot) handleCommand(i *discordgo.InteractionCreate) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	name := i.ApplicationCommandData().Name
	uid := userID(i)

	if name == "link" {
		if _, err := b.cp.RedeemLinkCode(ctx, uid, optString(i, "code")); err != nil {
			b.reply(i, mapError(err))
			return
		}
		b.reply(i, "Linked. Try `/servers`.")
		return
	}

	// /setup is guild-scoped (Manage Server), not account-linking-gated like
	// everything below — an unlinked admin can still use the code path.
	if name == "setup" {
		b.handleSetup(ctx, i)
		return
	}

	// /whitelist is authorized by the guild binding + role gate (or Manage
	// Server), not by the caller's own linked account — same rationale as
	// /setup and the guild-binding /status path below.
	if name == "whitelist" {
		b.handleWhitelist(ctx, i)
		return
	}

	// /status is public when the guild has a bound server: ANY member gets a
	// read-only status view via the binding, no link required — the binding
	// itself is the authorization, not the caller's own account. Not handled
	// (a DM, or a guild with no binding) falls through to the linked-owner
	// /status path below.
	if name == "status" && i.GuildID != "" {
		if b.handleGuildStatus(ctx, i) {
			return
		}
	}

	// Everything else needs a linked account.
	acc, err := b.cp.ResolveAccount(ctx, uid)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			b.reply(i, "You're not linked yet. In the panel → Profile → Link Discord, then run `/link <code>` here.")
			return
		}
		b.reply(i, mapError(err))
		return
	}

	switch name {
	case "unlink":
		if err := b.cp.Unlink(ctx, acc); err != nil {
			b.reply(i, mapError(err))
			return
		}
		b.reply(i, "Unlinked. Run `/link <code>` to reconnect.")
	case "panel":
		servers, err := b.cp.ListServers(ctx, acc)
		if err != nil {
			b.reply(i, mapError(err))
			return
		}
		if len(servers) == 0 {
			b.respondV2(i, renderServersV2(servers, b.panelURL, b.markPNG), false)
			return
		}
		srv, errText := panelTarget(servers, optString(i, "server"))
		if srv == nil {
			b.reply(i, errText)
			return
		}
		b.respondV2(i, renderPanel(b.buildPanelView(ctx, acc, srv, servers, "")), false)
	case "servers":
		servers, err := b.cp.ListServers(ctx, acc)
		if err != nil {
			b.reply(i, mapError(err))
			return
		}
		b.respondV2(i, renderServersV2(servers, b.panelURL, b.markPNG), false)
	case "status", "start", "stop", "restart":
		servers, err := b.cp.ListServers(ctx, acc)
		if err != nil {
			b.reply(i, mapError(err))
			return
		}
		srv := pickServerByHost(servers, optString(i, "server"))
		if srv == nil {
			b.reply(i, "No such server. Try `/servers`.")
			return
		}
		b.handleServerAction(ctx, i, name, acc, srv)
	case "wallet":
		w, err := b.cp.GetWallet(ctx, acc)
		if err != nil {
			b.reply(i, mapError(err))
			return
		}
		ledger, _ := b.cp.ListLedger(ctx, acc, 5)
		// No originating panel from the slash command → Back goes to the servers list.
		b.respondV2(i, renderWalletV2(w, ledger, b.panelURL, b.markPNG, ""), false)
	}
}

// handleServerAction performs the action named on the resolved server. All
// actions (status/start/stop/restart) respond with the panel V2 view so the
// user always sees live state with interactive controls.
func (b *Bot) handleServerAction(ctx context.Context, i *discordgo.InteractionCreate, name, account string, srv *pb.Server) {
	var actErr error
	switch name {
	case "start":
		_, actErr = b.cp.StartServer(ctx, account, srv.Id)
	case "stop":
		_, actErr = b.cp.StopServer(ctx, account, srv.Id)
	case "restart":
		_, actErr = b.cp.RestartServer(ctx, account, srv.Id)
	case "status":
		// no side effect
	}
	servers, _ := b.cp.ListServers(ctx, account)
	if s2 := pickByID(servers, srv.Id); s2 != nil {
		srv = s2
	}
	b.respondV2(i, renderPanel(b.buildPanelView(ctx, account, srv, servers, mapError(actErr))), false)
}

// handleGuildStatus is the discordgo glue for /status's public guild-binding
// path: defers to guildStatusCommand's pure logic and either replies
// ephemerally (cooldown nudge, or an error) or posts the public status view.
// Returns false when the guild has no usable binding, telling handleCommand
// to fall through to the legacy linked-owner /status path.
func (b *Bot) handleGuildStatus(ctx context.Context, i *discordgo.InteractionCreate) bool {
	res := guildStatusCommand(ctx, b.cp, b.statusCooldown, i.GuildID, i.ChannelID, optString(i, "server"))
	if !res.handled {
		return false
	}
	switch {
	case res.cooldownHit:
		b.reply(i, "Try again in a few seconds.")
	case res.errText != "":
		b.reply(i, res.errText)
	default:
		b.respondV2Public(i, res.comps)
	}
	return true
}

// errNotOwned means the targeted server is not in the resolved account's list.
var errNotOwned = errors.New("server not found or not owned")

// authorizeComponent re-verifies, on every button/select click, that the
// clicking Discord user is linked AND owns the targeted server. The interaction
// message is never trusted as proof of ownership.
func authorizeComponent(ctx context.Context, cp CP, discordUserID, serverID string) (account string, srv *pb.Server, err error) {
	account, err = cp.ResolveAccount(ctx, discordUserID)
	if err != nil {
		return "", nil, err
	}
	servers, err := cp.ListServers(ctx, account)
	if err != nil {
		return "", nil, err
	}
	if s := pickByID(servers, serverID); s != nil {
		return account, s, nil
	}
	return account, nil, errNotOwned
}

// sameHost reports whether a `server` option names stored (a hostname or an
// id). Both are stored lower-case — CreateServer refuses mixed case — but a
// hand-typed option keeps whatever case the user typed; only an autocomplete
// pick carries the stored case. Surrounding spaces are ignored; an empty
// option names nothing.
func sameHost(opt, stored string) bool {
	opt = strings.TrimSpace(opt)
	return opt != "" && strings.EqualFold(opt, stored)
}

// pickServerByHost returns the server a `server` option names — by hostname
// or id, see sameHost — or nil.
func pickServerByHost(servers []*pb.Server, host string) *pb.Server {
	for _, s := range servers {
		if sameHost(host, s.Hostname) || sameHost(host, s.Id) {
			return s
		}
	}
	return nil
}

// panelTarget picks the server /panel opens: the first of the account's
// servers when no `server` option was given, otherwise the one it names. A
// name that matches none of them is an honest "No such server" — never a
// silent fallback to a different server, whose Start/Stop/Restart buttons
// would then act on a server nobody asked for.
func panelTarget(servers []*pb.Server, host string) (*pb.Server, string) {
	if strings.TrimSpace(host) == "" && len(servers) > 0 {
		return servers[0], ""
	}
	if s := pickServerByHost(servers, host); s != nil {
		return s, ""
	}
	return nil, "No such server. Try `/servers`."
}

// pickByID returns the server with the given id, or nil.
func pickByID(servers []*pb.Server, id string) *pb.Server {
	for _, s := range servers {
		if s.Id == id {
			return s
		}
	}
	return nil
}

// handleAutocomplete suggests server hostnames for the `server` option:
// defers to autocompleteChoices' pure logic and sends the result. Best-effort
// — an empty list when the user isn't linked or on error.
func (b *Bot) handleAutocomplete(i *discordgo.InteractionCreate) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	name := i.ApplicationCommandData().Name
	choices := autocompleteChoices(ctx, b.cp, name, i.GuildID, userID(i))
	b.respondAutocomplete(i, choices)
}

// usesGuildAutocomplete reports whether name's `server` autocomplete may use
// a guild's bound-server suggestions instead of the caller's own linked
// servers (H2 fix). Scoped to exactly the two commands that are themselves
// authorized by the guild binding rather than the caller's own account —
// /status's public guild-binding path (handleGuildStatus) and /whitelist
// (whitelistCommand) — mirroring their own authorization rationale. Every
// other command with a `server` option (start/stop/restart/panel/...) is
// authorized by authorizeComponent/handleCommand against the CALLING user's
// own account, so its autocomplete must suggest that user's own servers even
// in a guild that happens to have an unrelated bound community server.
func usesGuildAutocomplete(name string) bool {
	return name == "status" || name == "whitelist"
}

// autocompleteChoices computes the `server` option's autocomplete choices,
// decoupled from discordgo (same rationale as guildReply/whitelistResult):
// guildID's bound-server hostnames when usesGuildAutocomplete(name) and the
// guild actually has a binding (mirrors handleGuildStatus falling through to
// the owner path when there's no binding), otherwise the servers owned by
// the account uid resolves to (nil on no-link/error — best-effort, never an
// error reply for mere suggestions).
func autocompleteChoices(ctx context.Context, cp CP, name, guildID, uid string) []*discordgo.ApplicationCommandOptionChoice {
	if guildID != "" && usesGuildAutocomplete(name) {
		if bindings, err := cp.GetGuildBindings(ctx, guildID); err == nil && len(bindings) > 0 {
			return guildAutocompleteChoices(bindings)
		}
	}

	acc, err := cp.ResolveAccount(ctx, uid)
	if err != nil {
		return nil
	}
	servers, _ := cp.ListServers(ctx, acc)
	var choices []*discordgo.ApplicationCommandOptionChoice
	for _, s := range servers {
		choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: s.Hostname, Value: s.Hostname})
		if len(choices) >= 25 { // Discord caps autocomplete at 25
			break
		}
	}
	return choices
}

// respondAutocomplete sends the autocomplete result. Split out so both the
// guild-binding and linked-owner paths share one response call.
func (b *Bot) respondAutocomplete(i *discordgo.InteractionCreate, choices []*discordgo.ApplicationCommandOptionChoice) {
	_ = b.dg.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices},
	})
}
