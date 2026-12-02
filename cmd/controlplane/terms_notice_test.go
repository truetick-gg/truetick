package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mchost/internal/store"
)

// termsDeps is testDeps for a terms_change mailing on September 27, 2026.
func termsDeps(m *fakeMailer) notifyDeps {
	d := testDeps(m)
	d.termsURL, d.privacyURL = "https://truetick.gg/terms", "https://truetick.gg/privacy"
	d.now = func() time.Time { return time.Date(2026, 9, 27, 9, 0, 0, 0, time.UTC) }
	return d
}

func termsRow(id int64, effective string) store.PendingDelivery {
	return store.PendingDelivery{ID: id, AccountID: fmt.Sprintf("acc-%d", id), Kind: "terms_change",
		Payload: map[string]string{"effective": effective}, Email: fmt.Sprintf("u%d@example.com", id)}
}

// A terms_change row (Terms §8, R-N5) is emailed to the account's address with
// the effective day and both pages; a row whose day can't be read is dropped
// for good — marked, never sent without a date.
func TestDeliverTermsChangeNotice(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{termsRow(1, "2026-10-12"), termsRow(2, "soon")}
	marked := deliverEmailNotifications(context.Background(), rows, termsDeps(m), nil)
	if len(m.sent) != 1 || m.sent[0].to != "u1@example.com" {
		t.Fatalf("sent %+v, want one notice to u1", m.sent)
	}
	if !strings.Contains(m.sent[0].subject, "October 12, 2026") || !strings.Contains(m.sent[0].text, "https://truetick.gg/terms") || !strings.Contains(m.sent[0].text, "https://truetick.gg/privacy") {
		t.Fatalf("notice %+v lacks the day or the pages", m.sent[0])
	}
	if len(marked) != 2 {
		t.Fatalf("marked %v — both unlinked rows are done", marked)
	}
}

// Fewer than 14 days left at send time: the notice may not promise §8's 14
// days any more — not sent, dropped (marked) with a loud log line.
func TestTermsNoticeNotSentUnderFourteenDays(t *testing.T) {
	m := &fakeMailer{}
	marked := deliverEmailNotifications(context.Background(), []store.PendingDelivery{termsRow(1, "2026-10-10")}, termsDeps(m), nil)
	if len(m.sent) != 0 || len(marked) != 1 {
		t.Fatalf("sent %d, marked %v — want nothing sent, the row dropped", len(m.sent), marked)
	}
}

// A tick sends at most termsNoticePerTick notices; the rest stay pending —
// neither marked nor seen — and the next tick sends them. Other kinds in the
// batch go out as before.
func TestTermsNoticesShareTheTick(t *testing.T) {
	m := &fakeMailer{}
	d := termsDeps(m)
	var rows []store.PendingDelivery
	for i := int64(1); i <= termsNoticePerTick+5; i++ {
		rows = append(rows, termsRow(i, "2026-10-12"))
	}
	rows = append(rows, store.PendingDelivery{ID: 99, AccountID: "acc-99", Kind: "low_balance", Payload: map[string]string{"balanceMicros": "100000", "runwayMinutes": "30"}, Email: "money@example.com"})
	seen := map[int64]struct{}{}
	marked := deliverEmailNotifications(context.Background(), rows, d, seen)
	if len(m.sent) != termsNoticePerTick+1 {
		t.Fatalf("sent %d, want %d notices and the money notice", len(m.sent), termsNoticePerTick)
	}
	if len(marked) != termsNoticePerTick+1 || len(seen) != termsNoticePerTick+1 {
		t.Fatalf("marked %d, seen %d — the 5 over the share must stay pending", len(marked), len(seen))
	}
	// The next tick: the same pending rows minus the marked ones.
	var next []store.PendingDelivery
	done := map[int64]bool{}
	for _, id := range marked {
		done[id] = true
	}
	for _, r := range rows {
		if !done[r.ID] {
			next = append(next, r)
		}
	}
	m.sent = nil
	if marked := deliverEmailNotifications(context.Background(), next, d, seen); len(m.sent) != 5 || len(marked) != 5 {
		t.Fatalf("next tick sent %d, marked %d — want the 5 left", len(m.sent), len(marked))
	}
}

// A failed send is retried on the next ticks (the row stays pending and
// unseen), up to termsNoticeTries, then given up — marked, logged.
func TestTermsNoticeRetriesThenGivesUp(t *testing.T) {
	m := &fakeMailer{err: errors.New("421 try again later")}
	d := termsDeps(m)
	d.termsTries = map[int64]int{}
	seen := map[int64]struct{}{}
	rows := []store.PendingDelivery{termsRow(1, "2026-10-12")}
	for try := 1; try <= termsNoticeTries; try++ {
		marked := deliverEmailNotifications(context.Background(), rows, d, seen)
		last := try == termsNoticeTries
		if (len(marked) == 1) != last {
			t.Fatalf("try %d: marked %v — want it pending until the last try", try, marked)
		}
		if _, ok := seen[1]; ok != last {
			t.Fatalf("try %d: seen %v — a row to retry must not be seen", try, ok)
		}
	}
	if len(m.sent) != termsNoticeTries {
		t.Fatalf("attempts %d, want %d", len(m.sent), termsNoticeTries)
	}
}

// A Discord-linked owner's terms_change row is emailed and marked by the email
// worker, like an unlinked one's: the bot leaves it alone, and §8 promises the
// notice by email (idle-removal review, I3). Other linked rows stay the bot's.
func TestTermsNoticeOnALinkedAccountIsEmailedAndMarkedHere(t *testing.T) {
	m := &fakeMailer{}
	row := termsRow(1, "2026-10-12")
	row.DiscordUserID = "d1"
	other := store.PendingDelivery{ID: 2, AccountID: "acc-2", Kind: "server_woke", DiscordUserID: "d2", Payload: map[string]string{"hostname": "x"}}
	marked := deliverEmailNotifications(context.Background(), []store.PendingDelivery{row, other}, termsDeps(m), nil)
	if len(m.sent) != 1 || m.sent[0].to != "u1@example.com" {
		t.Fatalf("sent %+v, want the notice emailed to u1", m.sent)
	}
	if len(marked) != 1 || marked[0] != 1 {
		t.Fatalf("marked %v, want only the terms_change row", marked)
	}
}
