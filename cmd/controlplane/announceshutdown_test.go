package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"mchost/internal/api"
	"mchost/internal/store"
)

var shutdownNow = time.Date(2026, 11, 3, 15, 0, 0, 0, time.UTC)

func runShutdown(t *testing.T, st *fakeTermsStore, run shutdownNoticeRun) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := announceShutdown(context.Background(), st, run, shutdownNow, &out)
	return out.String(), err
}

// The notice queues one service_shutdown row per verified owner with both
// days, skips anyone queued already, and only counts without --send.
func TestAnnounceShutdownQueues(t *testing.T) {
	st := newFakeTermsStore()
	st.queued = map[string]bool{"service_shutdown:2026-11-07:u2": true}
	out, err := runShutdown(t, st, shutdownNoticeRun{closes: "2026-11-07", until: "2026-12-07"})
	if err != nil || len(st.inserted) != 0 || !strings.Contains(out, "2 would be queued") {
		t.Fatalf("count-only: err %v, queued %d, out %q", err, len(st.inserted), out)
	}
	if _, err := runShutdown(t, st, shutdownNoticeRun{closes: "2026-11-07", until: "2026-12-07", send: true}); err != nil {
		t.Fatal(err)
	}
	if len(st.inserted) != 2 {
		t.Fatalf("queued %d, want 2 (u2 was queued already)", len(st.inserted))
	}
	for _, n := range st.inserted {
		if n.Kind != "service_shutdown" || n.Payload["closes"] != "2026-11-07" || n.Payload["until"] != "2026-12-07" || !strings.HasPrefix(n.DedupKey, "service_shutdown:2026-11-07:") {
			t.Fatalf("row %+v", n)
		}
	}
}

// A closing day that is today or past, or an until before it, is refused.
func TestAnnounceShutdownRefusesBadDays(t *testing.T) {
	for _, run := range []shutdownNoticeRun{
		{closes: "2026-11-03", until: "2026-12-07", send: true},
		{closes: "2026-11-07", until: "2026-11-07", send: true},
		{closes: "nope", until: "2026-12-07", send: true},
	} {
		st := newFakeTermsStore()
		if _, err := runShutdown(t, st, run); err == nil || len(st.inserted) != 0 {
			t.Fatalf("%+v: err %v, queued %d — want a refusal", run, err, len(st.inserted))
		}
	}
}

// The email worker sends the shutdown notice even on a Discord-linked account
// (the bot skips it) and marks the row; a closing day already come drops it
// unsent.
func TestDeliverShutdownNotice(t *testing.T) {
	m := &fakeMailer{}
	d := notifyDeps{mailer: m, now: func() time.Time { return shutdownNow }}
	rows := []store.PendingDelivery{
		{ID: 1, AccountID: "a1", Email: "one@example.com", DiscordUserID: "d1", Kind: "service_shutdown", Payload: map[string]string{"closes": "2026-11-07", "until": "2026-12-07"}},
		{ID: 2, AccountID: "a2", Email: "two@example.com", Kind: "service_shutdown", Payload: map[string]string{"closes": "2026-11-02", "until": "2026-12-07"}},
	}
	marked := deliverEmailNotifications(context.Background(), rows, d, map[int64]struct{}{})
	if len(m.sent) != 1 || m.sent[0].to != "one@example.com" || m.sent[0].subject != "TrueTick is shutting down on November 7, 2026" {
		t.Fatalf("sent %+v", m.sent)
	}
	if len(marked) != 2 {
		t.Fatalf("marked %v, want both rows (one sent, one dropped)", marked)
	}
}

// Days that differ from the API's and the banner's are refused: the email
// can't be recalled.
func TestAnnounceShutdownRefusesDaysOffTheBanner(t *testing.T) {
	for _, run := range []shutdownNoticeRun{
		{closes: "2026-11-08", until: "2026-12-07", send: true},
		{closes: "2026-11-07", until: "2026-12-08", send: true},
	} {
		st := newFakeTermsStore()
		if _, err := runShutdown(t, st, run); err == nil || !strings.Contains(err.Error(), "banner") || len(st.inserted) != 0 {
			t.Fatalf("%+v: err %v, queued %d — want a refusal naming the banner", run, err, len(st.inserted))
		}
	}
}

// --only on someone queued already re-sends under a fresh key (a notice the
// worker gave up on); without --only they stay skipped.
func TestAnnounceShutdownOnlyResends(t *testing.T) {
	st := newFakeTermsStore()
	st.queued = map[string]bool{"service_shutdown:2026-11-07:u2": true}
	if _, err := runShutdown(t, st, shutdownNoticeRun{closes: "2026-11-07", until: "2026-12-07", send: true, only: "two@example.com"}); err != nil {
		t.Fatal(err)
	}
	if len(st.inserted) != 1 || !strings.HasPrefix(st.inserted[0].DedupKey, "service_shutdown:2026-11-07:u2:again:") {
		t.Fatalf("inserted %+v, want one re-send for u2 under a fresh key", st.inserted)
	}
}

// While the service closes, emails that ask for a top-up are not sent (top-ups
// are closed) but their rows are still marked.
func TestShutdownSkipsTopUpNudges(t *testing.T) {
	api.ServiceClosing = true
	t.Cleanup(func() { api.ServiceClosing = false })
	m := &fakeMailer{}
	rows := []store.PendingDelivery{
		{ID: 1, AccountID: "a1", Email: "one@example.com", Kind: "low_balance", Payload: map[string]string{"balanceMicros": "1000", "runwayMinutes": "60"}},
		{ID: 2, AccountID: "a1", Email: "one@example.com", Kind: "autotopup_link", Payload: map[string]string{"amountMicros": "1000", "balanceMicros": "1000"}},
	}
	marked := deliverEmailNotifications(context.Background(), rows, notifyDeps{mailer: m}, map[int64]struct{}{})
	if len(m.sent) != 0 || len(marked) != 2 {
		t.Fatalf("sent %d, marked %v — want nothing sent, both marked", len(m.sent), marked)
	}
}

// The --partner-* flags go all together or not at all, with an https link and
// a yes/no referral answer; given, they ride in every row's payload and the
// worker renders them.
func TestAnnounceShutdownPartner(t *testing.T) {
	base := shutdownNoticeRun{closes: "2026-11-07", until: "2026-12-07", send: true}
	half := base
	half.partnerName = "CarlHost"
	if _, err := runShutdown(t, newFakeTermsStore(), half); err == nil || !strings.Contains(err.Error(), "go together") {
		t.Fatalf("half a partner: %v", err)
	}
	full := base
	full.partnerName, full.partnerOffer, full.partnerURL, full.partnerHelp, full.partnerReferral = "CarlHost", "20% off", "http://x", "their Discord", "yes"
	if _, err := runShutdown(t, newFakeTermsStore(), full); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("http link: %v", err)
	}
	full.partnerURL, full.partnerReferral = "https://example.com", "maybe"
	if _, err := runShutdown(t, newFakeTermsStore(), full); err == nil || !strings.Contains(err.Error(), "yes or no") {
		t.Fatalf("referral maybe: %v", err)
	}
	full.partnerReferral = "yes"
	st := newFakeTermsStore()
	if _, err := runShutdown(t, st, full); err != nil {
		t.Fatal(err)
	}
	if len(st.inserted) != 3 || st.inserted[0].Payload["partner_name"] != "CarlHost" || st.inserted[0].Payload["partner_referral"] != "yes" {
		t.Fatalf("payload %+v", st.inserted)
	}
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{ID: 1, AccountID: "a1", Email: "one@example.com", Kind: "service_shutdown", Payload: st.inserted[0].Payload}}
	deliverEmailNotifications(context.Background(), rows, notifyDeps{mailer: m, now: func() time.Time { return shutdownNow }}, map[int64]struct{}{})
	if len(m.sent) != 1 || !strings.Contains(m.sent[0].text, "CarlHost offers TrueTick customers 20% off") || !strings.Contains(m.sent[0].text, "Full disclosure") {
		t.Fatalf("sent %+v", m.sent)
	}
	// Count only prints the exact email.
	full.send = false
	out, err := runShutdown(t, newFakeTermsStore(), full)
	if err != nil || !strings.Contains(out, "Subject: TrueTick is shutting down on November 7, 2026") || !strings.Contains(out, "CarlHost offers") {
		t.Fatalf("preview: err %v, out %q", err, out)
	}
}

// --partner-code rides in the payload and needs the other partner flags.
func TestAnnounceShutdownPartnerCode(t *testing.T) {
	alone := shutdownNoticeRun{closes: "2026-11-07", until: "2026-12-07", send: true, partnerCode: "truetick"}
	if _, err := runShutdown(t, newFakeTermsStore(), alone); err == nil || !strings.Contains(err.Error(), "--partner-code needs") {
		t.Fatalf("a code alone: %v", err)
	}
	full := alone
	full.partnerName, full.partnerOffer, full.partnerURL, full.partnerHelp, full.partnerReferral = "CarlHost", "30% off", "https://carlhost.com/", "their website", "no"
	st := newFakeTermsStore()
	if _, err := runShutdown(t, st, full); err != nil {
		t.Fatal(err)
	}
	if st.inserted[0].Payload["partner_code"] != "truetick" {
		t.Fatalf("payload %+v", st.inserted[0].Payload)
	}
	if got := partnerFromPayload(st.inserted[0].Payload); got.Code != "truetick" {
		t.Fatalf("partner %+v", got)
	}
}
