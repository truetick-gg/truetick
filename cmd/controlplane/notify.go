package main

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"time"

	"mchost/internal/api"
	"mchost/internal/email"
	"mchost/internal/store"
)

// Money-critical email delivery for the notifications outbox (migration
// 0018). Discord DM delivery for linked accounts already lives in the
// separate discordbot process (internal/discordbot/notify.go, run by
// cmd/discordbot): it polls ListPendingNotifications — an INNER JOIN on
// discord_links, so only linked accounts are visible to it — sends the DM,
// and marks the row delivered. That worker is unchanged by this file.
//
// This worker is a second, independent consumer of the same table, added so
// low_balance / server_stopped_no_balance also reach a user's email — the
// channel that works even without a linked Discord account. It uses
// store.ListPendingDeliveries (ALL rows, joined to the account's email,
// LEFT-joined to any Discord link) and partitions ownership of delivered_at
// (a single column — there is no per-channel delivered flag) like this:
//
//   - DiscordUserID == "" (no link): ListPendingNotifications' INNER JOIN
//     means the discordbot process will never see this row — nobody else will
//     ever mark it delivered. This worker sends the email (if eligible) and
//     marks it delivered regardless of send outcome, matching the rest of
//     this outbox's "a dropped notification is non-critical" stance (see
//     OnTransition/SetNotify in main.go).
//   - DiscordUserID != "" (linked): this worker also sends the email (in
//     addition to the DM the other worker will send) but deliberately leaves
//     delivered_at untouched — the discordbot worker remains the single
//     writer for that row so its own retry-on-transient-failure logic is
//     never short-circuited.
//
// Known trade-off: a linked account's eligible row is not marked delivered
// by this worker, so it would otherwise still be present in every future
// ListPendingDeliveries batch until the discordbot process marks it
// delivered (normally within one ~25s discordbot poll). Left unguarded, a
// stalled/outaged discordbot process would mean this worker keeps re-sending
// the same email on every tick indefinitely — a continuous resend storm, not
// a single duplicate — for as long as the row stays pending (at 30s ticks,
// on the order of thousands of emails per day for one event). That is
// bounded by the in-process `seen` de-dup guard in runEmailNotifier: each row
// ID is emailed at most once per process lifetime, and evicted from `seen`
// once it drops out of the pending set (delivered or pruned), so a genuinely
// new event for the same account/day can still send. Accepted given the
// single-column delivered_at constraint and this outbox's existing
// best-effort stance; revisit with a per-channel delivered flag if it proves
// noisy in practice.

// emailEligibleNotification is the set of outbox kinds worth an email —
// money-critical events a user might miss without a linked Discord account,
// plus autotopup_link, which is opt-in (the user explicitly asked for this
// email from Wallet -> Auto top-up) and so is eligible regardless of the
// money-critical/noise distinction the other two are drawn on. Routine
// server_woke/server_slept stay Discord-only: an email per join/idle-sleep
// would be noise, not signal. free_hours_exhausted is access-critical for a
// free-plan user (their server just went to sleep for the rest of the month)
// even though no money moved, so it's included alongside the money-critical
// pair. spend_cap_reached is the metered-plan analog — a user-configured
// convenience ceiling, not wallet exhaustion — but is just as access-critical
// (the server is asleep until the cap is raised or the month rolls over), so
// it's included for the same reason. spend_cap_warning (80% of the cap) is
// the heads-up before that, sent at most once per account, month and cap.
var emailEligibleNotification = map[string]bool{
	"low_balance":               true,
	"server_stopped_no_balance": true,
	"autotopup_link":            true,
	"free_hours_exhausted":      true,
	"spend_cap_reached":         true,
	"spend_cap_warning":         true,
	"contribution_decision":     true,
	"discount_expiring":         true,
	"discount_ended":            true,
	// terms_change: the notice Terms §8 promises by email at least 14 days
	// before a material change takes effect (announce-terms, R-N5).
	"terms_change": true,
	// service_shutdown: "TrueTick is shutting down" (announce-shutdown,
	// 2026-11-03) — like terms_change, an email to every server owner.
	"service_shutdown": true,
	// service_continues: "TrueTick is staying open" (announce-reopen, 2026-11-05).
	"service_continues": true,
}

// broadcastNotice is a notice that goes to every server owner at once by
// email (terms_change, service_shutdown): the email worker owns the row even
// on a Discord-linked account, sends a few per tick and retries a failed send.
func broadcastNotice(kind string) bool {
	return kind == "terms_change" || kind == "service_shutdown" || kind == "service_continues"
}

// notifyDeps is the narrow surface deliverEmailNotifications needs — small
// enough to fake in a unit test without a live Postgres or SMTP server.
type notifyDeps struct {
	mailer    email.Mailer
	walletURL string
	earnURL   string
	// balance returns the account's current wallet balance in µ$.
	balance func(ctx context.Context, accountID string) (int64, error)
	// serverName resolves a friendly name for a server id; ok=false falls back
	// to the id itself (e.g. the server was since deleted from the cache).
	serverName func(ctx context.Context, serverID string) (name string, ok bool)
	// serverURL builds the panel deep-link for a server id. Used by
	// free_hours_exhausted instead of walletURL: topping up the wallet does
	// NOT resume a free-plan server (the grant gate ignores balance — see
	// billing.Meter's free branch), so that email's only honest CTA is the
	// server's own settings, where the plan can be switched free -> paid.
	serverURL func(serverID string) string
	// termsURL and privacyURL are the public pages a terms_change notice
	// points at: where the new wording is announced.
	termsURL, privacyURL string
	// termsTries counts failed terms_change sends per row id, across ticks
	// (runEmailNotifier owns it); nil means no retries. now is the clock a
	// notice's 14 days are checked against (nil: time.Now).
	termsTries map[int64]int
	now        func() time.Time
}

// deliverEmailNotifications sends email for money-critical rows in the batch
// and returns the ids that are safe to mark delivered right now: rows with no
// Discord link, per the ownership split documented above. A send failure
// (wallet lookup error, SMTP error) only logs — it never blocks marking an
// owned row delivered, so a permanently-failing mailer can't wedge the
// unlinked-account queue.
//
// seen is the caller's per-process de-dup set (row ID -> sent), shared across
// ticks: a row already in seen is skipped even if it's still eligible and
// still pending, which is what stops a linked (Discord-owned) row from being
// re-emailed on every tick for as long as discordbot hasn't marked it
// delivered yet. A row is added to seen once an email send is attempted for
// it (success or failure — a permanently-failing mailer shouldn't retry
// forever either). seen may be nil, in which case no de-dup is applied
// (tests that don't care about the guard can omit it).
//
// A terms_change row is the exception to "attempted = done" (deliverTermsNotice):
// the Terms §8 notice goes to every user at once, so a send error leaves it
// pending for a few more tries, and rows beyond a tick's share wait — neither
// is marked, nor added to seen, until it is sent or given up.
func deliverEmailNotifications(ctx context.Context, rows []store.PendingDelivery, d notifyDeps, seen map[int64]struct{}) []int64 {
	var toMark []int64
	termsSent := 0
	for _, r := range rows {
		keep := false // leave the row pending: a later tick sends it
		if emailEligibleNotification[r.Kind] && d.mailer != nil && r.Email != "" {
			_, already := seen[r.ID]
			if !already {
				if broadcastNotice(r.Kind) {
					keep = deliverTermsNotice(r, d, &termsSent)
				} else {
					sendEligibleEmail(ctx, r, d)
				}
				if !keep && seen != nil {
					seen[r.ID] = struct{}{}
				}
			}
		}
		// A terms_change row is this worker's to mark even on a Discord-linked
		// account: Terms §8 promises the notice by email, and the bot leaves
		// these rows alone (discordbot.Notifier.deliverOnce).
		if (r.DiscordUserID == "" || broadcastNotice(r.Kind)) && !keep {
			toMark = append(toMark, r.ID)
		}
	}
	return toMark
}

// termsNoticePerTick caps the terms_change emails one tick sends. The Terms §8
// notice goes to every user; the batch is the oldest 100 pending rows, which
// the money notices share, and rows are marked only after the tick — so the
// cap keeps a mailing from holding the window, and bounds what a restart in
// the middle of it can send twice.
const termsNoticePerTick = 10

// termsNoticeTries is how many sends a terms_change row gets: a send error
// (a transient SMTP failure, a provider's rate limit) is retried on the next
// ticks, then the row is given up with a log line an operator can act on.
const termsNoticeTries = 3

// deliverTermsNotice sends one terms_change row within this tick's share
// (*sent counts it) and reports whether to keep the row pending: beyond the
// share, or after a failed send with tries left.
func deliverTermsNotice(r store.PendingDelivery, d notifyDeps, sent *int) (keep bool) {
	if *sent >= termsNoticePerTick {
		return true
	}
	*sent++
	send := sendTermsNotice
	if r.Kind == "service_shutdown" {
		send = sendShutdownNotice
	}
	if r.Kind == "service_continues" {
		send = sendReopenNotice
	}
	if send(r, d) {
		return false
	}
	if d.termsTries == nil {
		return false // no retry bookkeeping (tests that don't wire it)
	}
	d.termsTries[r.ID]++
	if d.termsTries[r.ID] < termsNoticeTries {
		return true
	}
	log.Printf("notify email %s %s: GAVE UP after %d failed sends — this user has no notice; queue it again (announce-terms / announce-shutdown --only)", r.Kind, r.AccountID, termsNoticeTries)
	return false
}

// sendShutdownNotice sends "TrueTick is shutting down" for one row and reports
// whether the row is done: sent, or dropped for good — days that can't be read,
// or a closing day already past (the notice would tell people to download
// before a day that is gone); both logged loudly. false is a send error a
// later tick may retry.
func sendShutdownNotice(r store.PendingDelivery, d notifyDeps) (done bool) {
	closes, err1 := time.Parse("2006-01-02", r.Payload["closes"])
	until, err2 := time.Parse("2006-01-02", r.Payload["until"])
	if err1 != nil || err2 != nil {
		log.Printf("notify email service_shutdown %s: NOT SENT — bad payload %v", r.AccountID, r.Payload)
		return true
	}
	now := time.Now()
	if d.now != nil {
		now = d.now()
	}
	if !closes.After(now.UTC().Truncate(24 * time.Hour)) {
		log.Printf("notify email service_shutdown %s: NOT SENT — closing day %s has come", r.AccountID, r.Payload["closes"])
		return true
	}
	subject, text, html := email.ShutdownContent(closes, until, partnerFromPayload(r.Payload))
	if err := sendWithTimeout(d.mailer, r.Email, subject, text, html); err != nil {
		log.Printf("notify email service_shutdown %s: %v", r.AccountID, err)
		return false
	}
	return true
}

// sendTermsNotice sends the Terms §8 notice for one row and reports whether
// the row is done: sent, or dropped for good — a day that can't be read, or
// fewer than 14 days (termsNoticeLead) left before it, which the notice may
// not promise any more; both logged loudly. false is a send error a later
// tick may retry.
func sendTermsNotice(r store.PendingDelivery, d notifyDeps) (done bool) {
	effective, err := time.Parse("2006-01-02", r.Payload["effective"])
	if err != nil {
		log.Printf("notify email terms_change %s: NOT SENT — bad payload %v", r.AccountID, r.Payload)
		return true
	}
	now := time.Now()
	if d.now != nil {
		now = d.now()
	}
	if effective.Sub(now) < termsNoticeLead {
		log.Printf("notify email terms_change %s: NOT SENT — %s is less than 14 days away (Terms §8); announce again with a later day", r.AccountID, r.Payload["effective"])
		return true
	}
	subject, text, html := email.TermsChangeContent(effective, d.termsURL, d.privacyURL)
	if err := sendWithTimeout(d.mailer, r.Email, subject, text, html); err != nil {
		log.Printf("notify email terms_change %s: %v", r.AccountID, err)
		return false
	}
	return true
}

// sendEligibleEmailTimeout bounds how long sendEligibleEmail waits on
// d.mailer.Send before giving up on this tick. email.SMTPMailer.Send calls
// net/smtp.SendMail, which has no context/deadline of its own — a hung SMTP
// connection would otherwise block this shared background loop (and every
// notification behind it) until process restart, since ticker ticks are
// dropped rather than queued while a tick is in flight.
const sendEligibleEmailTimeout = 15 * time.Second

// sendEligibleEmail builds and sends the content for one money-critical row.
func sendEligibleEmail(ctx context.Context, r store.PendingDelivery, d notifyDeps) {
	// Shutdown mode (internal/api/shutdown.go): top-ups are closed, so an email
	// asking for one would point at a door that is shut. The row is still
	// marked (attempted = done).
	if api.ServiceClosing && (r.Kind == "low_balance" || r.Kind == "autotopup_link") {
		return
	}
	var subject, text, html string
	switch r.Kind {
	case "low_balance":
		// The billers' balance and runway, computed together (billingnotify.go).
		// A row without them predates the runway: the live balance, no estimate.
		bal, err := strconv.ParseInt(r.Payload["balanceMicros"], 10, 64)
		runway, rerr := strconv.Atoi(r.Payload["runwayMinutes"])
		if err != nil || rerr != nil || runway < 0 {
			if bal, err = d.balance(ctx, r.AccountID); err != nil {
				log.Printf("notify email low_balance %s: balance lookup: %v", r.AccountID, err)
				return
			}
			runway = -1
		}
		subject, text, html = email.LowBalanceContent(bal, runway, d.walletURL)
	case "server_stopped_no_balance":
		// The name as resolved at stop time (payload, billingnotify.go), then a
		// live lookup, then the raw id — never a blank name. A join is offered
		// only when the payload says wake-on-join was on.
		name := r.Payload["hostname"]
		if name == "" {
			name = r.ServerID
			if n, ok := d.serverName(ctx, r.ServerID); ok && n != "" {
				name = n
			}
		}
		subject, text, html = email.ServerStoppedContent(name, d.walletURL, r.Payload["wakeOnJoin"] == "true")
	case "autotopup_link":
		amount, err1 := strconv.ParseInt(r.Payload["amountMicros"], 10, 64)
		bal, err2 := strconv.ParseInt(r.Payload["balanceMicros"], 10, 64)
		if err1 != nil || err2 != nil || amount <= 0 {
			log.Printf("notify email autotopup_link %s: bad payload %v", r.AccountID, r.Payload)
			return
		}
		topupURL := fmt.Sprintf("%s?topup=%d", d.walletURL, amount/1_000_000)
		subject, text, html = email.AutoTopUpLinkContent(bal, amount, topupURL)
	case "free_hours_exhausted":
		grantHours, err := strconv.Atoi(r.Payload["grantHours"])
		if err != nil {
			log.Printf("notify email free_hours_exhausted %s: bad payload %v", r.AccountID, r.Payload)
			return
		}
		// ONE honest source, in priority order: the hostname the meter hook
		// resolved at insert time (payload["hostname"], mirroring low_balance's
		// SetNotify) -> a live lookup via d.serverName (mirroring
		// server_stopped_no_balance, for the rare cache-miss race) -> the raw
		// server id as the final fallback, never a blank name.
		name := r.Payload["hostname"]
		if name == "" {
			name = r.ServerID
			if n, ok := d.serverName(ctx, r.ServerID); ok && n != "" {
				name = n
			}
		}
		subject, text, html = email.FreeHoursExhaustedContent(name, grantHours, d.serverURL(r.ServerID))
	case "spend_cap_reached":
		capMicros, err := strconv.ParseInt(r.Payload["capMicros"], 10, 64)
		if err != nil {
			log.Printf("notify email spend_cap_reached %s: bad payload %v", r.AccountID, r.Payload)
			return
		}
		// No server-name resolution here (unlike free_hours_exhausted): the
		// cap is account-scoped and, when combined spend crosses it, EVERY
		// one of the account's metered servers hibernates in that sweep, not
		// just r.ServerID — naming one server would understate an
		// account-wide event, so the copy stays account-level plural (see
		// email.SpendCapReachedContent's doc).
		//
		// walletURL, not d.serverURL: the spend cap is account-scoped
		// (store.SpendCap keys on accountID), configured on the wallet page,
		// not a per-server settings page — see email.SpendCapReachedContent's
		// doc.
		subject, text, html = email.SpendCapReachedContent(capMicros, d.walletURL)
	case "spend_cap_warning":
		spent, err1 := strconv.ParseInt(r.Payload["spentMicros"], 10, 64)
		capMicros, err2 := strconv.ParseInt(r.Payload["capMicros"], 10, 64)
		if err1 != nil || err2 != nil || capMicros <= 0 {
			log.Printf("notify email spend_cap_warning %s: bad payload %v", r.AccountID, r.Payload)
			return
		}
		// Account-level like spend_cap_reached; the wallet is where the cap is set.
		subject, text, html = email.SpendCapWarningContent(spent, capMicros, d.walletURL)
	case "contribution_decision":
		approved := r.Payload["approved"] == "true"
		var rewardMicros int64
		if approved {
			v, err := strconv.ParseInt(r.Payload["rewardMicros"], 10, 64)
			if err != nil || v <= 0 {
				log.Printf("notify email contribution_decision %s: bad payload %v", r.AccountID, r.Payload)
				return
			}
			rewardMicros = v
		}
		// earnURL, not walletURL: the rejection copy says "you can fix it and
		// submit again", and the resubmission form lives on /dashboard/earn.
		subject, text, html = email.ContributionDecisionContent(
			approved, r.Payload["kind"], rewardMicros, r.Payload["reason"], d.earnURL)
	case "discount_expiring", "discount_ended":
		until, err := time.Parse(time.RFC3339, r.Payload["until"])
		if err != nil || r.Payload["percent"] == "" {
			log.Printf("notify email %s %s: bad payload %v", r.Kind, r.AccountID, r.Payload)
			return
		}
		if r.Kind == "discount_expiring" {
			subject, text, html = email.DiscountExpiringContent(r.Payload["percent"], until, d.walletURL)
		} else {
			subject, text, html = email.DiscountEndedContent(r.Payload["percent"], until, d.walletURL)
		}
	default:
		return // not an email-eligible kind; nothing to build
	}
	// smtp.SendMail has no timeout of its own, so run it on a goroutine and
	// race it against sendEligibleEmailTimeout: a hung connection then only
	// stalls this one row's log line, not the rest of the tick or the next
	// tick. The goroutine can leak if Send never returns (net/smtp gives no
	// way to cancel it), but that's a single bounded goroutine per hang, far
	// better than wedging the whole notifier loop.
	if err := sendWithTimeout(d.mailer, r.Email, subject, text, html); err != nil {
		log.Printf("notify email %s %s: %v", r.Kind, r.AccountID, err)
	}
}

// sendWithTimeout is mailer.Send raced against sendEligibleEmailTimeout (see
// sendEligibleEmail): a hung SMTP connection answers as a timeout error.
func sendWithTimeout(mailer email.Mailer, to, subject, text, html string) error {
	errCh := make(chan error, 1)
	go func() { errCh <- mailer.Send(to, subject, text, html) }()
	select {
	case err := <-errCh:
		return err
	case <-time.After(sendEligibleEmailTimeout):
		return fmt.Errorf("send timed out after %s", sendEligibleEmailTimeout)
	}
}

// runEmailNotifier polls the outbox and emails eligible rows every `every`,
// forever. Mirrors the cadence/idiom of the other background tickers in
// main.go (e.g. the notification-prune loop): a bare `for range`, no ctx
// parameter or select on Done — the process's top-level ctx is
// context.Background() for its whole lifetime, so those loops run until the
// process exits, same as this one.
func runEmailNotifier(st *store.Store, d notifyDeps, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	// seen is the per-process de-dup guard: once a row's ID has had an email
	// send attempted for it, it's never sent again by this process, no matter
	// how many more ticks find it still pending (see the "Known trade-off"
	// comment above and deliverEmailNotifications' doc comment). It lives for
	// the lifetime of this loop, not just one tick.
	seen := map[int64]struct{}{}
	d.termsTries = map[int64]int{}
	for range t.C {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		rows, err := st.ListPendingDeliveries(cctx, 100)
		cancel()
		if err != nil {
			log.Printf("notify email: list pending: %v", err)
			continue
		}
		// The sends get their own budget, and the mark a fresh one after
		// them: a batch of sequential SMTP sessions outlasts 15 s, and a mark
		// on a context that already expired failed every time, leaving the
		// sent rows pending — to go out again after a restart.
		dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Minute)
		ids := deliverEmailNotifications(dctx, rows, d, seen)
		dcancel()
		mctx, mcancel := context.WithTimeout(context.Background(), 15*time.Second)
		if err := st.MarkNotificationsDelivered(mctx, ids); err != nil {
			log.Printf("notify email: mark delivered: %v", err)
		}
		mcancel()
		// Evict any row no longer in the pending set: it's either been
		// marked delivered (by this worker or discordbot) or otherwise
		// dropped out of the batch, so its ID can safely be forgotten. This
		// bounds seen's size to currently-pending rows and lets a genuinely
		// new event for the same account/day (a new row ID) send again.
		current := make(map[int64]struct{}, len(rows))
		for _, r := range rows {
			current[r.ID] = struct{}{}
		}
		for id := range seen {
			if _, ok := current[id]; !ok {
				delete(seen, id)
			}
		}
		for id := range d.termsTries {
			if _, ok := current[id]; !ok {
				delete(d.termsTries, id)
			}
		}
	}
}

// partnerFromPayload reads the optional partner paragraph a service_shutdown
// row carries (announce-shutdown --partner-*): no name, no paragraph.
func partnerFromPayload(p map[string]string) email.ShutdownPartner {
	return email.ShutdownPartner{
		Name:     p["partner_name"],
		Offer:    p["partner_offer"],
		URL:      p["partner_url"],
		Help:     p["partner_help"],
		Code:     p["partner_code"],
		Referral: p["partner_referral"] == "yes",
	}
}

// sendReopenNotice sends "TrueTick is staying open" for one row and reports
// whether the row is done (sent); false is a send error a later tick retries.
func sendReopenNotice(r store.PendingDelivery, d notifyDeps) (done bool) {
	subject, text, html := email.ReopenContent()
	if err := sendWithTimeout(d.mailer, r.Email, subject, text, html); err != nil {
		log.Printf("notify email service_continues %s: %v", r.AccountID, err)
		return false
	}
	return true
}
