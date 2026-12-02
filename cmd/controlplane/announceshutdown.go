package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"mchost/internal/api"
	"mchost/internal/email"
	"mchost/internal/store"
)

// shutdownNoticeRun is one announce-shutdown invocation past its flags.
type shutdownNoticeRun struct {
	closes string // YYYY-MM-DD: every server stops, the panel goes offline
	until  string // YYYY-MM-DD: last day to ask for a world copy or a refund
	send   bool
	only   string // one address, the test send; "" = everyone
	limit  int    // at most this many new notices, 0 = all
	// The optional paragraph pointing to another host (email.ShutdownPartner);
	// referral is "yes" or "no" and must be said when a partner is named.
	partnerName, partnerOffer, partnerURL, partnerHelp, partnerReferral string
	partnerCode                                                         string // optional promo code, shown on its own line
}

// announceShutdownMain is `controlplane announce-shutdown <config.yaml>
// --closes YYYY-MM-DD --until YYYY-MM-DD [--send] [--only EMAIL] [--limit N]`:
// the one-off producer of the "TrueTick is shutting down" email (founder,
// 2026-11-03). Like announce-terms it puts one service_shutdown row into the
// notifications outbox for every user with a verified email whose own account
// has a server, keyed service_shutdown:<closes>:<user id> — a user already
// queued is skipped — and the email notifier (notify.go) sends them over its
// next ticks, a few per tick. Without --send it only counts; --only is the
// test send to one address; --limit is for a mail plan with a daily limit.
func announceShutdownMain(args []string, out io.Writer) error {
	usage := fmt.Errorf("usage: controlplane announce-shutdown <config.yaml> --closes YYYY-MM-DD --until YYYY-MM-DD [--send] [--only EMAIL] [--limit N]")
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return usage
	}
	fs := flag.NewFlagSet("announce-shutdown", flag.ContinueOnError)
	fs.SetOutput(out)
	var run shutdownNoticeRun
	fs.StringVar(&run.closes, "closes", "", "the day every server stops, YYYY-MM-DD")
	fs.StringVar(&run.until, "until", "", "the last day a world copy or a refund can be asked for, YYYY-MM-DD")
	fs.BoolVar(&run.send, "send", false, "put the notices into the outbox (without it: count only)")
	fs.StringVar(&run.only, "only", "", "only this email address (a test send)")
	fs.IntVar(&run.limit, "limit", 0, "queue at most this many new notices (0: all)")
	fs.StringVar(&run.partnerName, "partner-name", "", "another host to point people to (optional)")
	fs.StringVar(&run.partnerOffer, "partner-offer", "", "what it offers TrueTick customers, e.g. \"20% off for 3 months with code TRUETICK\"")
	fs.StringVar(&run.partnerURL, "partner-url", "", "its https:// signup link")
	fs.StringVar(&run.partnerHelp, "partner-help", "", "where to ask it for help moving a server")
	fs.StringVar(&run.partnerReferral, "partner-referral", "", "yes|no: does TrueTick get a share of what it earns from customers we send (the email says so)")
	fs.StringVar(&run.partnerCode, "partner-code", "", "optional promo code, shown on a line of its own (needs the other --partner-* flags)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q; %v", fs.Args(), usage)
	}
	onlySet := false
	fs.Visit(func(f *flag.Flag) { onlySet = onlySet || f.Name == "only" })
	if onlySet && strings.TrimSpace(run.only) == "" {
		return fmt.Errorf("--only is empty — an empty address would mean everyone; give the address")
	}
	if run.limit < 0 {
		return fmt.Errorf("--limit %d: want 0 (all) or more", run.limit)
	}
	if _, err := loadConfig(args[0]); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return fmt.Errorf("DATABASE_URL must be set")
	}
	ctx := context.Background()
	st, err := store.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer st.Close()
	return announceShutdown(ctx, st, run, time.Now(), out)
}

// announceShutdown is announceShutdownMain past the flags and the store.
func announceShutdown(ctx context.Context, st termsNoticeStore, run shutdownNoticeRun, now time.Time, out io.Writer) error {
	closes, err := time.Parse("2006-01-02", run.closes)
	if err != nil {
		return fmt.Errorf("--closes %q: want YYYY-MM-DD", run.closes)
	}
	until, err := time.Parse("2006-01-02", run.until)
	if err != nil {
		return fmt.Errorf("--until %q: want YYYY-MM-DD", run.until)
	}
	today := now.UTC().Truncate(24 * time.Hour)
	if !closes.After(today) {
		return fmt.Errorf("--closes %s is not in the future (today is %s, UTC): the notice tells people to download their worlds before it", run.closes, today.Format("2006-01-02"))
	}
	if !until.After(closes) {
		return fmt.Errorf("--until %s must come after --closes %s", run.until, run.closes)
	}
	// The email can't be recalled: its days must be the ones the API refuses
	// with and the banner shows (api.ServiceClosesOn, ServiceRequestsUntil).
	if got := closes.Format("January 2, 2006"); got != api.ServiceClosesOn {
		return fmt.Errorf("--closes %s is %s, but the API and the banner say %s — fix one of them first", run.closes, got, api.ServiceClosesOn)
	}
	if got := until.Format("January 2, 2006"); got != api.ServiceRequestsUntil {
		return fmt.Errorf("--until %s is %s, but the banner says %s — fix one of them first", run.until, got, api.ServiceRequestsUntil)
	}
	partner, err := run.partner()
	if err != nil {
		return err
	}
	users, err := st.ListVerifiedServerOwnersForNotice(ctx)
	if err != nil {
		return fmt.Errorf("list server owners: %w", err)
	}
	if run.only != "" {
		var one []store.NoticeRecipient
		for _, u := range users {
			if strings.EqualFold(u.Email, run.only) {
				one = append(one, u)
			}
		}
		if len(one) == 0 {
			return fmt.Errorf("no server owner with a verified email %q", run.only)
		}
		users = one
	}
	prefix := "service_shutdown:" + run.closes + ":"
	queuedBefore, err := st.NotificationDedupKeysWithPrefix(ctx, prefix)
	if err != nil {
		return fmt.Errorf("read what is queued already: %w", err)
	}
	var todo []store.NoticeRecipient
	already := 0
	again := map[string]string{} // user id -> dedup key of a deliberate re-send
	for _, u := range users {
		if queuedBefore[prefix+u.UserID] {
			// --only on someone queued already is a deliberate re-send (a notice the
			// worker gave up on): a fresh key, so the outbox takes it.
			if run.only != "" {
				again[u.UserID] = fmt.Sprintf("%s%s:again:%d", prefix, u.UserID, now.Unix())
				todo = append(todo, u)
				continue
			}
			already++
			continue
		}
		todo = append(todo, u)
	}
	left := 0
	if run.limit > 0 && len(todo) > run.limit {
		left = len(todo) - run.limit
		todo = todo[:run.limit]
	}
	if !run.send {
		// Count only — and show the exact email, which can't be recalled once sent.
		subject, text, _ := email.ShutdownContent(closes, until, partner)
		fmt.Fprintf(out, "--- the email ---\nSubject: %s\n\n%s--- end ---\n", subject, strings.ReplaceAll(text, "\r\n", "\n"))
		fmt.Fprintf(out, "announce-shutdown %s: %d server owners with a verified email; %d queued already; %d would be queued now; %d left for a later run (count only — add --send)\n",
			run.closes, len(users), already, len(todo), left)
		return nil
	}
	payload := map[string]string{"closes": run.closes, "until": run.until}
	if partner.Name != "" {
		payload["partner_name"] = partner.Name
		payload["partner_offer"] = partner.Offer
		payload["partner_url"] = partner.URL
		payload["partner_help"] = partner.Help
		payload["partner_referral"] = run.partnerReferral
		payload["partner_code"] = partner.Code
	}
	queued := 0
	for _, u := range todo {
		n := store.Notification{
			AccountID: u.AccountID,
			Kind:      "service_shutdown",
			Payload:   payload,
			DedupKey:  prefix + u.UserID,
		}
		if k, ok := again[u.UserID]; ok {
			n.DedupKey = k
		}
		if err := st.InsertNotification(ctx, n); err != nil {
			return fmt.Errorf("queue the notice for user %s (after %d queued now; a rerun adds only the rest): %w", u.UserID, queued, err)
		}
		queued++
	}
	fmt.Fprintf(out, "announce-shutdown %s: queued %d now; %d were queued already; %d left for a later run\n", run.closes, queued, already, left)
	return nil
}

// partner checks the --partner-* flags: none at all, or every one of them —
// a name with no offer, link, help or disclosure answer would send a half
// recommendation nobody can act on, or one that hides our interest.
func (run shutdownNoticeRun) partner() (email.ShutdownPartner, error) {
	fields := []string{run.partnerName, run.partnerOffer, run.partnerURL, run.partnerHelp, run.partnerReferral}
	set := 0
	for _, f := range fields {
		if strings.TrimSpace(f) != "" {
			set++
		}
	}
	if set == 0 && strings.TrimSpace(run.partnerCode) != "" {
		return email.ShutdownPartner{}, fmt.Errorf("--partner-code needs the other --partner-* flags")
	}
	if set == 0 {
		return email.ShutdownPartner{}, nil
	}
	if set != len(fields) {
		return email.ShutdownPartner{}, fmt.Errorf("--partner-name, --partner-offer, --partner-url, --partner-help and --partner-referral go together: give all of them or none")
	}
	if run.partnerReferral != "yes" && run.partnerReferral != "no" {
		return email.ShutdownPartner{}, fmt.Errorf("--partner-referral %q: want yes or no", run.partnerReferral)
	}
	if !strings.HasPrefix(run.partnerURL, "https://") {
		return email.ShutdownPartner{}, fmt.Errorf("--partner-url %q: want an https:// link", run.partnerURL)
	}
	return email.ShutdownPartner{
		Name:     strings.TrimSpace(run.partnerName),
		Offer:    strings.TrimSpace(run.partnerOffer),
		URL:      strings.TrimSpace(run.partnerURL),
		Help:     strings.TrimSpace(run.partnerHelp),
		Code:     strings.TrimSpace(run.partnerCode),
		Referral: run.partnerReferral == "yes",
	}, nil
}
