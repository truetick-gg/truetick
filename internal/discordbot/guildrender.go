package discordbot

import (
	"fmt"
	"strings"

	"github.com/bwmarrin/discordgo"
	pb "mchost/internal/genpb/controlplane/v1"
)

// renderGuildServerSelect is step one of /setup for a linked owner with no
// code: pick which of the account's servers to connect to this guild. The
// chosen value comes back as the gsel component's Values[0].
func renderGuildServerSelect(servers []*pb.Server) []discordgo.MessageComponent {
	var opts []discordgo.SelectMenuOption
	for _, s := range servers {
		if len(opts) >= 25 { // Discord caps select options at 25
			break
		}
		opts = append(opts, discordgo.SelectMenuOption{Label: s.Hostname, Value: s.Id, Description: s.State})
	}
	row := discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
		MenuType: discordgo.StringSelectMenu, CustomID: customID("gsel", ""),
		Placeholder: "Choose a server to connect", Options: opts,
	}}}
	return brandContainer("Connect a server", []discordgo.MessageComponent{
		discordgo.TextDisplay{Content: "Pick which TrueTick server to connect to this Discord."},
		row,
	}, "")
}

// renderGuildSetup shows a guild binding's CURRENT config: the bridge
// channel (or an honest "bridge off"), whitelist roles (or "Manage Server
// only"), controls to change either, and Unbind/Done. BindGuildServer and
// RedeemGuildCode are both full upserts (Task 3) — this always reflects what
// is actually stored right now, never a stale pre-update value. servers is
// used only as a hostname fallback when the binding's own Hostname (joined
// server-side for autocomplete/UX) is unset.
func renderGuildSetup(b *pb.GuildBinding, servers []*pb.Server) []discordgo.MessageComponent {
	host := b.Hostname
	if host == "" {
		for _, s := range servers {
			if s.Id == b.ServerId {
				host = s.Hostname
				break
			}
		}
	}
	if host == "" {
		host = b.ServerId
	}

	channel := "bridge off (no chat relay)"
	if b.BridgeChannelId != "" {
		channel = "<#" + b.BridgeChannelId + ">"
	}
	roles := "Manage Server only"
	if len(b.WhitelistRoleIds) > 0 {
		mentions := make([]string, len(b.WhitelistRoleIds))
		for i, r := range b.WhitelistRoleIds {
			mentions[i] = "<@&" + r + ">"
		}
		roles = strings.Join(mentions, ", ")
	}

	body := []discordgo.MessageComponent{
		discordgo.TextDisplay{Content: fmt.Sprintf(
			"**%s** is connected to this Discord.\nBridge channel: %s\nWhitelist roles: %s",
			host, channel, roles)},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			MenuType: discordgo.ChannelSelectMenu, CustomID: customID("gchan", b.ServerId),
			Placeholder:  "Set bridge channel",
			ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText},
		}}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			MenuType: discordgo.RoleSelectMenu, CustomID: customID("grole", b.ServerId),
			Placeholder: "Set whitelist roles", MaxValues: 10,
		}}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Unbind", Style: discordgo.DangerButton, CustomID: customID("gunb", b.ServerId)},
			discordgo.Button{Label: "Done", Style: discordgo.SuccessButton, CustomID: customID("gdone", b.ServerId)},
		}},
	}
	return brandContainer("Discord setup", body, "")
}

// renderGuildStatus builds the PUBLIC, read-only status view /status posts to
// the channel via a guild binding: any member can see it (the binding is the
// authorization), but nobody can act on it, so it carries no lifecycle
// buttons — a link-out to the brand site instead of the ephemeral panel's
// wallet/switch controls. Accent-by-state and the metrics line (metricsText,
// which enforces both the staleness gate and the tps_source gate) are the
// exact same functions renderPanel uses, so this view can never show a number
// the owner's own panel wouldn't also show — including a TPS that was never
// measured, which reads as "—" in both.
func renderGuildStatus(srv *pb.Server, m *pb.ServerMetrics) []discordgo.MessageComponent {
	accent := accentFor(srv.State)

	// Honest: a sleeping server gets its own copy naming the wake mechanism,
	// never a bare "hibernated" label with no explanation of what happens next.
	// When wake-on-join is off, a join no longer wakes the server (it gets an
	// honest kick instead), so the guild must not be told to just join it.
	stateLine := srv.State
	if srv.State == "hibernated" {
		if srv.WakeOnJoin {
			stateLine = "💤 Sleeping: join to wake it"
		} else {
			stateLine = "💤 Sleeping: a server operator starts it from the panel"
		}
	}
	header := discordgo.TextDisplay{Content: fmt.Sprintf(
		"**%s** — %s\nConnect: `%s` (default port 25565)", srv.Hostname, stateLine, srv.Hostname)}

	divider := true
	sep := discordgo.Separator{Divider: &divider}
	metrics := metricsText(m, "Metrics not available.")

	inner := []discordgo.MessageComponent{
		header,
		sep,
		discordgo.TextDisplay{Content: metrics},
		sep,
		discordgo.TextDisplay{Content: "-# Powered by TrueTick"},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "truetick.gg", Style: discordgo.LinkButton, URL: "https://truetick.gg"},
		}},
	}
	return []discordgo.MessageComponent{discordgo.Container{AccentColor: &accent, Components: inner}}
}
