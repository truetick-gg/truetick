package discordbot

import (
	"context"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/bwmarrin/discordgo"

	pb "mchost/internal/genpb/controlplane/v1"
)

// notifierCP is the slice of CP the notifier needs.
type notifierCP interface {
	ListPending(ctx context.Context, limit int32) ([]*pb.Notification, error)
	MarkDelivered(ctx context.Context, ids []int64) error
}

// Notifier polls the outbox and DMs linked users. send is injected so tests run
// without a live Discord session.
type Notifier struct {
	cp   notifierCP
	send func(userID string, comps []discordgo.MessageComponent) error
}

// RunNotifier is the bot entrypoint: poll + deliver until ctx is cancelled.
func (b *Bot) RunNotifier(ctx context.Context, every time.Duration) {
	n := &Notifier{cp: b.cp, send: b.dmSender()}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n.deliverOnce(ctx)
		}
	}
}

// dmSender opens a DM channel and posts a V2 component message (best-effort).
func (b *Bot) dmSender() func(userID string, comps []discordgo.MessageComponent) error {
	return func(userID string, comps []discordgo.MessageComponent) error {
		ch, err := b.dg.UserChannelCreate(userID)
		if err != nil {
			return err
		}
		_, err = b.dg.ChannelMessageSendComplex(ch.ID, &discordgo.MessageSend{
			Flags:      discordgo.MessageFlagsIsComponentsV2,
			Components: comps,
		})
		return err
	}
}

// deliverOnce sends every pending notification and marks the ones that reached a
// terminal state: success, or a PERMANENT send error (e.g. the user has DMs
// closed — 50007 — or another non-429 4xx). A transient error (429/5xx/network)
// leaves the row pending so the next tick retries it; only a poison row that
// will never succeed is marked, so a blocked user can't wedge the queue while a
// rate-limit blip silently drops events.
func (n *Notifier) deliverOnce(ctx context.Context) {
	pending, err := n.cp.ListPending(ctx, 50)
	if err != nil {
		log.Printf("notifier: list pending: %v", err)
		return
	}
	if len(pending) == 0 {
		return
	}
	var done []int64
	for _, p := range pending {
		// The Terms §8 notice is the email worker's alone (it marks the row
		// once the email went out): a DM marked here first would leave a
		// linked owner without the email §8 promises.
		// Same for the shutdown notice (announce-shutdown): an email to every
		// server owner, marked by the email worker.
		if p.Kind == "terms_change" || p.Kind == "service_shutdown" || p.Kind == "service_continues" {
			continue
		}
		err := n.send(p.DiscordUserId, renderNotificationV2(p))
		if err != nil && !permanentSendErr(err) {
			log.Printf("notifier: dm %s: transient, retrying next tick: %s", p.DiscordUserId, safeErr(err))
			continue // leave pending
		}
		if err != nil {
			log.Printf("notifier: dm %s: permanent, dropping: %s", p.DiscordUserId, safeErr(err))
		}
		done = append(done, p.Id)
	}
	if len(done) == 0 {
		return
	}
	if err := n.cp.MarkDelivered(ctx, done); err != nil {
		log.Printf("notifier: mark delivered: %v", err)
	}
}

// permanentSendErr reports whether a DM send error is terminal (retrying will
// never help). Discord 50007 ("cannot send messages to this user") and any
// non-429 4xx are permanent; 429 (rate limit), 5xx, and non-REST (network)
// errors are transient.
func permanentSendErr(err error) bool {
	if err == nil {
		return false
	}
	var re *discordgo.RESTError
	if !errors.As(err, &re) {
		return false // network / unknown → transient
	}
	if re.Message != nil && re.Message.Code == 50007 {
		return true
	}
	if re.Response != nil {
		s := re.Response.StatusCode
		return s >= 400 && s < 500 && s != 429
	}
	return false
}

// safeErr renders an error for logging without tripping discordgo.RESTError's
// Error() method, which dereferences a nil Response and panics.
func safeErr(err error) string {
	var re *discordgo.RESTError
	if errors.As(err, &re) && re.Response == nil {
		if re.Message != nil {
			return "discord API error code " + strconv.Itoa(re.Message.Code)
		}
		return "discord REST error (no response)"
	}
	return err.Error()
}
