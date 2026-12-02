package discordbot

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/discordbot/bridge"
)

// BridgeLookup is the slice of bridge.Manager the Discord→game handler needs:
// resolving a Discord channel to its bound game server. Matches
// bridge.Manager.BindingForChannel's exact signature (a VALUE + bool, not a
// pointer) so *bridge.Manager satisfies this interface directly, with no
// adapter needed at the Task 13 call site.
type BridgeLookup interface {
	BindingForChannel(channelID string) (bridge.Binding, bool)
}

// SetBridge wires the bridge lookup into the bot. Until this is called (Task
// 13's wiring, once the bridge.Manager is constructed), HandleMessageCreate
// silently no-ops — the bot can run before the chat-bridge feature exists.
func (b *Bot) SetBridge(br BridgeLookup) {
	b.bridge = br
}

// reactSender wraps the live Discord session's MessageReactionAdd — the
// production react func. HandleMessageCreate's tests inject their own fake
// instead, same rationale as dmSender/Notifier.send.
func (b *Bot) reactSender() func(channelID, messageID, emoji string) error {
	return func(channelID, messageID, emoji string) error {
		return b.dg.MessageReactionAdd(channelID, messageID, emoji)
	}
}

// ---- rate limiting ----------------------------------------------------

// chatLimiterRefillPerSec/chatLimiterBurst define the per-user token bucket:
// 1 token/sec refill, capped at a burst of 3 — enough for normal chat, not
// enough to hammer RCON.
const (
	chatLimiterRefillPerSec = 1.0
	chatLimiterBurst        = 3.0
	// chatLimiterPruneAfter is how long a user's bucket may sit idle before
	// userLimiter.Allow opportunistically evicts it, so the map doesn't grow
	// unbounded over the bot's lifetime.
	chatLimiterPruneAfter = 5 * time.Minute
)

// chatBucket is one Discord user's token bucket state.
type chatBucket struct {
	tokens   float64
	lastSeen time.Time
}

// userLimiter rate-limits Discord→game chat per Discord user id. Injectable
// clock (now) so tests never sleep; mutex-protected since the discordgo
// event handler may run concurrently with itself across goroutines.
type userLimiter struct {
	mu      sync.Mutex
	buckets map[string]*chatBucket
	now     func() time.Time
}

// newUserLimiter builds a userLimiter using now as its clock. Production
// callers pass time.Now; tests pass a fixed/steppable clock.
func newUserLimiter(now func() time.Time) *userLimiter {
	return &userLimiter{buckets: make(map[string]*chatBucket), now: now}
}

// Allow reports whether userID may send a chat message right now, consuming
// one token if so. Opportunistically prunes any OTHER user's bucket idle
// longer than chatLimiterPruneAfter — simple, no separate sweep goroutine.
func (l *userLimiter) Allow(userID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	for id, buck := range l.buckets {
		if id != userID && now.Sub(buck.lastSeen) > chatLimiterPruneAfter {
			delete(l.buckets, id)
		}
	}

	buck, ok := l.buckets[userID]
	if !ok {
		buck = &chatBucket{tokens: chatLimiterBurst, lastSeen: now}
		l.buckets[userID] = buck
	} else {
		elapsed := now.Sub(buck.lastSeen).Seconds()
		buck.tokens += elapsed * chatLimiterRefillPerSec
		if buck.tokens > chatLimiterBurst {
			buck.tokens = chatLimiterBurst
		}
		buck.lastSeen = now
	}

	if buck.tokens < 1 {
		return false
	}
	buck.tokens--
	return true
}

// ---- sanitization + display name ---------------------------------------

// chatTextMaxRunes bounds the bot-side pre-trim. NOT the authoritative limit
// — the control plane re-sanitizes on receipt (Task 4) — this only keeps an
// obviously-oversized paste from ever reaching the CP call.
const chatTextMaxRunes = 256

// sanitizeChatText pre-trims Discord message content before it ever reaches
// the control plane: collapses all whitespace (including newlines/tabs) into
// a single line and caps it at chatTextMaxRunes runes. This is a PRE-trim,
// not the authoritative sanitization — the control plane re-sanitizes
// authoritatively (Task 4) — it exists so a whitespace/attachment-only
// message is honestly treated as empty and so obvious newline/markdown noise
// never reaches RCON as multiple lines.
func sanitizeChatText(s string) string {
	joined := strings.Join(strings.Fields(s), " ")
	r := []rune(joined)
	if len(r) > chatTextMaxRunes {
		r = r[:chatTextMaxRunes]
	}
	return string(r)
}

// displayName picks the name relayed as the chat author: the guild member's
// nickname if set, else the account username.
func displayName(m *discordgo.MessageCreate) string {
	if m.Member != nil && m.Member.Nick != "" {
		return m.Member.Nick
	}
	if m.Author != nil {
		return m.Author.Username
	}
	return ""
}

// ---- HandleMessageCreate ------------------------------------------------

// chatCallTimeout bounds the SendChatMessage RPC so a slow/hung control
// plane can't block the discordgo event-handling goroutine indefinitely.
const chatCallTimeout = 5 * time.Second

// HandleMessageCreate relays a message posted in a bound bridge channel into
// the linked game server's chat via SendChatMessage. Guard chain, cheapest
// check first: author nil/bot → not a bridge channel (nil bridge, or a
// BindingForChannel miss) → per-user rate limit → empty content after
// sanitize → the CP call itself.
func (b *Bot) HandleMessageCreate(_ *discordgo.Session, m *discordgo.MessageCreate) {
	if m.Author == nil || m.Author.Bot {
		return
	}
	if b.bridge == nil {
		return
	}
	binding, ok := b.bridge.BindingForChannel(m.ChannelID)
	if !ok {
		return
	}
	if !b.limiter.Allow(m.Author.ID) {
		return
	}
	text := sanitizeChatText(m.Content)
	if text == "" {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), chatCallTimeout)
	defer cancel()
	err := b.cp.SendChatMessage(ctx, binding.ServerID, displayName(m), text)
	if err == nil {
		return
	}
	if status.Code(err) == codes.FailedPrecondition {
		b.reactEmoji(m.ChannelID, m.ID, chatFailedPreconditionEmoji(err))
	}
}

// chatFailedPreconditionEmoji maps a FailedPrecondition SendChatMessage error
// to the honest reaction: 💤 when the game server itself is asleep (chat
// can't reach it), ⚠️ for anything else — chiefly a broken/stale guild
// binding (Task 11's finding), which is a Discord-link problem, not "the
// server is sleeping". Same substring-matching rule as mapWhitelistError.
func chatFailedPreconditionEmoji(err error) string {
	st, _ := status.FromError(err)
	if strings.Contains(st.Message(), "sleeping") {
		return "💤"
	}
	return "⚠️"
}

// reactEmoji adds emoji to a message via the injected react func — a no-op
// (logged) if react was never wired.
func (b *Bot) reactEmoji(channelID, messageID, emoji string) {
	if b.react == nil {
		return
	}
	if err := b.react(channelID, messageID, emoji); err != nil {
		log.Printf("discordbot: react %s on %s/%s: %v", emoji, channelID, messageID, err)
	}
}
