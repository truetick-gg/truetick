package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"mchost/internal/store"
)

type fakeTermsStore struct {
	users    []store.NoticeRecipient
	queued   map[string]bool // dedup keys already in the outbox
	inserted []store.Notification
}

func (f *fakeTermsStore) ListVerifiedServerOwnersForNotice(context.Context) ([]store.NoticeRecipient, error) {
	return f.users, nil
}

func (f *fakeTermsStore) NotificationDedupKeysWithPrefix(_ context.Context, prefix string) (map[string]bool, error) {
	out := map[string]bool{}
	for k := range f.queued {
		if strings.HasPrefix(k, prefix) {
			out[k] = true
		}
	}
	return out, nil
}

func (f *fakeTermsStore) InsertNotification(_ context.Context, n store.Notification) error {
	f.inserted = append(f.inserted, n)
	return nil
}

func newFakeTermsStore() *fakeTermsStore {
	return &fakeTermsStore{users: []store.NoticeRecipient{
		{UserID: "u1", Email: "One@Example.com", AccountID: "a1"},
		{UserID: "u2", Email: "two@example.com", AccountID: "a2"},
		{UserID: "u3", Email: "three@example.com", AccountID: "a3"},
	}}
}

var termsNow = time.Date(2026, 9, 27, 9, 0, 0, 0, time.UTC)

// These tests announce October 12, 2026: the reaper's day stands in for it.
func init() { effectiveDay = time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC) }

// A day far enough off but not the reaper's (api.PaidReapFrom) is refused:
// the reaper would start inside the announced period, or announce late.
func TestAnnounceTermsRefusesADayThatIsNotTheReapers(t *testing.T) {
	st := newFakeTermsStore()
	_, err := runTerms(t, st, termsNoticeRun{effective: "2026-10-13", send: true})
	if err == nil || !strings.Contains(err.Error(), "api.PaidReapFrom") || len(st.inserted) != 0 {
		t.Fatalf("err %v, queued %d — want a refusal naming api.PaidReapFrom and nothing queued", err, len(st.inserted))
	}
}

func runTerms(t *testing.T, st *fakeTermsStore, run termsNoticeRun) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := announceTerms(context.Background(), st, run, termsNow, &out)
	return out.String(), err
}

// Without --send it counts and queues nothing.
func TestAnnounceTermsCountsOnly(t *testing.T) {
	st := newFakeTermsStore()
	out, err := runTerms(t, st, termsNoticeRun{effective: "2026-10-12"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.inserted) != 0 || !strings.Contains(out, "3 server owners") || !strings.Contains(out, "3 would be queued now") {
		t.Fatalf("queued %+v, said %q — want a count and nothing queued", st.inserted, out)
	}
}

// --send queues one terms_change row per user, for the user's own account,
// keyed so a rerun adds nothing (the outbox's ON CONFLICT (dedup_key)).
func TestAnnounceTermsQueuesOnePerUser(t *testing.T) {
	st := newFakeTermsStore()
	if _, err := runTerms(t, st, termsNoticeRun{effective: "2026-10-12", send: true}); err != nil {
		t.Fatal(err)
	}
	if len(st.inserted) != 3 {
		t.Fatalf("queued %d, want 3", len(st.inserted))
	}
	for i, u := range st.users {
		n := st.inserted[i]
		if n.Kind != "terms_change" || n.AccountID != u.AccountID || n.DedupKey != "terms_change:2026-10-12:"+u.UserID || n.Payload["effective"] != "2026-10-12" {
			t.Fatalf("row %d = %+v, want terms_change for %s", i, n, u.AccountID)
		}
	}
}

// A rerun says what it added and what was there — it doesn't claim a user
// whose notice was queued before (M1 of the review).
func TestAnnounceTermsSkipsAndCountsTheQueued(t *testing.T) {
	st := newFakeTermsStore()
	st.queued = map[string]bool{"terms_change:2026-10-12:u2": true, "terms_change:2026-10-20:u3": true}
	out, err := runTerms(t, st, termsNoticeRun{effective: "2026-10-12", send: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.inserted) != 2 || st.inserted[0].AccountID != "a1" || st.inserted[1].AccountID != "a3" {
		t.Fatalf("queued %+v, want a1 and a3 (u2 was queued for this day; u3 only for another)", st.inserted)
	}
	if !strings.Contains(out, "queued 2 now; 1 were queued already") {
		t.Fatalf("said %q", out)
	}
}

// --limit queues at most N new notices: a mail plan with a daily limit sends
// the rest on later days.
func TestAnnounceTermsLimit(t *testing.T) {
	st := newFakeTermsStore()
	out, err := runTerms(t, st, termsNoticeRun{effective: "2026-10-12", send: true, limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.inserted) != 2 || !strings.Contains(out, "1 left for a later run") {
		t.Fatalf("queued %d, said %q — want 2 and 1 left", len(st.inserted), out)
	}
}

// --only is the test send: one address, whatever its case.
func TestAnnounceTermsOnlyOneAddress(t *testing.T) {
	st := newFakeTermsStore()
	if _, err := runTerms(t, st, termsNoticeRun{effective: "2026-10-12", send: true, only: "one@example.com"}); err != nil {
		t.Fatal(err)
	}
	if len(st.inserted) != 1 || st.inserted[0].AccountID != "a1" {
		t.Fatalf("queued %+v, want only a1", st.inserted)
	}
	if _, err := runTerms(t, st, termsNoticeRun{effective: "2026-10-12", send: true, only: "nobody@example.com"}); err == nil {
		t.Fatal("an address no verified user has was accepted")
	}
}

// Terms §8 plus a day to send: the day must be at least 15 calendar days
// (UTC) ahead — a nearer day is refused before anything is queued; a bad day
// too.
func TestAnnounceTermsNeedsFifteenDays(t *testing.T) {
	for _, day := range []string{"2026-10-11", "2026-09-30", "12 October"} {
		st := newFakeTermsStore()
		if _, err := runTerms(t, st, termsNoticeRun{effective: day, send: true}); err == nil || len(st.inserted) != 0 {
			t.Fatalf("effective %q: err %v, queued %d — want a refusal and nothing queued", day, err, len(st.inserted))
		}
	}
	// Late on the 27th (UTC) counts as the 27th: the 12th is still 15 days on.
	st := newFakeTermsStore()
	var out bytes.Buffer
	if err := announceTerms(context.Background(), st, termsNoticeRun{effective: "2026-10-12"}, time.Date(2026, 9, 27, 23, 59, 0, 0, time.UTC), &out); err != nil {
		t.Fatalf("late on the 27th: %v", err)
	}
}

// The flags a hurried operator gets wrong fail before anything else: an empty
// --only would otherwise mean everyone, and a stray word would be ignored.
func TestAnnounceTermsFlagsFailClosed(t *testing.T) {
	for _, args := range [][]string{
		{"config.yaml", "--effective", "2026-10-12", "--only", "", "--send"},
		{"config.yaml", "--effective", "2026-10-12", "--send", "everyone"},
		{"config.yaml", "--effective", "2026-10-12", "--limit", "-1"},
		{"--effective", "2026-10-12"},
	} {
		if err := announceTermsMain(args, &bytes.Buffer{}); err == nil {
			t.Fatalf("args %q were accepted", args)
		}
	}
}
