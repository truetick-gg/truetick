package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"mchost/internal/api"
	"mchost/internal/email"
	"mchost/internal/store"
)

// reopenNoticeRun is one announce-reopen invocation past its flags.
type reopenNoticeRun struct {
	send  bool
	only  string // one address, the test send; "" = everyone
	limit int    // at most this many new notices, 0 = all
	// creditZeroed is the operator's word that every unpaid credit is already
	// gone from wallets — the email says so and nothing in code can check it.
	creditZeroed bool
}

// reopenPrefix keys every "staying open" notice (one per user); shutdownPrefix
// keys the shutdown notice it follows (announce-shutdown --closes 2026-11-07).
const (
	reopenPrefix   = "service_continues:2026-11-05:"
	shutdownPrefix = "service_shutdown:2026-11-07:"
)

// reopenNoticeStore is what announce-reopen reads and writes.
type reopenNoticeStore interface {
	termsNoticeStore
	ListVerifiedUsersForNotice(ctx context.Context, ids []string) ([]store.NoticeRecipient, error)
	CountServersByPlan(ctx context.Context, plan string) (int64, error)
}

// announceReopenMain is `controlplane announce-reopen <config.yaml> [--send
// --credit-zeroed] [--only EMAIL] [--limit N]`: the one-off producer of the
// "TrueTick is staying open" email (founder, 2026-11-05), the reversal of
// announce-shutdown. It goes to everyone the shutdown email went to (servers
// or not) plus every current verified server owner, by the email worker a few
// per tick. Without --send it prints the email and counts.
func announceReopenMain(args []string, out io.Writer) error {
	usage := fmt.Errorf("usage: controlplane announce-reopen <config.yaml> [--send --credit-zeroed] [--only EMAIL] [--limit N]")
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return usage
	}
	fs := flag.NewFlagSet("announce-reopen", flag.ContinueOnError)
	fs.SetOutput(out)
	var run reopenNoticeRun
	fs.BoolVar(&run.send, "send", false, "put the notices into the outbox (without it: count only)")
	fs.BoolVar(&run.creditZeroed, "credit-zeroed", false, "confirm every unpaid credit (signup, promo, Earn, referral, grants) is already removed from wallets — required with --send")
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
	return announceReopen(ctx, st, run, time.Now(), out)
}

// announceReopen is announceReopenMain past the flags and the store.
func announceReopen(ctx context.Context, st reopenNoticeStore, run reopenNoticeRun, now time.Time, out io.Writer) error {
	// The email says sign-ups and top-ups are open: never send it from a
	// binary that still has the shutdown gate on.
	if api.ServiceClosing {
		return fmt.Errorf("the shutdown gate (api.ServiceClosing) is still on in this build — the email would be false")
	}
	// Retired 2026-11-09: the email promises 30 % off with EMERALD, but every
	// account is comped (free) until December 1 and EMERALD refuses on a comp.
	if !api.SignupCompUntil.IsZero() {
		return fmt.Errorf("announce-reopen is retired: it promises EMERALD 30%%, but accounts are comped (free) until %s", api.SignupCompUntil.Format("2006-01-02"))
	}
	// It also says free servers are gone and unpaid credit removed: refuse to
	// queue it before both are true.
	if run.send {
		free, err := st.CountServersByPlan(ctx, "free")
		if err != nil {
			return fmt.Errorf("count free servers: %w", err)
		}
		if free > 0 {
			return fmt.Errorf("%d free server(s) still exist — the email says free servers have been removed; remove them first", free)
		}
		if !run.creditZeroed {
			return fmt.Errorf("the email says unpaid credit has been removed — zero it first, then add --credit-zeroed")
		}
	}
	users, err := reopenRecipients(ctx, st)
	if err != nil {
		return err
	}
	if run.only != "" {
		var one []store.NoticeRecipient
		for _, u := range users {
			if strings.EqualFold(u.Email, run.only) {
				one = append(one, u)
			}
		}
		if len(one) == 0 {
			return fmt.Errorf("no recipient with a verified email %q", run.only)
		}
		users = one
	}
	queuedBefore, err := st.NotificationDedupKeysWithPrefix(ctx, reopenPrefix)
	if err != nil {
		return fmt.Errorf("read what is queued already: %w", err)
	}
	var todo []store.NoticeRecipient
	keys := map[string]string{}
	already := 0
	for _, u := range users {
		key := reopenPrefix + u.UserID
		if queuedBefore[key] {
			if run.only == "" {
				already++
				continue
			}
			key = fmt.Sprintf("%s:again:%d", key, now.Unix()) // deliberate re-send
		}
		keys[u.UserID] = key
		todo = append(todo, u)
	}
	left := 0
	if run.limit > 0 && len(todo) > run.limit {
		left = len(todo) - run.limit
		todo = todo[:run.limit]
	}
	if !run.send {
		subject, text, _ := email.ReopenContent()
		fmt.Fprintf(out, "--- the email ---\nSubject: %s\n\n%s--- end ---\n", subject, strings.ReplaceAll(text, "\r\n", "\n"))
		fmt.Fprintf(out, "announce-reopen: %d recipients with a verified email; %d queued already; %d would be queued now; %d left for a later run (count only — add --send --credit-zeroed)\n",
			len(users), already, len(todo), left)
		return nil
	}
	queued := 0
	for _, u := range todo {
		n := store.Notification{AccountID: u.AccountID, Kind: "service_continues", Payload: map[string]string{}, DedupKey: keys[u.UserID]}
		if err := st.InsertNotification(ctx, n); err != nil {
			return fmt.Errorf("queue the notice for user %s (after %d queued now; a rerun adds only the rest): %w", u.UserID, queued, err)
		}
		queued++
	}
	fmt.Fprintf(out, "announce-reopen: queued %d now; %d were queued already; %d left for a later run\n", queued, already, left)
	return nil
}

// reopenRecipients is everyone the shutdown email was queued for (whether or
// not they still have a server — a removed free server's owner is exactly who
// the backup offer is for) plus every current verified server owner, once
// each, ordered by user id so --limit batches are stable across runs.
func reopenRecipients(ctx context.Context, st reopenNoticeStore) ([]store.NoticeRecipient, error) {
	keys, err := st.NotificationDedupKeysWithPrefix(ctx, shutdownPrefix)
	if err != nil {
		return nil, fmt.Errorf("read the shutdown notice's recipients: %w", err)
	}
	seen := map[string]bool{}
	var ids []string
	for k := range keys {
		id := strings.TrimPrefix(k, shutdownPrefix)
		if i := strings.Index(id, ":again:"); i >= 0 {
			id = id[:i]
		}
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	earlier, err := st.ListVerifiedUsersForNotice(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list the shutdown notice's recipients: %w", err)
	}
	owners, err := st.ListVerifiedServerOwnersForNotice(ctx)
	if err != nil {
		return nil, fmt.Errorf("list server owners: %w", err)
	}
	byID := map[string]store.NoticeRecipient{}
	for _, u := range append(earlier, owners...) {
		byID[u.UserID] = u
	}
	out := make([]store.NoticeRecipient, 0, len(byID))
	for _, u := range byID {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
	return out, nil
}
