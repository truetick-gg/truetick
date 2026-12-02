package discordbot

import (
	"testing"

	"github.com/bwmarrin/discordgo"
)

// botIntents must stay deploy-inert by default: without the privileged
// Message Content intent approved in the Discord portal, requesting it
// unconditionally makes dg.Open() fail on gateway close 4014 ("Disallowed
// intent(s)") -> log.Fatal -> crash-loop that takes down bot-A too (link,
// panel, wallet — everything). messageContent=false must never request
// IntentsGuildMessages|IntentMessageContent.
func TestBotIntentsWithoutMessageContent(t *testing.T) {
	got := BotIntents(false)
	want := discordgo.IntentsGuilds | discordgo.IntentsDirectMessages
	if got != want {
		t.Fatalf("BotIntents(false) = %v, want %v (no privileged intents)", got, want)
	}
	if got&discordgo.IntentMessageContent != 0 {
		t.Fatal("BotIntents(false) must never request the privileged Message Content intent")
	}
	if got&discordgo.IntentsGuildMessages != 0 {
		t.Fatal("BotIntents(false) must not request IntentsGuildMessages either — no message events without content")
	}
}

func TestBotIntentsWithMessageContent(t *testing.T) {
	got := BotIntents(true)
	want := discordgo.IntentsGuilds | discordgo.IntentsDirectMessages |
		discordgo.IntentsGuildMessages | discordgo.IntentMessageContent
	if got != want {
		t.Fatalf("BotIntents(true) = %v, want %v", got, want)
	}
}
