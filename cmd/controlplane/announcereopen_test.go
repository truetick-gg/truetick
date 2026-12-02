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

// reopenFake is fakeTermsStore plus the two reads announce-reopen adds: the
// earlier (shutdown) recipients by id and the free-server count.
type reopenFake struct {
	*fakeTermsStore
	byID map[string]store.NoticeRecipient
	free int64
}

func (f *reopenFake) ListVerifiedUsersForNotice(_ context.Context, ids []string) ([]store.NoticeRecipient, error) {
	var out []store.NoticeRecipient
	for _, id := range ids {
		if u, ok := f.byID[id]; ok {
			out = append(out, u)
		}
	}
	return out, nil
}
func (f *reopenFake) CountServersByPlan(_ context.Context, plan string) (int64, error) {
	if plan == "free" {
		return f.free, nil
	}
	return 0, nil
}

// u1..u3 own servers now; u9 got the shutdown email but has no server any more.
func newReopenFake() *reopenFake {
	f := &reopenFake{fakeTermsStore: newFakeTermsStore(), byID: map[string]store.NoticeRecipient{
		"u9": {UserID: "u9", Email: "nine@example.com", AccountID: "a9"},
	}}
	f.queued = map[string]bool{shutdownPrefix + "u9": true, shutdownPrefix + "u1:again:5": true}
	return f
}

func runReopen(t *testing.T, st *reopenFake, run reopenNoticeRun) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := announceReopen(context.Background(), st, run, time.Date(2026, 11, 5, 15, 0, 0, 0, time.UTC), &out)
	return out.String(), err
}

// Recipients: current owners plus the shutdown email's, once each; the
// preview prints the email; --send queues a service_continues row each.
func TestAnnounceReopenRecipients(t *testing.T) {
	st := newReopenFake()
	out, err := runReopen(t, st, reopenNoticeRun{})
	if err != nil || len(st.inserted) != 0 || !strings.Contains(out, "Subject: Change of plans: TrueTick is staying open") || !strings.Contains(out, "4 would be queued") {
		t.Fatalf("preview: err %v out %q", err, out)
	}
	if _, err := runReopen(t, st, reopenNoticeRun{send: true, creditZeroed: true}); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, n := range st.inserted {
		if n.Kind != "service_continues" || !strings.HasPrefix(n.DedupKey, reopenPrefix) {
			t.Fatalf("row %+v", n)
		}
		got[strings.TrimPrefix(n.DedupKey, reopenPrefix)] = true
	}
	if len(got) != 4 || !got["u9"] || !got["u1"] {
		t.Fatalf("recipients %v, want u1 u2 u3 u9", got)
	}
}

// --send is refused while a free server exists, without --credit-zeroed, and
// from a build with the shutdown gate on; --only re-sends to the queued.
func TestAnnounceReopenGuards(t *testing.T) {
	st := newReopenFake()
	st.free = 2
	if _, err := runReopen(t, st, reopenNoticeRun{send: true, creditZeroed: true}); err == nil || !strings.Contains(err.Error(), "free server") {
		t.Fatalf("free servers left: %v", err)
	}
	st.free = 0
	if _, err := runReopen(t, st, reopenNoticeRun{send: true}); err == nil || !strings.Contains(err.Error(), "--credit-zeroed") {
		t.Fatalf("no ack: %v", err)
	}
	if len(st.inserted) != 0 {
		t.Fatalf("a refused run queued %d", len(st.inserted))
	}
	st.queued[reopenPrefix+"u2"] = true
	if _, err := runReopen(t, st, reopenNoticeRun{send: true, creditZeroed: true, only: "two@example.com"}); err != nil || len(st.inserted) != 1 || !strings.Contains(st.inserted[0].DedupKey, ":again:") {
		t.Fatalf("re-send: err %v inserted %+v", err, st.inserted)
	}
	api.ServiceClosing = true
	t.Cleanup(func() { api.ServiceClosing = false })
	if _, err := runReopen(t, newReopenFake(), reopenNoticeRun{send: true, creditZeroed: true}); err == nil || !strings.Contains(err.Error(), "shutdown gate") {
		t.Fatalf("gate on: %v", err)
	}
}

// Retired 2026-11-09: with every account comped, the EMERALD email would be false.
func TestAnnounceReopenRetiredWhileComped(t *testing.T) {
	prev := api.SignupCompUntil
	api.SignupCompUntil = time.Date(2026, 12, 1, 23, 59, 59, 0, time.UTC)
	t.Cleanup(func() { api.SignupCompUntil = prev })
	st := newReopenFake()
	if _, err := runReopen(t, st, reopenNoticeRun{}); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("retired: %v", err)
	}
	if len(st.inserted) != 0 {
		t.Fatalf("a retired run queued %d", len(st.inserted))
	}
}

// The worker sends it even on a Discord-linked account and marks it.
func TestDeliverReopenNotice(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{ID: 1, AccountID: "a1", Email: "one@example.com", DiscordUserID: "d1", Kind: "service_continues", Payload: map[string]string{}}}
	marked := deliverEmailNotifications(context.Background(), rows, notifyDeps{mailer: m}, map[int64]struct{}{})
	if len(m.sent) != 1 || m.sent[0].subject != "Change of plans: TrueTick is staying open" || len(marked) != 1 {
		t.Fatalf("sent %+v marked %v", m.sent, marked)
	}
}
