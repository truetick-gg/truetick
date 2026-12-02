package discordbot

import "github.com/bwmarrin/discordgo"

// BotIntents computes the gateway intents cmd/discordbot requests, gated by
// whether the privileged Message Content intent has been approved in the
// Discord Developer Portal (operator step, docs/ops/discord-setup.md §9.2).
//
// messageContent=false (the default — unset DISCORD_MESSAGE_CONTENT): only
// Guilds + DirectMessages, which slash commands and DMs need and which carry
// no privileged-intent requirement. IntentsGuildMessages is deliberately
// dropped too — without content there is nothing useful to receive from it,
// and requesting it needlessly widens the gateway subscription.
//
// messageContent=true: adds IntentsGuildMessages|IntentMessageContent so the
// Discord->game chat bridge (HandleMessageCreate) can read message text in
// the bound bridge channel. Requesting this without the portal approval
// first makes discordgo's Open() fail on gateway close 4014 ("Disallowed
// intent(s)") — a crash-loop that would take down the whole bot process
// (link/unlink/panel/wallet too), not just the chat bridge. The env gate
// exists so a deploy is safe before that portal step happens: off by
// default, one-way opt-in once the operator has flipped the portal toggle.
func BotIntents(messageContent bool) discordgo.Intent {
	intents := discordgo.IntentsGuilds | discordgo.IntentsDirectMessages
	if messageContent {
		intents |= discordgo.IntentsGuildMessages | discordgo.IntentMessageContent
	}
	return intents
}
