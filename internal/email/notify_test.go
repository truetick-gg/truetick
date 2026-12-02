package email

import (
	"strings"
	"testing"
)

func TestNotifyTemplates(t *testing.T) {
	s1, t1, h1 := LowBalanceContent(120000, -1, "https://truetick.gg/dashboard/wallet")
	if s1 == "" || !strings.Contains(t1, "$0.12") || !strings.Contains(h1, "wallet") {
		t.Fatalf("low-balance: subj=%q text=%q", s1, t1)
	}
	s2, t2, _ := ServerStoppedContent("my-smp", "https://truetick.gg/dashboard/wallet", false)
	if s2 == "" || !strings.Contains(t2, "my-smp") {
		t.Fatalf("stopped: subj=%q text=%q", s2, t2)
	}
}

// The low-balance email gives the runway the billers estimated, with the
// condition it holds under, and never rounds it up — the owner acts on it.
func TestLowBalanceContentStatesTheRunway(t *testing.T) {
	_, text, html := LowBalanceContent(1_000_000, 240, "https://truetick.gg/dashboard/wallet")
	for _, want := range []string{"$1.00", "in about 4 hours", "keep running", "https://truetick.gg/dashboard/wallet"} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
		if !strings.Contains(html, want) {
			t.Errorf("html missing %q:\n%s", want, html)
		}
	}
	for minutes, want := range map[int]string{
		937: "in about 15 hours", 119: "in about 1 hour 55 minutes", 62: "in about 1 hour",
		47: "in about 45 minutes", 3: "in a few minutes",
	} {
		if _, text, _ := LowBalanceContent(1_000_000, minutes, "u"); !strings.Contains(text, want) {
			t.Errorf("runway %d min: text missing %q:\n%s", minutes, want, text)
		}
	}
}

// The footer explains the estimate the way the billers charge: a flat
// server's day lands on the flat biller's first hourly pass of the UTC day
// (flat.go, flatSweepEvery; runway.go runOut), which can be up to an hour
// after 00:00 — not "at the start of each UTC day" (review fix round 1,
// finding 7).
func TestLowBalanceFooterSaysWhenTheFlatDayIsCharged(t *testing.T) {
	_, text, html := LowBalanceContent(1_000_000, 240, "https://truetick.gg/dashboard/wallet")
	const want = "flat servers are charged for the whole day on the first hourly billing pass of each UTC day"
	for name, body := range map[string]string{"text": text, "html": html} {
		if !strings.Contains(body, want) {
			t.Errorf("%s footer missing %q:\n%s", name, want, body)
		}
		if strings.Contains(body, "at the start of each UTC day") {
			t.Errorf("%s footer still says the flat day is charged at the start of the UTC day:\n%s", name, body)
		}
	}
}

// Without an estimate (a row queued before the runway existed) the email
// states the balance and the $0 rule, and no invented time.
func TestLowBalanceContentWithoutAnEstimate(t *testing.T) {
	_, text, _ := LowBalanceContent(120_000, -1, "https://truetick.gg/dashboard/wallet")
	if !strings.Contains(text, "$0.12") || strings.Contains(text, "hour") || strings.Contains(text, "minute") {
		t.Fatalf("want the balance and no estimate:\n%s", text)
	}
}

// The stop email says what brings the server back: nothing restarts it by
// itself, the balance has to be above $0 (the wake gate), then a start from
// the panel — or a player joining, only when wake-on-join is on.
func TestServerStoppedContentSaysWhatBringsItBack(t *testing.T) {
	_, text, html := ServerStoppedContent("survival-1", "https://truetick.gg/dashboard/wallet", true)
	for _, want := range []string{"survival-1", "above $0", "start it from the panel", "a player join", "by itself"} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
		if !strings.Contains(html, want) {
			t.Errorf("html missing %q:\n%s", want, html)
		}
	}
	if strings.Contains(text, "Top up to restart it") {
		t.Errorf("a top-up does not restart the server:\n%s", text)
	}
	_, manual, _ := ServerStoppedContent("manual-only", "https://truetick.gg/dashboard/wallet", false)
	if !strings.Contains(manual, "start it from the panel") || strings.Contains(manual, "join") {
		t.Errorf("wake-on-join off: want the panel only:\n%s", manual)
	}
}
