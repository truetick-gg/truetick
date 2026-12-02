package discordbot

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bwmarrin/discordgo"

	"mchost/internal/discordbot/bridge"
)

// bridgeCP adapts the bot's genpb-shaped CP to bridge.CP — the standalone,
// genpb-free surface the bridge package (Task 8) was built against.
type bridgeCP struct {
	cp CP
}

// NewBridgeCP wraps the bot's CP client for bridge.Manager's use.
func NewBridgeCP(cp CP) bridge.CP {
	return &bridgeCP{cp: cp}
}

// ListBridgeBindings maps *pb.GuildBinding rows to bridge.Binding,
// field-by-field. Fields the bridge doesn't act on (WhitelistRoleIds,
// Broken) are intentionally dropped here — ListBridgeBindings already
// excludes broken rows at the store/SQL level (internal/api/discordguild.go),
// so the bridge never needs to see that flag.
func (a *bridgeCP) ListBridgeBindings(ctx context.Context) ([]bridge.Binding, error) {
	rows, err := a.cp.ListBridgeBindings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]bridge.Binding, 0, len(rows))
	for _, r := range rows {
		out = append(out, bridge.Binding{
			ServerID:  r.ServerId,
			GuildID:   r.GuildId,
			AccountID: r.AccountId,
			ChannelID: r.BridgeChannelId,
			Hostname:  r.Hostname,
		})
	}
	return out, nil
}

// errBridgeServerNotFound is wrapped with the server id in ServerState's
// error so the follower's log line names the missing server.
var errBridgeServerNotFound = errors.New("server not found in account's server list")

// ServerState resolves a server's live state via ListServers + pickByID (the
// bot has no single-server-by-id RPC — see notify.go/bot.go's own use of the
// same pattern). A server absent from the account's list (deleted, or the
// binding's AccountID is stale) reports ("", error) rather than a fabricated
// state.
func (a *bridgeCP) ServerState(ctx context.Context, accountID, serverID string) (string, error) {
	servers, err := a.cp.ListServers(ctx, accountID)
	if err != nil {
		return "", err
	}
	if s := pickByID(servers, serverID); s != nil {
		return s.State, nil
	}
	return "", fmt.Errorf("%w: account=%s server=%s", errBridgeServerNotFound, accountID, serverID)
}

// WakeOnJoin reads the server's wake-on-join flag the same way ServerState
// reads its state (ListServers + pickByID). A server absent from the account's
// list is an error, never a guessed flag — the bridge then promises nothing.
func (a *bridgeCP) WakeOnJoin(ctx context.Context, accountID, serverID string) (bool, error) {
	servers, err := a.cp.ListServers(ctx, accountID)
	if err != nil {
		return false, err
	}
	if s := pickByID(servers, serverID); s != nil {
		return s.WakeOnJoin, nil
	}
	return false, fmt.Errorf("%w: account=%s server=%s", errBridgeServerNotFound, accountID, serverID)
}

// MarkBroken forwards to the bot CP's MarkBindingBroken — a thin passthrough,
// same rationale as StreamLogs below.
func (a *bridgeCP) MarkBroken(ctx context.Context, serverID string) error {
	return a.cp.MarkBindingBroken(ctx, serverID)
}

// StreamLogs adapts the bot CP's StreamServerLogs to bridge.LogStream. Both
// interfaces declare the exact same Recv signature, so the value the bot CP
// returns already satisfies bridge.LogStream — no wrapper type needed, just
// a passthrough.
func (a *bridgeCP) StreamLogs(ctx context.Context, serverID string, tail int32) (bridge.LogStream, error) {
	return a.cp.StreamServerLogs(ctx, serverID, tail)
}

// posterFunc adapts a plain func to bridge.Discord, mirroring notify.go's
// injectable-func pattern (dmSender/Notifier.send) so the splitting logic
// below is unit-testable without a live discordgo session.
type posterFunc func(channelID, content string) error

func (f posterFunc) Post(channelID, content string) error {
	return f(channelID, content)
}

// discordMessageMaxRunes is Discord's per-message content cap. The bridge's
// batched posts (up to 10 formatted lines, Task 8) can exceed it, so the
// poster splits before sending rather than letting Discord reject the post.
const discordMessageMaxRunes = 2000

// NewBridgePoster wraps a live discordgo session as bridge.Discord.
// AllowedMentions is always the zero-value MessageAllowedMentions{} — game
// chat/player names must never be able to ping a role or user in the bridge
// channel. Content over discordMessageMaxRunes is split into multiple
// messages (splitMessage) posted sequentially by postChunks.
func NewBridgePoster(dg *discordgo.Session) bridge.Discord {
	return posterFunc(func(channelID, content string) error {
		return postChunks(content, func(chunk string) error {
			_, err := dg.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
				Content:         chunk,
				AllowedMentions: &discordgo.MessageAllowedMentions{}, // nothing pingable, ever
			})
			return err
		})
	})
}

// postChunks splits content (via splitMessage) and calls send for each chunk
// in order, stopping at and returning the first error — later chunks are not
// attempted once one fails, so a batch never partially-then-erratically
// posts out of order.
func postChunks(content string, send func(chunk string) error) error {
	for _, chunk := range splitMessage(content) {
		if err := send(chunk); err != nil {
			return err
		}
	}
	return nil
}

// splitMessage breaks content into chunks of at most discordMessageMaxRunes
// runes, preferring line boundaries ("\n" — the separator Task 8's
// consumeStream joins batched event lines with). A single line that on its
// own exceeds the cap is hard-split at rune boundaries into exact-cap
// pieces: game→Discord chat lines are NOT length-bounded (the bridge
// parser's chat capture is `(.+)$`, and modded servers do emit very long
// lines), and an unsplit over-cap chunk would draw a Discord 400 that
// PermanentPostErr classifies as permanent — killing a healthy binding over
// a content-length issue.
func splitMessage(content string) []string {
	if content == "" {
		return []string{""}
	}

	// Pass 1: expand lines into pieces, hard-splitting any over-cap line.
	// Every leading piece of a hard split is exactly cap-sized, so pass 2
	// can never glue it to a neighbor — a hard split therefore inserts no
	// "\n" into the posted content. Only the sub-cap remainder may merge
	// with the NEXT line, across what is a genuine "\n" boundary.
	var pieces []string
	for _, line := range strings.Split(content, "\n") {
		r := []rune(line)
		hardSplit := false
		for len(r) > discordMessageMaxRunes {
			pieces = append(pieces, string(r[:discordMessageMaxRunes]))
			r = r[discordMessageMaxRunes:]
			hardSplit = true
		}
		// Keep the remainder, and keep an originally-empty line (blank-line
		// preservation); drop only the empty tail of an exact-multiple hard
		// split — an empty chunk would itself be a Discord 400.
		if len(r) > 0 || !hardSplit {
			pieces = append(pieces, string(r))
		}
	}

	// Pass 2: greedy-join pieces on "\n" up to the cap.
	chunks := make([]string, 0, 1)
	cur := pieces[0]
	for _, p := range pieces[1:] {
		if len([]rune(cur))+1+len([]rune(p)) > discordMessageMaxRunes {
			chunks = append(chunks, cur)
			cur = p
			continue
		}
		cur = cur + "\n" + p
	}
	chunks = append(chunks, cur)
	return chunks
}

// PermanentPostErr classifies a bridge channel Post error as permanent (the
// binding is dead: wrong/deleted channel, bot lacks permission — never worth
// retrying) vs. transient (rate limit, Discord-side 5xx, network blip).
// Mirrors permanentSendErr's (notify.go) REST-error classification, minus
// the 50007 special case: that code means "user has DMs closed", which is
// meaningless for a channel post (falls through to "unknown -> transient").
// Any other non-429 4xx (typically 403 Forbidden or 404 Unknown Channel) is
// permanent. Set as bridge.Manager.Permanent by Task 13's wiring.
func PermanentPostErr(err error) bool {
	if err == nil {
		return false
	}
	var re *discordgo.RESTError
	if !errors.As(err, &re) {
		return false // network / unknown -> transient
	}
	if re.Response != nil {
		s := re.Response.StatusCode
		return s >= 400 && s < 500 && s != 429
	}
	return false
}
