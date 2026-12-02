package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mchost/internal/email"
	"mchost/internal/store"
)

// fakeMailer records every Send call so tests can assert on to/subject
// without a live SMTP server.
type fakeMailer struct {
	sent []struct{ to, subject, text string }
	err  error
}

func (f *fakeMailer) Send(to, subject, text, _ string) error {
	f.sent = append(f.sent, struct{ to, subject, text string }{to, subject, text})
	return f.err
}

func testDeps(m *fakeMailer) notifyDeps {
	// Wrap m into the email.Mailer interface only when non-nil: assigning a
	// nil *fakeMailer directly would produce a non-nil interface holding a nil
	// pointer (the classic Go typed-nil gotcha), which would defeat the "mailer
	// == nil means inert" check in sendEligibleEmail and panic on Send.
	var mailer email.Mailer
	if m != nil {
		mailer = m
	}
	return notifyDeps{
		mailer:    mailer,
		walletURL: "https://truetick.gg/dashboard/wallet",
		balance: func(_ context.Context, accountID string) (int64, error) {
			if accountID == "acc-balerr" {
				return 0, errors.New("wallet lookup failed")
			}
			return 1_500_000, nil // $1.50
		},
		serverName: func(_ context.Context, serverID string) (string, bool) {
			if serverID == "srv-unknown" {
				return "", false
			}
			return "survival-1", true
		},
		serverURL: func(serverID string) string {
			return "https://truetick.gg/dashboard/servers/" + serverID + "#plan-switch"
		},
	}
}

// Unlinked account (no Discord): the discordbot process's ListPendingNotifications
// (INNER JOIN discord_links) will never see this row, so this worker must be
// the one to mark it delivered — otherwise it pends forever.
func TestDeliverEmailNotificationsUnlinkedEligibleSendsAndMarks(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{
		{ID: 1, AccountID: "acc-1", Kind: "low_balance", Email: "a@example.com", DiscordUserID: ""},
	}
	toMark := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 1 || m.sent[0].to != "a@example.com" {
		t.Fatalf("want 1 email to a@example.com, got %+v", m.sent)
	}
	if len(toMark) != 1 || toMark[0] != 1 {
		t.Fatalf("want row 1 marked delivered, got %v", toMark)
	}
}

// Linked account: email fires in addition to the Discord DM, but this worker
// must NOT claim delivered_at — the discordbot process owns that for rows it
// can see, so its own transient-failure retry logic isn't short-circuited.
func TestDeliverEmailNotificationsLinkedEligibleSendsButDoesNotMark(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{
		{ID: 2, AccountID: "acc-2", Kind: "server_stopped_no_balance", ServerID: "srv-1", Email: "b@example.com", DiscordUserID: "duser42"},
	}
	toMark := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 1 || m.sent[0].to != "b@example.com" {
		t.Fatalf("want 1 email to b@example.com, got %+v", m.sent)
	}
	if len(toMark) != 0 {
		t.Fatalf("linked row must be left for the discordbot worker to mark, got %v", toMark)
	}
}

// Idle kinds (server_woke/server_slept) are never email-eligible. Unlinked +
// idle must still be marked delivered so it doesn't pend forever (the brief's
// explicit requirement); linked + idle is left alone for the discordbot
// worker, same as any other kind it already handles today.
func TestDeliverEmailNotificationsIdleKindNeverEmailed(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{
		{ID: 3, AccountID: "acc-3", Kind: "server_woke", Email: "c@example.com", DiscordUserID: ""},
		{ID: 4, AccountID: "acc-4", Kind: "server_slept", Email: "d@example.com", DiscordUserID: "duser99"},
	}
	toMark := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 0 {
		t.Fatalf("idle kinds must never be emailed, got %+v", m.sent)
	}
	if len(toMark) != 1 || toMark[0] != 3 {
		t.Fatalf("want only the unlinked idle row (3) marked, got %v", toMark)
	}
}

// A nil mailer (SMTP not configured — dev/inert) must not panic and must not
// block marking an unlinked row delivered.
func TestDeliverEmailNotificationsNilMailerStaysInert(t *testing.T) {
	rows := []store.PendingDelivery{
		{ID: 5, AccountID: "acc-5", Kind: "low_balance", Email: "e@example.com", DiscordUserID: ""},
	}
	toMark := deliverEmailNotifications(context.Background(), rows, testDeps(nil), nil)
	if len(toMark) != 1 || toMark[0] != 5 {
		t.Fatalf("nil mailer must not block marking delivered, got %v", toMark)
	}
}

// An empty Email (shouldn't happen — ListPendingDeliveries inner-joins users
// — but defends against a malformed row) must not be sent to.
func TestDeliverEmailNotificationsEmptyEmailSkipsSend(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{
		{ID: 6, AccountID: "acc-6", Kind: "low_balance", Email: "", DiscordUserID: ""},
	}
	toMark := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 0 {
		t.Fatalf("empty email must not be sent to, got %+v", m.sent)
	}
	if len(toMark) != 1 {
		t.Fatalf("row is still unlinked-owned and must be marked, got %v", toMark)
	}
}

// A wallet lookup error for low_balance must log-and-skip the send (not
// panic, not fabricate a balance) while still letting the unlinked row be
// marked delivered so it doesn't pend forever on a persistently broken wallet
// read.
func TestDeliverEmailNotificationsBalanceLookupErrorSkipsSend(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{
		{ID: 7, AccountID: "acc-balerr", Kind: "low_balance", Email: "f@example.com", DiscordUserID: ""},
	}
	toMark := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 0 {
		t.Fatalf("balance lookup error must skip the send, got %+v", m.sent)
	}
	if len(toMark) != 1 {
		t.Fatalf("row must still be marked delivered, got %v", toMark)
	}
}

// server_stopped_no_balance falls back to the raw server id when the name
// lookup misses (e.g. the server was since deleted) rather than sending a
// blank/garbled name.
func TestDeliverEmailNotificationsServerNameFallsBackToID(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{
		{ID: 8, AccountID: "acc-8", Kind: "server_stopped_no_balance", ServerID: "srv-unknown", Email: "g@example.com", DiscordUserID: ""},
	}
	deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 1 {
		t.Fatalf("want 1 email, got %+v", m.sent)
	}
	if !strings.Contains(m.sent[0].text, "srv-unknown") {
		t.Fatalf("want fallback to the raw server id in the body, got %q", m.sent[0].text)
	}
}

// De-dup guard: a linked account's eligible row is never marked delivered by
// this worker (the discordbot process owns that), so without a per-process
// guard it would be re-emailed on every single tick for as long as
// discordbot hasn't caught up — a resend storm, not a one-off duplicate,
// during any discordbot outage. Simulate two consecutive
// deliverEmailNotifications passes over the same still-pending row sharing
// one `seen` set (mirroring runEmailNotifier's ticker loop) and assert the
// email is sent exactly once across both passes.
func TestDeliverEmailNotificationsLinkedRowDedupedAcrossTicks(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{
		{ID: 9, AccountID: "acc-9", Kind: "low_balance", Email: "h@example.com", DiscordUserID: "duser-dedup"},
	}
	seen := map[int64]struct{}{}

	toMark1 := deliverEmailNotifications(context.Background(), rows, testDeps(m), seen)
	if len(toMark1) != 0 {
		t.Fatalf("linked row must never be marked by this worker, got %v", toMark1)
	}
	// Second tick: discordbot hasn't marked it delivered yet, so the row is
	// still in the pending batch — exactly the resend-storm scenario.
	toMark2 := deliverEmailNotifications(context.Background(), rows, testDeps(m), seen)
	if len(toMark2) != 0 {
		t.Fatalf("linked row must never be marked by this worker, got %v", toMark2)
	}

	if len(m.sent) != 1 {
		t.Fatalf("want exactly 1 email across two passes sharing the same seen set, got %d: %+v", len(m.sent), m.sent)
	}
	if m.sent[0].to != "h@example.com" {
		t.Fatalf("want the single email addressed to h@example.com, got %+v", m.sent[0])
	}
	if _, ok := seen[9]; !ok {
		t.Fatalf("want row 9 recorded in seen after the send, got %v", seen)
	}
}

// autotopup_link is opt-in (user explicitly asked for the one-click email),
// so it must send regardless of the linked/unlinked split used by the other
// kinds, and its content is built entirely from the outbox row's own Payload
// (no wallet-balance lookup dep — this fixture makes that dep panic on use).
func TestDeliverAutoTopUpLinkEmail(t *testing.T) {
	m := &fakeMailer{} // взять fake из этого же файла
	rows := []store.PendingDelivery{{
		ID: 1, AccountID: "acc1", Kind: "autotopup_link", Email: "u@example.com",
		Payload: map[string]string{"amountMicros": "5000000", "balanceMicros": "850000",
			"amountUsd": "5.00", "balanceUsd": "0.85"},
	}}
	d := notifyDeps{mailer: m, walletURL: "https://truetick.gg/dashboard/wallet",
		balance:    func(context.Context, string) (int64, error) { t.Fatal("balance dep must not be used"); return 0, nil },
		serverName: func(context.Context, string) (string, bool) { return "", false }}
	ids := deliverEmailNotifications(context.Background(), rows, d, nil)
	if len(m.sent) != 1 {
		t.Fatalf("sent = %d, want 1", len(m.sent))
	}
	if !strings.Contains(m.sent[0].text, "?topup=5") || !strings.Contains(m.sent[0].text, "$0.85") {
		t.Fatalf("email body:\n%s", m.sent[0].text)
	}
	if len(ids) != 1 {
		t.Fatalf("toMark = %v", ids)
	}
}

// A row with an unparsable/missing payload must not crash the notifier and
// must not send garbage — but per the outbox's best-effort stance, the row is
// still marked delivered (matching the unlinked-row rule of the other kinds)
// rather than pending forever.
func TestDeliverAutoTopUpLinkBadPayloadSkips(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{ID: 2, AccountID: "acc1", Kind: "autotopup_link",
		Email: "u@example.com", Payload: map[string]string{}}}
	d := notifyDeps{mailer: m, walletURL: "https://truetick.gg/dashboard/wallet"}
	ids := deliverEmailNotifications(context.Background(), rows, d, nil)
	if len(m.sent) != 0 {
		t.Fatal("sent email with unparsable payload")
	}
	if len(ids) != 1 { // строка всё равно маркируется delivered (best-effort outbox)
		t.Fatalf("toMark = %v", ids)
	}
}

// free_hours_exhausted is a money/access-critical event (a free-plan server
// went to sleep for the month), so it must be email-eligible like
// low_balance/server_stopped_no_balance, and its content is built from the
// row's own Payload (hostname resolved once by the meter hook, mirroring
// low_balance's SetNotify) with grantHours parsed from the payload.
func TestDeliverFreeHoursExhaustedEmail(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{
		ID: 10, AccountID: "acc1", ServerID: "srv-1", Kind: "free_hours_exhausted", Email: "u@example.com",
		Payload: map[string]string{"hostname": "survival-1", "grantHours": "20"},
	}}
	ids := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 1 {
		t.Fatalf("sent = %d, want 1: %+v", len(m.sent), m.sent)
	}
	if !strings.Contains(m.sent[0].text, "survival-1") || !strings.Contains(m.sent[0].text, "20") {
		t.Fatalf("email body missing server name / grant hours:\n%s", m.sent[0].text)
	}
	// The CTA must be the server's own settings (plan switch), never the
	// wallet — topping up cannot resume a free-plan server.
	if !strings.Contains(m.sent[0].text, "/dashboard/servers/srv-1#plan-switch") {
		t.Fatalf("email body missing the server-settings deep link:\n%s", m.sent[0].text)
	}
	if strings.Contains(m.sent[0].text, "/dashboard/wallet") || strings.Contains(m.sent[0].text, "as metered") {
		t.Fatalf("email body must not point at the wallet or promise 'as metered':\n%s", m.sent[0].text)
	}
	// Honesty: never claim autonomous wake; join-qualification is mandatory.
	if strings.Contains(m.sent[0].text, "wakes automatically") {
		t.Fatalf("email body must not claim 'wakes automatically' (must name join):\n%s", m.sent[0].text)
	}
	if len(ids) != 1 || ids[0] != 10 {
		t.Fatalf("toMark = %v", ids)
	}
}

// A missing/malformed grantHours must not crash the notifier and must not
// send a garbled number — the row is still marked delivered (best-effort
// outbox, matching the other kinds' bad-payload behavior).
func TestDeliverFreeHoursExhaustedBadPayloadSkips(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{
		ID: 11, AccountID: "acc1", ServerID: "srv-1", Kind: "free_hours_exhausted", Email: "u@example.com",
		Payload: map[string]string{"hostname": "survival-1"}, // grantHours missing
	}}
	ids := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 0 {
		t.Fatal("sent email with unparsable grantHours payload")
	}
	if len(ids) != 1 || ids[0] != 11 {
		t.Fatalf("toMark = %v", ids)
	}
}

// If the meter hook's own hostname resolution missed (empty payload
// hostname — e.g. a cache race), the email falls back to the notifyDeps
// serverName lookup (same source server_stopped_no_balance uses), and
// finally to the raw server id — never a blank name.
func TestDeliverFreeHoursExhaustedFallsBackToServerNameLookup(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{
		ID: 12, AccountID: "acc1", ServerID: "srv-1", Kind: "free_hours_exhausted", Email: "u@example.com",
		Payload: map[string]string{"hostname": "", "grantHours": "20"},
	}}
	deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 1 {
		t.Fatalf("sent = %d, want 1: %+v", len(m.sent), m.sent)
	}
	// testDeps' serverName fake resolves any id other than "srv-unknown" to
	// "survival-1" (see testDeps above).
	if !strings.Contains(m.sent[0].text, "survival-1") {
		t.Fatalf("want fallback server name lookup, got:\n%s", m.sent[0].text)
	}
}

// spend_cap_reached is a money/access-critical event (an account's metered
// servers went to sleep for reaching its monthly spend cap), so it must be
// email-eligible like low_balance/free_hours_exhausted. Its content is built
// from the row's own Payload: capMicros (the raw µ$ ceiling, parsed like
// autotopup_link's amountMicros/balanceMicros so the email function renders
// the exact figure itself rather than trusting a pre-formatted string). No
// server-name resolution happens for this kind (unlike free_hours_exhausted)
// — the cap is account-scoped and a single meter tick can hibernate several
// of the account's metered servers at once, so the copy stays account-level
// plural and never names one server.
func TestDeliverSpendCapReachedEmail(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{
		ID: 13, AccountID: "acc1", ServerID: "srv-1", Kind: "spend_cap_reached", Email: "u@example.com",
		Payload: map[string]string{"capMicros": "5000000", "capUsd": "5.00"},
	}}
	ids := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 1 {
		t.Fatalf("sent = %d, want 1: %+v", len(m.sent), m.sent)
	}
	if !strings.Contains(m.sent[0].text, "metered servers") || !strings.Contains(m.sent[0].text, "$5.00") {
		t.Fatalf("email body missing account-level plural copy / cap amount:\n%s", m.sent[0].text)
	}
	// Honesty: the 1st only resets the MonthSpend counter, it does not
	// autonomously wake anything — a join is still required either way.
	if !strings.Contains(m.sent[0].text, "the next join wakes them") {
		t.Fatalf("email body missing join-qualified wake fact:\n%s", m.sent[0].text)
	}
	// The CTA must be the wallet page — the spend cap is account-scoped and
	// configured there (store.SpendCap keys on accountID, not serverID),
	// never the server-settings deep link free_hours_exhausted uses.
	if !strings.Contains(m.sent[0].text, "/dashboard/wallet") {
		t.Fatalf("email body missing the wallet deep link:\n%s", m.sent[0].text)
	}
	if strings.Contains(strings.ToLower(m.sent[0].text), "top up") {
		t.Fatalf("email body must not carry a 'top up' CTA (a top-up cannot lift the cap):\n%s", m.sent[0].text)
	}
	if len(ids) != 1 || ids[0] != 13 {
		t.Fatalf("toMark = %v", ids)
	}
}

// A missing/malformed capMicros must not crash the notifier and must not
// send a garbled number — the row is still marked delivered (best-effort
// outbox, matching the other kinds' bad-payload behavior).
func TestDeliverSpendCapReachedBadPayloadSkips(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{
		ID: 14, AccountID: "acc1", ServerID: "srv-1", Kind: "spend_cap_reached", Email: "u@example.com",
		Payload: map[string]string{}, // capMicros missing
	}}
	ids := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 0 {
		t.Fatal("sent email with unparsable capMicros payload")
	}
	if len(ids) != 1 || ids[0] != 14 {
		t.Fatalf("toMark = %v", ids)
	}
}

// TestDeliverContributionDecisionEmail verifies the dispatcher builds and
// sends an email when the row kind is "contribution_decision" with valid
// payload (approved=true, rewardMicros present, or approved=false, reason
// present). The row is marked delivered after send.
func TestDeliverContributionDecisionEmail(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{
		ID: 20, AccountID: "acc1", Kind: "contribution_decision", Email: "u@example.com",
		Payload: map[string]string{"approved": "true", "kind": "video", "rewardMicros": "30000000"},
	}}
	d := notifyDeps{mailer: m, walletURL: "https://truetick.gg/dashboard/wallet",
		earnURL: "https://truetick.gg/dashboard/earn"}
	ids := deliverEmailNotifications(context.Background(), rows, d, nil)
	if len(m.sent) != 1 {
		t.Fatalf("sent = %d, want 1: %+v", len(m.sent), m.sent)
	}
	if !strings.Contains(m.sent[0].text, "$30.00") || !strings.Contains(m.sent[0].text, "video") {
		t.Fatalf("email body missing amount or kind:\n%s", m.sent[0].text)
	}
	// The CTA must be earnURL (/dashboard/earn) for the resubmission context,
	// not walletURL.
	if !strings.Contains(m.sent[0].text, "/dashboard/earn") {
		t.Fatalf("email body missing earnURL:\n%s", m.sent[0].text)
	}
	if strings.Contains(m.sent[0].text, "walletURL") {
		t.Fatalf("email body must not contain 'walletURL' as literal text:\n%s", m.sent[0].text)
	}
	if len(ids) != 1 || ids[0] != 20 {
		t.Fatalf("toMark = %v", ids)
	}
}

// TestDeliverContributionDecisionBadPayloadSkips verifies a malformed
// rewardMicros (missing or unparsable) does not crash the notifier and does
// not send an email — the row is still marked delivered (best-effort outbox).
func TestDeliverContributionDecisionBadPayloadSkips(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{
		ID: 21, AccountID: "acc1", Kind: "contribution_decision", Email: "u@example.com",
		Payload: map[string]string{"approved": "true", "kind": "post"}, // rewardMicros missing
	}}
	d := notifyDeps{mailer: m, walletURL: "https://truetick.gg/dashboard/wallet",
		earnURL: "https://truetick.gg/dashboard/earn"}
	ids := deliverEmailNotifications(context.Background(), rows, d, nil)
	if len(m.sent) != 0 {
		t.Fatal("sent email with unparsable rewardMicros payload")
	}
	if len(ids) != 1 || ids[0] != 21 {
		t.Fatalf("toMark = %v", ids)
	}
}

// spend_cap_warning is email-eligible — the owner set the cap, and this is
// what keeps it from putting servers to sleep by surprise — and its content
// comes from the row's own payload: the spend and cap the meter read.
func TestDeliverSpendCapWarningEmail(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{
		ID: 30, AccountID: "acc1", ServerID: "srv-1", Kind: "spend_cap_warning", Email: "u@example.com",
		Payload: map[string]string{"spentMicros": "8300000", "spentUsd": "8.30", "capMicros": "10000000", "capUsd": "10.00"},
	}}
	ids := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 1 || m.sent[0].to != "u@example.com" {
		t.Fatalf("sent = %+v, want one email to u@example.com", m.sent)
	}
	for _, want := range []string{"$8.30", "$10.00", "/dashboard/wallet"} {
		if !strings.Contains(m.sent[0].text, want) {
			t.Errorf("email body missing %q:\n%s", want, m.sent[0].text)
		}
	}
	if len(ids) != 1 || ids[0] != 30 {
		t.Fatalf("toMark = %v, want [30]", ids)
	}
}

// A payload without a readable spend or cap sends nothing (no invented
// figure) but still leaves the unlinked row marked delivered.
func TestDeliverSpendCapWarningBadPayloadSkips(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{{
		ID: 31, AccountID: "acc1", ServerID: "srv-1", Kind: "spend_cap_warning", Email: "u@example.com",
		Payload: map[string]string{"spentMicros": "8300000"}, // capMicros missing
	}}
	ids := deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 0 {
		t.Fatalf("sent = %+v, want none for a payload without the cap", m.sent)
	}
	if len(ids) != 1 || ids[0] != 31 {
		t.Fatalf("toMark = %v, want [31]", ids)
	}
}

// A low_balance row carries the balance and the runway the billers computed
// together; the email uses that pair instead of re-reading the wallet, whose
// balance a moment later would no longer match the estimate.
func TestDeliverLowBalanceEmailUsesTheBillersFigures(t *testing.T) {
	m := &fakeMailer{}
	d := testDeps(m)
	d.balance = func(context.Context, string) (int64, error) {
		t.Fatal("the payload carries the balance; no wallet read expected")
		return 0, nil
	}
	rows := []store.PendingDelivery{{
		ID: 40, AccountID: "acc1", ServerID: "srv-1", Kind: "low_balance", Email: "u@example.com",
		Payload: map[string]string{"hostname": "survival-1", "balanceUsd": "1.00", "balanceMicros": "1000000", "runwayMinutes": "240"},
	}}
	deliverEmailNotifications(context.Background(), rows, d, nil)
	if len(m.sent) != 1 {
		t.Fatalf("sent = %+v, want 1", m.sent)
	}
	if !strings.Contains(m.sent[0].text, "$1.00") || !strings.Contains(m.sent[0].text, "in about 4 hours") {
		t.Fatalf("email body missing the billers' balance / runway:\n%s", m.sent[0].text)
	}
}

// The $0 stop email names the server as resolved when it stopped (the row's
// payload) and offers a player join only when wake-on-join was on. The ids
// here are unknown to the lookup, so a name can only come from the payload.
func TestDeliverServerStoppedEmailFromThePayload(t *testing.T) {
	m := &fakeMailer{}
	rows := []store.PendingDelivery{
		{ID: 41, AccountID: "acc1", ServerID: "srv-unknown", Kind: "server_stopped_no_balance", Email: "u@example.com",
			Payload: map[string]string{"hostname": "survival-1", "wakeOnJoin": "true"}},
		{ID: 42, AccountID: "acc1", ServerID: "srv-unknown", Kind: "server_stopped_no_balance", Email: "u@example.com",
			Payload: map[string]string{"hostname": "manual-only", "wakeOnJoin": "false"}},
	}
	deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	if len(m.sent) != 2 {
		t.Fatalf("sent = %+v, want 2", m.sent)
	}
	if body := m.sent[0].text; !strings.Contains(body, "survival-1") || !strings.Contains(body, "a player join") {
		t.Errorf("wake-on-join on: want the payload's name and the join path:\n%s", body)
	}
	if body := m.sent[1].text; !strings.Contains(body, "manual-only") || strings.Contains(body, "join") {
		t.Errorf("wake-on-join off: want the payload's name and the panel only:\n%s", body)
	}
}
