package discordbot

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"mchost/internal/email"
	pb "mchost/internal/genpb/controlplane/v1"
)

// Accent colors mirror web/app/styles/tokens.css (single source of truth):
// --good / --warn / --bad / --text-dim. Honesty invariant: accent = real state,
// a sleeping server is never "good" green.
const (
	accentGood    = 0x54E088 // --good: running, live
	accentWarn    = 0xF4B14A // --warn: transitional
	accentBad     = 0xF2585D // --bad:  real problem
	accentNeutral = 0x9FB2A6 // --text-dim: dormant / unknown
)

// accentFor maps a lifecycle state to the Container accent color.
func accentFor(state string) int {
	switch state {
	case "running":
		return accentGood
	case "starting", "stopping", "installing":
		return accentWarn
	case "install_failed", "quota_exceeded":
		return accentBad
	default: // stopped, hibernated, unknown
		return accentNeutral
	}
}

// noReadingText is what stands in for a TPS number that was never measured.
// Same em dash the panel tiles, the public /s/<slug> page and the badge use,
// so "no reading" looks the same everywhere a customer might see it.
const noReadingText = "—"

// metricsText formats the live TPS/MSPT/players line, gated on Live (RCON
// tick stats fresh) — or emptyText when metrics are stale/absent. Both
// renderPanel and renderGuildStatus route through this single function so
// they can never drift on when it's honest to show a number: whatever
// staleness contract renderPanel enforces, the public guild view enforces
// identically, because it's the same code.
//
// Live and "TPS exists" are two different questions. Live says the tick stats
// are fresh — MSPT and the player count are real measurements. A TPS reading
// is narrower: the `tick` flavor reports MSPT on the first poll, but the world
// tick counter needs a SECOND poll before it yields a rate, and a world parked
// by pause-when-empty-seconds never yields one at all. In both states Tps is 0
// purely because 0 is the proto3 zero value, and tps_source is the only thing
// that separates that from a core reporting a genuine zero. Printing it as
// "TPS 0.0" here would post a wrong claim about our own product into the
// customer's community channel (renderGuildStatus), so the number is dropped
// while MSPT/players — which are real — are kept.
//
// The tps_source test is an allow-list, not `!= UNSPECIFIED`, matching
// web/lib/tps.ts's hasTPSReading and for the same reason: a value minted by a
// control plane newer than this bot binary must read as "no reading I can
// render". This is the pb-enum twin of serverstats.Sample.HasTPSReading —
// the bot is an API client and never sees the collector's in-process Sample.
func metricsText(m *pb.ServerMetrics, emptyText string) string {
	if m == nil || !m.Live {
		return emptyText
	}
	tps := noReadingText
	switch m.TpsSource {
	case pb.TPSSource_TPS_SOURCE_CORE, pb.TPSSource_TPS_SOURCE_MEASURED:
		tps = fmt.Sprintf("%.1f", m.Tps)
	}
	return fmt.Sprintf("`TPS %s · MSPT %.1fms · %d online`", tps, m.Mspt, m.Players)
}

const cidPrefix = "srv"

// customID encodes a panel action + server id into a component custom_id
// ("srv|<action>|<serverID>"). serverID may be empty (e.g. the wallet button).
func customID(action, serverID string) string {
	return cidPrefix + "|" + action + "|" + serverID
}

// parseCustomID is the inverse of customID. ok is false for any id we didn't mint.
func parseCustomID(s string) (action, serverID string, ok bool) {
	parts := strings.SplitN(s, "|", 3)
	if len(parts) != 3 || parts[0] != cidPrefix || parts[1] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// PanelView is everything renderPanel needs. MarkPNG "" omits the thumbnail
// (graceful degradation). Err, when non-empty, surfaces a friendly RPC error.
type PanelView struct {
	Server   *pb.Server
	Metrics  *pb.ServerMetrics
	Servers  []*pb.Server
	PanelURL string
	MarkPNG  string
	Err      string
}

// renderPanel builds the single-Container V2 control panel for one server.
func renderPanel(v PanelView) []discordgo.MessageComponent {
	s := v.Server
	accent := accentFor(s.State)

	// Header: name + state, with the connect address (public hostname, never s.Addr).
	headerText := discordgo.TextDisplay{Content: fmt.Sprintf(
		"**%s** — %s\nConnect: `%s` (default port 25565)", s.Hostname, s.State, s.Hostname)}

	var header discordgo.MessageComponent = headerText
	if v.MarkPNG != "" {
		header = discordgo.Section{
			Components: []discordgo.MessageComponent{headerText},
			Accessory:  discordgo.Thumbnail{Media: discordgo.UnfurledMediaItem{URL: v.MarkPNG}},
		}
	}

	metrics := metricsText(v.Metrics, "Live metrics: — (no live data right now)")

	divider := true
	sep := discordgo.Separator{Divider: &divider}

	inner := []discordgo.MessageComponent{header, sep, discordgo.TextDisplay{Content: metrics}}
	if v.Err != "" {
		inner = append(inner, discordgo.TextDisplay{Content: "Note: " + v.Err})
	}
	inner = append(inner, sep)
	if row, ok := serverSelect(v.Servers, s.Id); ok {
		inner = append(inner, row)
	}
	inner = append(inner, buttonsFor(s.State, s.Id), linkRow(v.PanelURL, s.Id))
	inner = append(inner, discordgo.TextDisplay{Content: "-# TrueTick · truetick.gg"})

	return []discordgo.MessageComponent{discordgo.Container{AccentColor: &accent, Components: inner}}
}

// buttonsFor renders the action row with state-aware disabling, mapping Discord
// button styles to DS roles (Start=primary, Stop=danger, Restart/Refresh=ghost).
func buttonsFor(state, serverID string) discordgo.ActionsRow {
	running := state == "running"
	blocked := state == "starting" || state == "stopping" || state == "installing" ||
		state == "install_failed" || state == "quota_exceeded"
	canStart := !running && !blocked // stopped / hibernated
	b := func(action, label string, style discordgo.ButtonStyle, disabled bool) discordgo.Button {
		return discordgo.Button{Label: label, Style: style, CustomID: customID(action, serverID), Disabled: disabled}
	}
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		b("start", "Start", discordgo.SuccessButton, !canStart),
		b("stop", "Stop", discordgo.DangerButton, !running),
		b("restart", "Restart", discordgo.SecondaryButton, !running),
		b("refresh", "Refresh", discordgo.SecondaryButton, false),
	}}
}

// serverSelect builds a server-switch menu; ok is false for fewer than 2 servers.
func serverSelect(servers []*pb.Server, currentID string) (discordgo.ActionsRow, bool) {
	if len(servers) < 2 {
		return discordgo.ActionsRow{}, false
	}
	var opts []discordgo.SelectMenuOption
	for _, s := range servers {
		if len(opts) >= 25 { // Discord caps select options at 25
			break
		}
		opts = append(opts, discordgo.SelectMenuOption{
			Label: s.Hostname, Value: s.Id, Description: s.State, Default: s.Id == currentID,
		})
	}
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
		MenuType: discordgo.StringSelectMenu, CustomID: customID("select", ""),
		Placeholder: "Switch server", Options: opts,
	}}}, true
}

// linkRow renders the wallet button + the link-out to the web panel.
// linkRow renders the wallet button + the link-out to the web panel.
// walletServerID is stamped on the Wallet button so the wallet view's Back
// button can return to the originating screen (a server panel, or "" = servers
// list).
func linkRow(panelURL, walletServerID string) discordgo.ActionsRow {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "Wallet", Style: discordgo.SecondaryButton, CustomID: customID("wallet", walletServerID)},
		discordgo.Button{Label: "Open panel ↗", Style: discordgo.LinkButton, URL: panelURL},
	}}
}

// brandContainer wraps body components in a neutral-accent Container with the
// brand thumbnail header — the shared chrome for non-panel views.
func brandContainer(title string, body []discordgo.MessageComponent, markPNG string) []discordgo.MessageComponent {
	accent := accentNeutral
	headerText := discordgo.TextDisplay{Content: "**" + title + "**"}
	var header discordgo.MessageComponent = headerText
	if markPNG != "" {
		header = discordgo.Section{
			Components: []discordgo.MessageComponent{headerText},
			Accessory:  discordgo.Thumbnail{Media: discordgo.UnfurledMediaItem{URL: markPNG}},
		}
	}
	divider := true
	inner := append([]discordgo.MessageComponent{header, discordgo.Separator{Divider: &divider}}, body...)
	inner = append(inner, discordgo.TextDisplay{Content: "-# TrueTick · truetick.gg"})
	return []discordgo.MessageComponent{discordgo.Container{AccentColor: &accent, Components: inner}}
}

// renderServersV2 lists the account's servers + a switch select (2+).
func renderServersV2(servers []*pb.Server, panelURL, markPNG string) []discordgo.MessageComponent {
	if len(servers) == 0 {
		return brandContainer("Your servers", []discordgo.MessageComponent{
			discordgo.TextDisplay{Content: "You have no servers yet. Create one in the panel."},
			linkRow(panelURL, ""),
		}, markPNG)
	}
	var b strings.Builder
	for _, s := range servers {
		fmt.Fprintf(&b, "• **%s** — %s\n", s.Hostname, s.State)
	}
	body := []discordgo.MessageComponent{discordgo.TextDisplay{Content: b.String()}}
	if row, ok := serverSelect(servers, ""); ok {
		body = append(body, row)
	}
	body = append(body, linkRow(panelURL, ""))
	return brandContainer("Your servers", body, markPNG)
}

// renderWalletV2 shows balance + recent ledger, a Back button to the origin
// screen, and the top-up link-out. backServerID is the server panel to return
// to ("" → the servers list), so the user is never stranded on the wallet view.
func renderWalletV2(w *pb.Wallet, ledger []*pb.LedgerEntry, panelURL, markPNG, backServerID string) []discordgo.MessageComponent {
	var b strings.Builder
	fmt.Fprintf(&b, "Balance: **%s**\n", usd(w.BalanceMicros))
	if len(ledger) > 0 {
		b.WriteString("Recent:\n")
		for i, e := range ledger {
			if i >= 5 {
				break
			}
			fmt.Fprintf(&b, "• %s %s\n", e.Kind, usd(e.AmountMicros))
		}
	}
	nav := discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "Back", Style: discordgo.SecondaryButton, CustomID: customID("back", backServerID)},
		discordgo.Button{Label: "Open panel ↗", Style: discordgo.LinkButton, URL: panelURL},
	}}
	return brandContainer("Wallet", []discordgo.MessageComponent{
		discordgo.TextDisplay{Content: b.String()},
		nav,
	}, markPNG)
}

// payloadUSD is the amount a notification's payload carries under name, as
// the email shows it: from the µ$ key (<name>Micros), rounded half up to the
// cent in integer arithmetic (email.FormatMicroUSD), so a DM and an email
// about the same money show the same cents — the pre-formatted <name>Usd
// string is float "%.2f", which can be a cent lower. A row queued before the
// µ$ key existed falls back to that string.
func payloadUSD(p map[string]string, name string) string {
	if v, err := strconv.ParseInt(p[name+"Micros"], 10, 64); err == nil {
		return email.FormatMicroUSD(v)
	}
	return "$" + p[name+"Usd"]
}

// renderNotificationV2 renders an outbox notification as a branded V2 container,
// accent by event (woke=good, slept=neutral, low_balance=warn). Honest: a sleep
// notice is neutral, not green.
func renderNotificationV2(p *pb.Notification) []discordgo.MessageComponent {
	host := p.Payload["hostname"]
	var title, body string
	accent := accentNeutral
	switch p.Kind {
	case "server_woke":
		accent, title, body = accentGood, "Server running", fmt.Sprintf("**%s** is now running.", host)
	case "server_slept":
		accent, title = accentNeutral, "Server asleep"
		if p.Payload["wakeOnJoin"] == "false" { // the owner chose manual start only
			body = fmt.Sprintf("**%s** went to sleep. Wake-on-join is off for it, so start it from the panel.", host)
		} else {
			body = fmt.Sprintf("**%s** went to sleep (scale-to-zero). It wakes on the next join.", host)
		}
	case "low_balance":
		// The balance and runway are the billers' own figures (runwayMinutes,
		// internal/billing runOut); rows from before the runway carry only the
		// balance, and get no estimate rather than an invented one.
		accent, title = accentWarn, "Low balance"
		body = fmt.Sprintf("Your balance is %s.", payloadUSD(p.Payload, "balance"))
		if mins, err := strconv.Atoi(p.Payload["runwayMinutes"]); err == nil && mins >= 0 {
			body += " If the servers running now keep running, it runs out " + email.RunwayPhrase(mins) + " and they stop."
		} else {
			body += " When it reaches $0, running servers stop."
		}
		body += " Top up in your wallet to keep them running."
	case "server_stopped_no_balance":
		// A billing stop: no automatic restart, the wake gate needs a balance
		// above $0, and a join brings it back only with wake-on-join on — an
		// older row without the flag gets the panel, never a guess.
		who := "A server on your account"
		if host != "" {
			who = "**" + host + "**"
		}
		how := "start it from the panel"
		if p.Payload["wakeOnJoin"] == "true" {
			how = "start it from the panel or have a player join"
		}
		accent, title, body = accentBad, "Server stopped: balance reached $0",
			fmt.Sprintf("%s stopped because your balance reached $0. It won't start again by itself: top up so your balance is above $0, then %s.", who, how)
	case "autotopup_link":
		accent, title, body = accentWarn, "Balance running low",
			fmt.Sprintf("Your balance is $%s. You asked for a top-up link when it runs low. Open Wallet → Auto top-up in the panel to top up $%s or turn this off. Nothing is charged automatically.",
				p.Payload["balanceUsd"], p.Payload["amountUsd"])
	case "free_hours_exhausted":
		// The reaper's rule, not "Your world is safe.": a free server nobody
		// starts for 30 days is backed up and removed (email.FreeReapRule).
		accent, title, body = accentWarn, "Free hours used up",
			fmt.Sprintf("**%s** is asleep because this month's %s free hours are used. It wakes on the next join after the 1st. To keep playing sooner, switch it to a paid plan in the panel. Your world is kept, but %s.",
				host, p.Payload["grantHours"], email.FreeReapRule)
	case "spend_cap_reached":
		accent, title, body = accentWarn, "Monthly spend cap reached",
			fmt.Sprintf("Your metered servers hit your %s monthly cap and are asleep. Raise the cap in your wallet or wait for the automatic reset on the 1st. Either way, the next join wakes them up. Your worlds are safe: nothing is deleted.",
				payloadUSD(p.Payload, "cap"))
	case "spend_cap_warning":
		// Real spend and cap as the meter read them; like spend_cap_reached,
		// never a top-up (it cannot lift a cap).
		accent, title, body = accentWarn, "Close to your monthly spend cap",
			fmt.Sprintf("Your metered servers have used %s of your %s monthly spend cap. When their spending reaches the cap, they go to sleep and can't be started until you raise the cap in your wallet or it resets on the 1st.",
				payloadUSD(p.Payload, "spent"), payloadUSD(p.Payload, "cap"))
	case "terms_change":
		// The Terms §8 notice (announce-terms) is sent by email only — the
		// notifier never DMs it (deliverOnce); this rendering is what a DM
		// would say if that changed. A day that can't be read is named as
		// "soon", never guessed.
		day := "soon"
		if d, err := time.Parse("2006-01-02", p.Payload["effective"]); err == nil {
			day = "on " + d.Format("January 2, 2006")
		}
		title = "Changes to our Terms and Privacy Policy " + day
		body = "A paid server that hasn't run for 60 days may be deleted. We email its owner at least 7 days before and keep a final backup of its files, which we can restore on request; the wallet balance isn't affected. The 60 days count from when the server last ran. The new wording: https://truetick.gg/terms (section 5) and https://truetick.gg/privacy."
	case "guild_binding_broken":
		accent, title, body = accentBad, "Discord link broken", fmt.Sprintf(
			"Your Discord community link for **%s** stopped working: the bot was removed or the "+
				"channel was deleted. Run `/setup` in your guild to reconnect.", host)
	case "discount_expiring":
		accent, title, body = accentWarn, "Partner discount ending",
			fmt.Sprintf("Your %s%% partner discount ends on %s. Renewal happens at the check-in: message us before then. Nothing stops.",
				p.Payload["percent"], p.Payload["untilDate"])
	case "discount_ended":
		accent, title, body = accentNeutral, "Partner discount ended",
			fmt.Sprintf("Your %s%% partner discount ended on %s. Servers now bill at the public rate shown in the panel. Nothing was stopped.",
				p.Payload["percent"], p.Payload["untilDate"])
	case "ram_resized":
		// Inserted by an admin resize (internal/api/admin_ops.go); rows from
		// before it carried the hostname name no server.
		whose := "your server's"
		if host != "" {
			whose = "**" + host + "**'s"
		}
		accent, title, body = accentNeutral, "RAM changed",
			fmt.Sprintf("TrueTick support changed %s RAM from %s MB to %s MB.", whose, p.Payload["old"], p.Payload["new"])
	case "contribution_decision":
		// Mirrors email.ContributionDecisionContent: an approval states the
		// exact credit that moved, a rejection the reason and no money.
		kind := p.Payload["kind"]
		if p.Payload["approved"] == "true" {
			accent, title = accentGood, "Contribution approved"
			body = fmt.Sprintf("Thanks! Your %s was approved.", kind)
			if v, err := strconv.ParseInt(p.Payload["rewardMicros"], 10, 64); err == nil && v > 0 {
				body = fmt.Sprintf("Thanks! Your %s was approved and %s in hosting credit is on your balance.", kind, email.FormatMicroUSD(v))
			}
			body += " Credit is spent on hosting only: it cannot be withdrawn or refunded."
		} else {
			accent, title, body = accentNeutral, "Contribution not approved",
				fmt.Sprintf("Your %s was reviewed and not approved.\nReason: %s\nYou can fix it and submit again.", kind, p.Payload["reason"])
		}
	default:
		// A kind without its own case yet: claim nothing beyond "something
		// happened", and name the server only when there is one to name.
		title = "Update"
		if host != "" {
			body = fmt.Sprintf("There's an update for **%s**.", host)
		} else {
			body = "There's an update on your account."
		}
	}
	header := discordgo.TextDisplay{Content: "**" + title + "**"}
	div := true
	return []discordgo.MessageComponent{discordgo.Container{AccentColor: &accent, Components: []discordgo.MessageComponent{
		header,
		discordgo.Separator{Divider: &div},
		discordgo.TextDisplay{Content: body},
		discordgo.TextDisplay{Content: "-# TrueTick · truetick.gg"},
	}}}
}
