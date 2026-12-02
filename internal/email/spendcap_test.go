package email

import (
	"strings"
	"testing"
)

func TestSpendCapReachedContent(t *testing.T) {
	subject, text, html := SpendCapReachedContent(5_000_000, "https://truetick.gg/dashboard/wallet")
	if subject != "Your monthly spend cap was reached" {
		t.Fatalf("subject = %q, want %q", subject, "Your monthly spend cap was reached")
	}
	for _, want := range []string{"$5.00", "https://truetick.gg/dashboard/wallet"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q:\n%s", want, text)
		}
		if !strings.Contains(html, want) {
			t.Fatalf("html missing %q", want)
		}
	}
	// Honesty: account-level plural — the cap is account-scoped and a
	// single meter tick can hibernate several of the account's metered
	// servers at once (the dedup key is per-account/month, not per-server),
	// so the copy must never name a single server.
	if !strings.Contains(text, "metered servers") || !strings.Contains(html, "metered servers") {
		t.Fatalf("copy missing account-level plural phrasing:\ntext:\n%s\nhtml:\n%s", text, html)
	}
	// Honesty: name the fact (cap reached, server asleep) and both honest
	// paths — raise the cap now, or the automatic reset on the 1st.
	if !strings.Contains(text, "1st") {
		t.Fatalf("text missing the honest 'resets on the 1st' fact:\n%s", text)
	}
	if !strings.Contains(text, "asleep") {
		t.Fatalf("text missing the honest 'server is asleep' fact:\n%s", text)
	}
	if !strings.Contains(text, "Your worlds are safe") || !strings.Contains(text, "nothing is deleted") {
		t.Fatalf("text missing world-safe honesty line:\n%s", text)
	}
	// Regression pin: topping up the wallet does NOT lift a spend cap (the
	// wake-gate checks the cap, not the balance — see
	// lifecycle.ErrSpendCapReached / meter.go's onSpendCapReached branch,
	// which never touches DebitAndLog/GetWallet). The copy must never
	// suggest a top-up resumes the server.
	if strings.Contains(text, "Top up") || strings.Contains(html, "Top up") ||
		strings.Contains(strings.ToLower(text), "top up") || strings.Contains(strings.ToLower(html), "top up") {
		t.Fatalf("copy must not carry a 'top up' CTA — a top-up cannot lift the cap:\ntext:\n%s\nhtml:\n%s", text, html)
	}
	if strings.Contains(text, "as metered") || strings.Contains(html, "as metered") {
		t.Fatalf("copy must not promise 'as metered':\ntext:\n%s\nhtml:\n%s", text, html)
	}
	// Honesty: never claim autonomous wake; join-qualification is mandatory
	// on BOTH the raise-the-cap path and the automatic-reset-on-the-1st
	// path — the 1st only resets the MonthSpend counter, it does not wake
	// anything by itself.
	if strings.Contains(text, "wakes automatically") || strings.Contains(html, "wakes automatically") {
		t.Fatalf("copy must not claim 'wakes automatically' (must name join):\ntext:\n%s\nhtml:\n%s", text, html)
	}
	if !strings.Contains(text, "the next join wakes them") || !strings.Contains(html, "the next join wakes them") {
		t.Fatalf("copy missing join-qualified wake fact covering both branches:\ntext:\n%s\nhtml:\n%s", text, html)
	}
	if !strings.Contains(html, "Open wallet") {
		t.Fatalf("html missing the 'Open wallet' button label:\n%s", html)
	}
}

func TestSpendCapReachedContentRendersExactCap(t *testing.T) {
	// Honesty invariant: the displayed cap must match the underlying µ$
	// value exactly (no float-rounding surprises) — same formatMicroUSD used
	// by low_balance/autotopup.
	_, text, _ := SpendCapReachedContent(12_345_678, "https://truetick.gg/dashboard/wallet")
	if !strings.Contains(text, "$12.35") { // (12_345_678 + 5000) / 10000 = 1235 cents rounded -> $12.35 per round-half-up
		t.Fatalf("text missing exact cap rendering, got:\n%s", text)
	}
}

// The 80% warning states the real spend and cap (exact cents), says what
// happens at the cap and the two ways back, and points at the wallet where
// the cap is set. Like the reached email it never suggests a top-up: a
// top-up does not lift a spend cap.
func TestSpendCapWarningContent(t *testing.T) {
	subject, text, html := SpendCapWarningContent(8_345_678, 10_000_000, "https://truetick.gg/dashboard/wallet")
	if subject == "" {
		t.Fatal("empty subject")
	}
	for _, want := range []string{"$8.35", "$10.00", "https://truetick.gg/dashboard/wallet", "metered servers", "1st"} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
		if !strings.Contains(html, want) {
			t.Errorf("html missing %q:\n%s", want, html)
		}
	}
	if strings.Contains(strings.ToLower(text+html), "top up") {
		t.Errorf("copy must not suggest a top-up — it cannot lift the cap:\n%s", text)
	}
	if strings.Contains(text+html, "80%") {
		t.Errorf("copy must show the real spend, not the 80%% trigger as if it were the figure:\n%s", text)
	}
}
