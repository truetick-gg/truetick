// Package bridge relays game chat/join/leave/death events into a bound
// Discord channel. It is deliberately standalone — no discordgo, no genpb —
// so it can be unit-tested without either dependency; Task 13 supplies thin
// adapters (CP over the generated gRPC client, Discord over a discordgo
// session, and Manager.Permanent over discordgo's REST error shape).
package bridge

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// maxBackoff caps the exponential reconnect backoff used when dialing the
// log stream fails, regardless of Manager.ReconnectBase.
const maxBackoff = 60 * time.Second

// Binding is the game-server ↔ Discord-channel wiring the bridge acts on —
// a local, genpb-free mirror of the control-plane's GuildBinding row.
type Binding struct {
	ServerID  string
	GuildID   string
	AccountID string
	ChannelID string
	Hostname  string
}

// LogStream is the bot-facing view of a server-streaming log RPC. Recv
// blocks until the next batch of lines or the stream ends; it has no ctx
// parameter because the stream is tied to the ctx passed to CP.StreamLogs —
// callers rely on that ctx's cancellation to unblock a pending Recv.
// missing=true (container gone) and a non-nil err both mean "stream over"
// to the follower; neither, by itself, marks the binding broken.
type LogStream interface {
	Recv() (lines []string, missing bool, err error)
}

// CP is the control-plane surface the bridge needs. It excludes the
// Discord→game whitelist/chat-send RPCs (Task 12 calls those directly) and
// avoids genpb so this package stays standalone; Task 13 adapts the real
// gRPC client to this shape.
type CP interface {
	ListBridgeBindings(ctx context.Context) ([]Binding, error)
	StreamLogs(ctx context.Context, serverID string, tail int32) (LogStream, error)
	ServerState(ctx context.Context, accountID, serverID string) (string, error)
	// WakeOnJoin reports whether a player joining wakes the sleeping server
	// (the owner's wake-on-join flag). Read only when a sleep note is due.
	WakeOnJoin(ctx context.Context, accountID, serverID string) (bool, error)
	MarkBroken(ctx context.Context, serverID string) error
}

// Discord is the posting surface the bridge needs; Task 13 wraps a
// discordgo session behind it.
type Discord interface {
	Post(channelID, content string) error
}

// follower tracks one running per-binding goroutine so refresh can cancel it
// on removal or on a bridge-channel change.
type follower struct {
	binding Binding
	cancel  context.CancelFunc
}

// Manager owns the refresh loop and one follower goroutine per bound
// server. Durations are plain exported fields (not options) so tests can
// shrink them; New sets the production defaults.
type Manager struct {
	cp CP
	d  Discord

	// Permanent classifies a Discord Post error as terminal — the binding is
	// dead (wrong channel, missing permission) vs. transient (rate limit,
	// network blip). Task 13 sets this to discordbot.PermanentPostErr; a nil
	// Permanent treats every Post error as transient, so chat is dropped
	// best-effort but the binding is never marked broken.
	Permanent func(error) bool

	Refresh       time.Duration
	Batch         time.Duration
	SleepPoll     time.Duration
	ReconnectBase time.Duration

	mu        sync.Mutex
	followers map[string]*follower // keyed by ServerID
	byChannel map[string]Binding   // keyed by ChannelID; read by Task 12's handler
}

// New builds a Manager with production-default tunables (Refresh=60s,
// Batch=1.5s, SleepPoll=30s, ReconnectBase=2s). Override the exported
// duration fields (and Permanent) before calling Run.
func New(cp CP, d Discord) *Manager {
	return &Manager{
		cp:            cp,
		d:             d,
		Refresh:       60 * time.Second,
		Batch:         1500 * time.Millisecond,
		SleepPoll:     30 * time.Second,
		ReconnectBase: 2 * time.Second,
		followers:     make(map[string]*follower),
		byChannel:     make(map[string]Binding),
	}
}

// Run refreshes bindings immediately and then every m.Refresh, until ctx is
// cancelled. Each bound server gets its own follower goroutine, started on
// first sight and stopped when its binding disappears or its ChannelID
// changes. Followers derive their context from ctx, so cancelling ctx stops
// every follower without an explicit sweep.
func (m *Manager) Run(ctx context.Context) {
	m.refresh(ctx)
	t := time.NewTicker(m.Refresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.refresh(ctx)
		}
	}
}

// BindingForChannel looks up the binding whose bridge channel is channelID.
// Called from the Discord message-handler goroutine (Task 12) concurrently
// with refresh, hence the mutex.
func (m *Manager) BindingForChannel(channelID string) (Binding, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.byChannel[channelID]
	return b, ok
}

// refresh lists current bindings, starts a follower for every new ServerID,
// restarts one whose ChannelID moved, and stops any whose binding vanished.
func (m *Manager) refresh(ctx context.Context) {
	bindings, err := m.cp.ListBridgeBindings(ctx)
	if err != nil {
		log.Printf("bridge: refresh: list bindings: %v", err)
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	seen := make(map[string]bool, len(bindings))
	byChannel := make(map[string]Binding, len(bindings))
	for _, b := range bindings {
		seen[b.ServerID] = true
		byChannel[b.ChannelID] = b

		if f, ok := m.followers[b.ServerID]; ok {
			if f.binding.ChannelID != b.ChannelID {
				f.cancel()
				m.followers[b.ServerID] = m.spawn(ctx, b)
			}
			continue
		}
		m.followers[b.ServerID] = m.spawn(ctx, b)
	}
	for id, f := range m.followers {
		if !seen[id] {
			f.cancel()
			delete(m.followers, id)
		}
	}
	m.byChannel = byChannel
}

// spawn starts a follower goroutine for b, context-derived from ctx so it
// also stops when ctx itself is cancelled (process shutdown), not only via
// the returned cancel (binding removal/move). The goroutine defer-cancels
// its own subtree so a follower that returns on its own (permanent Post
// error) frees everything derived from fctx — notably consumeStream's
// forwarder goroutine parked in stream.Recv() — instead of leaking it until
// a later refresh delists the binding (or forever, if it never does).
func (m *Manager) spawn(ctx context.Context, b Binding) *follower {
	fctx, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		m.runFollower(fctx, b)
	}()
	return &follower{binding: b, cancel: cancel}
}

// runFollower owns one bound server end to end: sleep/awake transitions,
// (re)dialing the log stream, and batching parsed lines into Discord posts.
// It returns when ctx is cancelled or a permanent Post error kills the
// binding (MarkBroken already called by that point).
func (m *Manager) runFollower(ctx context.Context, b Binding) {
	// sawRunning tracks whether THIS follower has ever observed "running" —
	// the sleep note is only honest as a transition (was awake, now isn't),
	// never as a first-sight guess. Without it, a follower started against
	// an already-sleeping server (the common case on every bot restart, or
	// simply a server that hasn't been joined yet) would post a stale "went
	// to sleep" note it never actually witnessed — and the same first-sight
	// bug fires for "starting"/"stopped" states too, where that copy is
	// simply wrong.
	sawRunning := false
	sleptNoted := false
	backoff := m.ReconnectBase

	for {
		if ctx.Err() != nil {
			return
		}

		state, err := m.cp.ServerState(ctx, b.AccountID, b.ServerID)
		if err != nil {
			log.Printf("bridge: %s: server state: %v", b.ServerID, err)
			if !sleepCtx(ctx, m.SleepPoll) {
				return
			}
			continue
		}

		if state != "running" {
			// The note says where the server came to rest, so it waits out the
			// steps on the way ("stopping", "starting") instead of guessing.
			if sawRunning && !sleptNoted && !transitional(state) {
				if m.post(ctx, b, m.offlineNote(ctx, b, state)) {
					return
				}
				sleptNoted = true
			}
			if !sleepCtx(ctx, m.SleepPoll) {
				return
			}
			continue
		}

		sawRunning = true
		if sleptNoted {
			if m.post(ctx, b, awakeNote(b.Hostname)) {
				return
			}
			sleptNoted = false
		}

		stream, err := m.cp.StreamLogs(ctx, b.ServerID, 0) // tail 0: no backlog replay
		if err != nil {
			log.Printf("bridge: %s: stream logs: %v", b.ServerID, err)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}
		backoff = m.ReconnectBase

		if m.consumeStream(ctx, b, stream) {
			return
		}
		// consumeStream returned false: the stream simply ended (not a
		// permanent Post error — that returns true and this loop never sees
		// it). A stream that dials fine but ends instantly, while
		// ServerState still reports "running", would otherwise send this
		// loop straight back into StreamLogs with no wait at all — a hot
		// loop of state-poll+dial RPCs. Floor the re-check at ReconnectBase,
		// same as the dial-error backoff's starting point, interruptible via
		// ctx so shutdown/binding-removal still stops promptly.
		if !sleepCtx(ctx, m.ReconnectBase) {
			return
		}
	}
}

// recvResult is one LogStream.Recv() outcome, forwarded over a channel so
// consumeStream can select on it alongside the batch timer.
type recvResult struct {
	lines   []string
	missing bool
	err     error
}

// consumeStream reads stream until it signals "over" (missing or err),
// batching parsed lines and flushing to Discord on the Batch timer or once
// 10 formatted lines have queued, whichever comes first. It returns true if
// a permanent Post error killed the follower (m.post already called
// MarkBroken in that case); false means the stream simply ended — the
// caller loops back to the state-poll branch.
func (m *Manager) consumeStream(ctx context.Context, b Binding, stream LogStream) bool {
	recvCh := make(chan recvResult, 1)
	go func() {
		for {
			lines, missing, err := stream.Recv()
			select {
			case recvCh <- recvResult{lines, missing, err}:
			case <-ctx.Done():
				return
			}
			if missing || err != nil {
				return
			}
		}
	}()

	var batch []string
	timer := time.NewTimer(m.Batch)
	defer timer.Stop()

	flush := func() bool {
		if len(batch) == 0 {
			return false
		}
		content := strings.Join(batch, "\n")
		batch = nil
		return m.post(ctx, b, content)
	}
	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(m.Batch)
	}

	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			if flush() {
				return true
			}
			timer.Reset(m.Batch)
		case res := <-recvCh:
			for _, line := range res.lines {
				if ev, ok := Parse(line); ok {
					if formatted := formatEvent(ev); formatted != "" {
						batch = append(batch, formatted)
					}
				}
			}
			if len(batch) >= 10 {
				if flush() {
					return true
				}
				resetTimer()
			}
			if res.missing || res.err != nil {
				return flush()
			}
		}
	}
}

// post sends content to b's bridge channel. It returns true if the error
// was classified permanent by Manager.Permanent — the caller must stop the
// follower; MarkBroken has already been called in that case. A transient
// error (or a nil Permanent classifier) is logged and the batch is dropped:
// chat is best-effort per spec, no retry/requeue.
func (m *Manager) post(ctx context.Context, b Binding, content string) bool {
	if content == "" {
		return false
	}
	err := m.d.Post(b.ChannelID, content)
	if err == nil {
		return false
	}
	if m.Permanent != nil && m.Permanent(err) {
		if mbErr := m.cp.MarkBroken(ctx, b.ServerID); mbErr != nil {
			log.Printf("bridge: %s: mark broken: %v", b.ServerID, mbErr)
		}
		return true
	}
	log.Printf("bridge: %s: post: transient, dropping batch: %v", b.ServerID, err)
	return false
}

// offlineNote renders sleepNote for state, reading the wake-on-join flag at
// the moment the note is due: the owner can flip it at any time, so a copy
// taken when the follower started could promise a wake the edge now refuses.
func (m *Manager) offlineNote(ctx context.Context, b Binding, state string) string {
	if state != "hibernated" {
		return sleepNote(b.Hostname, state, false, false)
	}
	wake, err := m.cp.WakeOnJoin(ctx, b.AccountID, b.ServerID)
	if err != nil {
		log.Printf("bridge: %s: wake-on-join: %v", b.ServerID, err)
		return sleepNote(b.Hostname, state, false, false)
	}
	return sleepNote(b.Hostname, state, wake, true)
}

// sleepNote is the note for a server this follower saw running that has come
// to rest in a non-running state. A join wakes a sleeping server only when its
// owner left wake-on-join on — the edge refuses the wake otherwise
// (cmd/controlplane wakeJoinBlocked) — so only that case invites a join, the
// rule renderGuildStatus applies to /status. wakeKnown=false (the flag could
// not be read) promises nothing either way, and a state that is not sleep
// (install or start trouble) is reported as offline, not as sleep.
func sleepNote(hostname, state string, wakeOnJoin, wakeKnown bool) string {
	host := escapeMD(hostname)
	switch {
	case state != "hibernated":
		return fmt.Sprintf("⏸️ **%s** is offline", host)
	case !wakeKnown:
		return fmt.Sprintf("💤 **%s** went to sleep", host)
	case wakeOnJoin:
		return fmt.Sprintf("💤 **%s** went to sleep (join to wake it)", host)
	default:
		return fmt.Sprintf("💤 **%s** went to sleep (a server operator starts it from the panel)", host)
	}
}

// transitional reports whether state is a step between resting states (see
// lifecycle's state machine) rather than where the server came to rest.
func transitional(state string) bool {
	return state == "stopping" || state == "starting"
}

func awakeNote(hostname string) string {
	return fmt.Sprintf("☀️ **%s** is awake", escapeMD(hostname))
}

// formatEvent renders a parsed game Event as one Discord line; an unknown
// Kind (none currently defined) renders empty and is dropped by the caller.
func formatEvent(ev Event) string {
	switch ev.Kind {
	case KindChat:
		return fmt.Sprintf("**%s** » %s", escapeMD(ev.Player), escapeMD(ev.Text))
	case KindJoin:
		return fmt.Sprintf("➕ **%s** joined", escapeMD(ev.Player))
	case KindLeave:
		return fmt.Sprintf("➖ **%s** left", escapeMD(ev.Player))
	case KindDeath:
		return fmt.Sprintf("☠️ **%s** %s", escapeMD(ev.Player), escapeMD(ev.Text))
	default:
		return ""
	}
}

// escapeMD backslash-escapes Discord markdown metacharacters so a player
// name or chat line can't break out into bold/italic/strikethrough/spoiler/
// code/quote formatting.
func escapeMD(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '*', '_', '~', '`', '|', '>':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// sleepCtx waits for d or ctx cancellation, whichever comes first. It
// reports whether the wait completed (false means ctx was cancelled — the
// caller should stop, not proceed to the next iteration).
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
