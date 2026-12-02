package discordbot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/discordbot/bridge"
)

// chatFakeCP is a self-contained CP fake for HandleMessageCreate tests: embeds
// stubCP (whose ResolveAccount/ListServers panic if called — the
// Discord→game handler must never touch either, only SendChatMessage) and
// captures SendChatMessage calls.
type chatFakeCP struct {
	stubCP

	sendFn    func(serverID, author, text string) error
	sendCalls []sendChatCall
}

type sendChatCall struct{ serverID, author, text string }

func (c *chatFakeCP) SendChatMessage(_ context.Context, serverID, author, text string) error {
	c.sendCalls = append(c.sendCalls, sendChatCall{serverID, author, text})
	if c.sendFn != nil {
		return c.sendFn(serverID, author, text)
	}
	return nil
}

// fakeBridgeLookup is a fixed BridgeLookup for tests: ok reports whether
// BindingForChannel should report a hit, binding is what it returns.
type fakeBridgeLookup struct {
	binding bridge.Binding
	ok      bool
}

func (f fakeBridgeLookup) BindingForChannel(string) (bridge.Binding, bool) {
	return f.binding, f.ok
}

// reactCall captures one MessageReactionAdd-shaped call.
type reactCall struct{ channelID, messageID, emoji string }

// msgCreate builds a minimal *discordgo.MessageCreate for these tests. nick
// == "" means no guild Member is attached (DM-shaped), matching a message
// with no nickname set.
func msgCreate(channelID, authorID, username, nick, content string) *discordgo.MessageCreate {
	var member *discordgo.Member
	if nick != "" {
		member = &discordgo.Member{Nick: nick}
	}
	return &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "m1",
		ChannelID: channelID,
		Author:    &discordgo.User{ID: authorID, Username: username},
		Member:    member,
		Content:   content,
	}}
}

// --- HandleMessageCreate: guard chain --------------------------------------

func TestHandleMessageCreateIgnoresBotAuthor(t *testing.T) {
	cp := &chatFakeCP{}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now)}
	m := msgCreate("chan1", "bot1", "SomeBot", "", "hello")
	m.Author.Bot = true
	b.HandleMessageCreate(nil, m)
	if len(cp.sendCalls) != 0 {
		t.Fatalf("bot author must never relay chat, got %v", cp.sendCalls)
	}
}

func TestHandleMessageCreateIgnoresNilAuthor(t *testing.T) {
	cp := &chatFakeCP{}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now)}
	m := &discordgo.MessageCreate{Message: &discordgo.Message{ChannelID: "chan1", Content: "hi"}}
	b.HandleMessageCreate(nil, m)
	if len(cp.sendCalls) != 0 {
		t.Fatalf("nil author (e.g. webhook message) must never relay chat, got %v", cp.sendCalls)
	}
}

func TestHandleMessageCreateIgnoresNonBridgeChannel(t *testing.T) {
	cp := &chatFakeCP{}
	br := fakeBridgeLookup{ok: false}
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now)}
	m := msgCreate("chan-not-bound", "u1", "Steve", "", "hello")
	b.HandleMessageCreate(nil, m)
	if len(cp.sendCalls) != 0 {
		t.Fatalf("an unbound channel must never relay chat, got %v", cp.sendCalls)
	}
}

func TestHandleMessageCreateNilBridgeNoOp(t *testing.T) {
	cp := &chatFakeCP{}
	b := &Bot{cp: cp, limiter: newUserLimiter(time.Now)} // SetBridge never called
	m := msgCreate("chan1", "u1", "Steve", "", "hello")
	b.HandleMessageCreate(nil, m)
	if len(cp.sendCalls) != 0 {
		t.Fatalf("a nil bridge must no-op, got %v", cp.sendCalls)
	}
}

func TestHandleMessageCreateEmptyContentNoCPCall(t *testing.T) {
	cp := &chatFakeCP{}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now)}
	m := msgCreate("chan1", "u1", "Steve", "", "   \n\n\t  ") // attachment-only: whitespace-only content
	b.HandleMessageCreate(nil, m)
	if len(cp.sendCalls) != 0 {
		t.Fatalf("empty (post-sanitize) content must never call SendChatMessage, got %v", cp.sendCalls)
	}
}

// --- HandleMessageCreate: relay + display name -----------------------------

func TestHandleMessageCreateRelaysWithNickPreferredOverUsername(t *testing.T) {
	cp := &chatFakeCP{}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now)}
	m := msgCreate("chan1", "u1", "steve_username", "Steve The Builder", "hello world")
	b.HandleMessageCreate(nil, m)
	if len(cp.sendCalls) != 1 {
		t.Fatalf("want 1 SendChatMessage call, got %d", len(cp.sendCalls))
	}
	got := cp.sendCalls[0]
	if got.serverID != "s1" || got.author != "Steve The Builder" || got.text != "hello world" {
		t.Fatalf("SendChatMessage(serverID,author,text) mismatch: %+v", got)
	}
}

func TestHandleMessageCreateRelaysWithUsernameWhenNoNick(t *testing.T) {
	cp := &chatFakeCP{}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now)}
	m := msgCreate("chan1", "u1", "steve_username", "", "hi")
	b.HandleMessageCreate(nil, m)
	if len(cp.sendCalls) != 1 || cp.sendCalls[0].author != "steve_username" {
		t.Fatalf("want username fallback for author, got %+v", cp.sendCalls)
	}
}

func TestHandleMessageCreateSanitizesNewlinesMarkdownAndCaps256(t *testing.T) {
	cp := &chatFakeCP{}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now)}
	long := strings.Repeat("a ", 200)
	m := msgCreate("chan1", "u1", "Steve", "", "line one\nline **two**\n\n"+long)
	b.HandleMessageCreate(nil, m)
	if len(cp.sendCalls) != 1 {
		t.Fatalf("want 1 call, got %d", len(cp.sendCalls))
	}
	text := cp.sendCalls[0].text
	if strings.Contains(text, "\n") {
		t.Fatalf("sanitized text must not contain newlines: %q", text)
	}
	if len([]rune(text)) > 256 {
		t.Fatalf("sanitized text must be capped at 256 runes, got %d", len([]rune(text)))
	}
}

// --- HandleMessageCreate: rate limit ----------------------------------------

func TestHandleMessageCreateRateLimitDropsFourthBurstMessage(t *testing.T) {
	cp := &chatFakeCP{}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	fixed := time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC)
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(func() time.Time { return fixed })}
	for i := 0; i < 4; i++ {
		b.HandleMessageCreate(nil, msgCreate("chan1", "u1", "Steve", "", "msg"))
	}
	if len(cp.sendCalls) != 3 {
		t.Fatalf("want a burst of 3 allowed and the 4th dropped, got %d calls", len(cp.sendCalls))
	}
}

func TestHandleMessageCreateRateLimitIsPerUser(t *testing.T) {
	cp := &chatFakeCP{}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	fixed := time.Now()
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(func() time.Time { return fixed })}
	for i := 0; i < 3; i++ {
		b.HandleMessageCreate(nil, msgCreate("chan1", "u1", "Steve", "", "msg"))
	}
	b.HandleMessageCreate(nil, msgCreate("chan1", "u2", "Alex", "", "msg")) // different user: fresh bucket
	if len(cp.sendCalls) != 4 {
		t.Fatalf("want 4 calls (3 for u1 + 1 for u2), got %d", len(cp.sendCalls))
	}
}

// --- HandleMessageCreate: CP error → reaction (sleeping vs broken) ----------

func TestHandleMessageCreateFailedPreconditionSleepingReactsSleepEmoji(t *testing.T) {
	cp := &chatFakeCP{sendFn: func(string, string, string) error {
		return status.Error(codes.FailedPrecondition, "server is sleeping — whitelist works while it's awake")
	}}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	var reacted []reactCall
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now), react: func(ch, id, emoji string) error {
		reacted = append(reacted, reactCall{ch, id, emoji})
		return nil
	}}
	m := msgCreate("chan1", "u1", "Steve", "", "hello")
	m.ID = "msg-1"
	b.HandleMessageCreate(nil, m)
	if len(reacted) != 1 || reacted[0].emoji != "💤" {
		t.Fatalf("want a single 💤 reaction, got %+v", reacted)
	}
	if reacted[0].channelID != "chan1" || reacted[0].messageID != "msg-1" {
		t.Fatalf("reaction must target the triggering message, got %+v", reacted[0])
	}
}

func TestHandleMessageCreateFailedPreconditionBrokenReactsWarningEmoji(t *testing.T) {
	// Per Task 11's finding: FailedPrecondition can mean a broken/stale guild
	// binding, not only a sleeping server. That must get a DISTINCT reaction
	// from 💤 — showing 💤 for a broken binding would dishonestly imply the
	// server itself is asleep.
	cp := &chatFakeCP{sendFn: func(string, string, string) error {
		return status.Error(codes.FailedPrecondition, "guild binding is broken — re-run /setup")
	}}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	var reacted []reactCall
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now), react: func(ch, id, emoji string) error {
		reacted = append(reacted, reactCall{ch, id, emoji})
		return nil
	}}
	b.HandleMessageCreate(nil, msgCreate("chan1", "u1", "Steve", "", "hello"))
	if len(reacted) != 1 || reacted[0].emoji != "⚠️" {
		t.Fatalf("want a single ⚠️ reaction for a broken binding, got %+v", reacted)
	}
}

func TestHandleMessageCreateNonFailedPreconditionErrorNoReaction(t *testing.T) {
	cp := &chatFakeCP{sendFn: func(string, string, string) error {
		return status.Error(codes.Unavailable, "cp down")
	}}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	var reacted []reactCall
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now), react: func(ch, id, emoji string) error {
		reacted = append(reacted, reactCall{ch, id, emoji})
		return nil
	}}
	b.HandleMessageCreate(nil, msgCreate("chan1", "u1", "Steve", "", "hello"))
	if len(reacted) != 0 {
		t.Fatalf("non-FailedPrecondition errors must not react, got %+v", reacted)
	}
}

func TestHandleMessageCreateNilReactDoesNotPanic(t *testing.T) {
	cp := &chatFakeCP{sendFn: func(string, string, string) error {
		return status.Error(codes.FailedPrecondition, "server is sleeping")
	}}
	br := fakeBridgeLookup{ok: true, binding: bridge.Binding{ServerID: "s1"}}
	b := &Bot{cp: cp, bridge: br, limiter: newUserLimiter(time.Now)} // react left nil
	b.HandleMessageCreate(nil, msgCreate("chan1", "u1", "Steve", "", "hello"))
}

// --- pure functions: sanitizeChatText / displayName -------------------------

func TestGuildChatSanitizeTextCollapsesWhitespace(t *testing.T) {
	got := sanitizeChatText("hello\nworld   foo\t\tbar")
	if got != "hello world foo bar" {
		t.Fatalf("want a collapsed single line, got %q", got)
	}
}

func TestGuildChatSanitizeTextCaps256Runes(t *testing.T) {
	got := sanitizeChatText(strings.Repeat("x", 500))
	if len([]rune(got)) != 256 {
		t.Fatalf("want capped at 256 runes, got %d", len([]rune(got)))
	}
}

func TestGuildChatSanitizeTextEmptyOrWhitespaceOnly(t *testing.T) {
	for _, in := range []string{"", "   ", "\n\n\t"} {
		if got := sanitizeChatText(in); got != "" {
			t.Fatalf("sanitizeChatText(%q) = %q, want empty", in, got)
		}
	}
}

func TestGuildChatDisplayNamePrefersNickOverUsername(t *testing.T) {
	m := msgCreate("c1", "u1", "steve_username", "Steve The Builder", "hi")
	if got := displayName(m); got != "Steve The Builder" {
		t.Fatalf("want nick, got %q", got)
	}
}

func TestGuildChatDisplayNameFallsBackToUsername(t *testing.T) {
	m := msgCreate("c1", "u1", "steve_username", "", "hi")
	if got := displayName(m); got != "steve_username" {
		t.Fatalf("want username fallback, got %q", got)
	}
}

// --- userLimiter: direct unit coverage --------------------------------------

func TestUserLimiterAllowsBurstThenDeniesUntilRefill(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newUserLimiter(func() time.Time { return now })
	for i := 0; i < 3; i++ {
		if !l.Allow("u1") {
			t.Fatalf("token %d of burst should be allowed", i+1)
		}
	}
	if l.Allow("u1") {
		t.Fatal("4th instant call should be denied (burst exhausted)")
	}
	now = now.Add(1 * time.Second)
	if !l.Allow("u1") {
		t.Fatal("after 1s refill, one more token should be available")
	}
	if l.Allow("u1") {
		t.Fatal("second call right after the refilled one should be denied again")
	}
}

func TestUserLimiterIsPerUser(t *testing.T) {
	now := time.Now()
	l := newUserLimiter(func() time.Time { return now })
	for i := 0; i < 3; i++ {
		if !l.Allow("u1") {
			t.Fatalf("u1 token %d should be allowed", i+1)
		}
	}
	if !l.Allow("u2") {
		t.Fatal("a different user must have its own fresh bucket")
	}
}

func TestUserLimiterPrunesStaleEntries(t *testing.T) {
	now := time.Now()
	l := newUserLimiter(func() time.Time { return now })
	l.Allow("stale-user")
	if len(l.buckets) != 1 {
		t.Fatalf("want 1 bucket after first Allow, got %d", len(l.buckets))
	}
	now = now.Add(10 * time.Minute) // past chatLimiterPruneAfter
	l.Allow("active-user")
	l.mu.Lock()
	_, staleStillThere := l.buckets["stale-user"]
	_, activePresent := l.buckets["active-user"]
	l.mu.Unlock()
	if staleStillThere {
		t.Fatal("a stale bucket should have been pruned")
	}
	if !activePresent {
		t.Fatal("the active user's bucket must be present")
	}
}
