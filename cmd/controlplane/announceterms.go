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
	"mchost/internal/store"
)

// termsNoticeLead is the least time between a Terms change's notice and the
// day it takes effect: Terms §8 announces a material change at least 14 days
// ahead, on the Terms page and by email. The email notifier checks it again
// right before each send (sendTermsNotice).
const termsNoticeLead = 14 * 24 * time.Hour

// termsNoticeQueueDays is how many calendar days (UTC) ahead the day must be
// when the notices are queued: 14, plus a day of slack — the queue drains over
// ticks (termsNoticePerTick), retries and, on a mail plan with a daily limit,
// days; a notice that would reach someone with under 14 days left is not sent.
const termsNoticeQueueDays = 15

// effectiveDay is the day the announced change takes effect: the paid idle
// reaper's first day. A var so the tests can announce their own day.
var effectiveDay = api.PaidReapFrom

// termsNoticeStore is what announce-terms reads and writes.
type termsNoticeStore interface {
	ListVerifiedServerOwnersForNotice(ctx context.Context) ([]store.NoticeRecipient, error)
	NotificationDedupKeysWithPrefix(ctx context.Context, prefix string) (map[string]bool, error)
	InsertNotification(ctx context.Context, n store.Notification) error
}

// termsNoticeRun is one announce-terms invocation past its flags.
type termsNoticeRun struct {
	effective string // YYYY-MM-DD
	send      bool
	only      string // one address, the test send; "" = everyone
	limit     int    // at most this many new notices, 0 = all
}

// announceTermsMain is `controlplane announce-terms <config.yaml> --effective
// YYYY-MM-DD [--send] [--only EMAIL] [--limit N]`: the one-off producer of the
// Terms §8 email notice (the removal of paid servers that haven't run for 60
// days). It puts one terms_change row into the notifications outbox for every
// user with a verified email whose own account has a server, on that account,
// keyed terms_change:<day>:<user id> — a user already
// queued is skipped and counted as such — and the email notifier (notify.go)
// sends them over its next ticks; the Discord bot DMs the linked accounts.
// Without --send it only counts. --only is the test send to one address;
// --limit queues at most N new notices, for a mail plan with a daily limit
// (run it again the next day for the rest).
func announceTermsMain(args []string, out io.Writer) error {
	usage := fmt.Errorf("usage: controlplane announce-terms <config.yaml> --effective YYYY-MM-DD [--send] [--only EMAIL] [--limit N]")
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return usage
	}
	fs := flag.NewFlagSet("announce-terms", flag.ContinueOnError)
	fs.SetOutput(out)
	var run termsNoticeRun
	fs.StringVar(&run.effective, "effective", "", fmt.Sprintf("the day the change takes effect, YYYY-MM-DD — at least %d days away", termsNoticeQueueDays))
	fs.BoolVar(&run.send, "send", false, "put the notices into the outbox (without it: count only)")
	fs.StringVar(&run.only, "only", "", "only this email address (a test send)")
	fs.IntVar(&run.limit, "limit", 0, "queue at most this many new notices (0: all)")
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
	return announceTerms(ctx, st, run, time.Now(), out)
}

// announceTerms is announceTermsMain past the flags and the store, for tests.
func announceTerms(ctx context.Context, st termsNoticeStore, run termsNoticeRun, now time.Time, out io.Writer) error {
	day, err := time.Parse("2006-01-02", run.effective)
	if err != nil {
		return fmt.Errorf("--effective %q: want YYYY-MM-DD", run.effective)
	}
	// Calendar days, in UTC: a notice queued on September 27 may announce a
	// change taking effect on October 12.
	earliest := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, termsNoticeQueueDays)
	if day.Before(earliest) {
		return fmt.Errorf("--effective %s is too near: Terms §8 announces a material change at least 14 days before it takes effect, and the notices need a day to go out — the earliest day now is %s", run.effective, earliest.Format("2006-01-02"))
	}
	// The change announced is the paid idle reaper's: it starts on
	// api.PaidReapFrom whatever is announced, so announcing another day would
	// let it remove servers inside the announced period (idle-removal
	// review, I4). Move both together — the constant, and
	// TERMS_CHANGE_EFFECTIVE on /terms.
	if want := effectiveDay.Format("2006-01-02"); run.effective != want {
		return fmt.Errorf("--effective %s: the change takes effect on %s (api.PaidReapFrom) — announce that day, or move the reaper's day and the /terms notice first", run.effective, want)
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
	prefix := "terms_change:" + run.effective + ":"
	queuedBefore, err := st.NotificationDedupKeysWithPrefix(ctx, prefix)
	if err != nil {
		return fmt.Errorf("read what is queued already: %w", err)
	}
	var todo []store.NoticeRecipient
	already := 0
	for _, u := range users {
		if queuedBefore[prefix+u.UserID] {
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
		fmt.Fprintf(out, "announce-terms %s: %d server owners with a verified email; %d queued already; %d would be queued now; %d left for a later run (count only — add --send)\n",
			run.effective, len(users), already, len(todo), left)
		return nil
	}
	queued := 0
	for _, u := range todo {
		n := store.Notification{
			AccountID: u.AccountID,
			Kind:      "terms_change",
			Payload:   map[string]string{"effective": run.effective},
			DedupKey:  prefix + u.UserID,
		}
		if err := st.InsertNotification(ctx, n); err != nil {
			return fmt.Errorf("queue the notice for user %s (after %d queued now; a rerun adds only the rest): %w", u.UserID, queued, err)
		}
		queued++
	}
	fmt.Fprintf(out, "announce-terms %s: queued %d now; %d were queued already; %d left for a later run\n", run.effective, queued, already, left)
	return nil
}
