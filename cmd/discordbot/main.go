// Command discordbot is the TrueTick Discord management bot. It is config-gated:
// without DISCORD_BOT_TOKEN it exits immediately (inert, like the Paddle/crypto
// rails), so the service can be deployed before the token exists.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"

	"mchost/internal/discordbot"
	"mchost/internal/discordbot/bridge"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// run holds the bot lifecycle. It returns errors (rather than log.Fatal'ing)
// so that deferred closes (gRPC conn, discord session) actually run on the
// failure paths — os.Exit, which log.Fatal calls, skips deferred funcs.
func run() error {
	token := os.Getenv("DISCORD_BOT_TOKEN")
	if token == "" {
		log.Println("DISCORD_BOT_TOKEN unset — discord bot disabled, exiting")
		return nil // inert without config, like the Paddle/crypto rails
	}
	apiKey := os.Getenv("MCHOST_API_KEY")
	cpAddr := os.Getenv("CONTROLPLANE_GRPC")
	if apiKey == "" || cpAddr == "" {
		return fmt.Errorf("MCHOST_API_KEY and CONTROLPLANE_GRPC must be set")
	}

	cp, conn, err := discordbot.Dial(cpAddr, apiKey)
	if err != nil {
		return fmt.Errorf("dial control-plane: %w", err)
	}
	defer conn.Close()

	dg, err := discordgo.New("Bot " + token)
	if err != nil {
		return fmt.Errorf("discord session: %w", err)
	}
	// Slash commands + DMs need no privileged intent. The Discord->game half
	// of the chat bridge additionally needs to read message text in the
	// bound bridge channel, which requires the privileged Message Content
	// intent — gated by DISCORD_MESSAGE_CONTENT so a deploy stays safe before
	// that intent is approved in the Discord Developer Portal: requesting it
	// unapproved makes Open() fail on gateway close 4014 ("Disallowed
	// intent(s)"), crash-looping the WHOLE bot (link/panel/wallet too), not
	// just the chat bridge. Operator order: portal toggle first, then this
	// env var, then deploy (docs/ops/discord-setup.md §9.2). Off (default):
	// the bridge still runs game->Discord (no privileged intent needed for
	// that direction) — only Discord->game chat relay is disabled.
	messageContent := envBool("DISCORD_MESSAGE_CONTENT")
	dg.Identify.Intents = discordbot.BotIntents(messageContent)

	bot := discordbot.New(cp, dg, panelURL(), markPNG())
	bot.RegisterHandlers()

	br := bridge.New(discordbot.NewBridgeCP(cp), discordbot.NewBridgePoster(dg))
	br.Permanent = discordbot.PermanentPostErr
	bot.SetBridge(br)
	if messageContent {
		dg.AddHandler(bot.HandleMessageCreate)
	}

	if err := dg.Open(); err != nil {
		return fmt.Errorf("discord open: %w", err)
	}
	defer dg.Close()
	if err := bot.RegisterCommands(); err != nil {
		return fmt.Errorf("register commands: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go bot.RunNotifier(ctx, 25*time.Second)
	go br.Run(ctx)

	log.Println("discord bot running")
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	return nil
}

// panelURL is the dashboard base, used for the "Open panel" link + wallet top-ups.
func panelURL() string {
	if u := os.Getenv("PANEL_PUBLIC_URL"); u != "" {
		return u
	}
	return "https://truetick.gg/dashboard"
}

// markPNG is the public URL of the TPS-pulse brand mark for panel thumbnails.
// Empty -> the renderer omits the thumbnail (graceful degradation).
func markPNG() string {
	if u := os.Getenv("DISCORD_MARK_PNG_URL"); u != "" {
		return u
	}
	return "https://truetick.gg/brand/icon-512.png"
}

// envBool reads a boolean-flavored env var: unset/empty is false (the safe
// default for anything intent- or privilege-gated), "1" or "true" (any case)
// is true. Anything else is false — a typo'd value fails closed rather than
// silently turning a privileged intent on.
func envBool(name string) bool {
	v := os.Getenv(name)
	return v == "1" || strings.EqualFold(v, "true")
}
