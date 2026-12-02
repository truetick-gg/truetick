package email

import (
	"strconv"
	"strings"
	"testing"
)

func TestFreeHoursExhaustedContent(t *testing.T) {
	subject, text, html := FreeHoursExhaustedContent("survival-1", 20, "https://truetick.gg/dashboard/wallet")
	if subject != "Your free hours are used up for this month" {
		t.Fatalf("subject = %q, want %q", subject, "Your free hours are used up for this month")
	}
	for _, want := range []string{"survival-1", strconv.Itoa(20), "https://truetick.gg/dashboard/wallet"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q:\n%s", want, text)
		}
		if !strings.Contains(html, want) {
			t.Fatalf("html missing %q", want)
		}
	}
	// Честность: сказать факт (грант истрачен) и оба честных пути — топ-ап
	// сейчас (metered) или дождаться 1-го числа, когда сервер сам проснётся.
	if !strings.Contains(text, "1st") {
		t.Fatalf("text missing the honest 'resets on the 1st' fact:\n%s", text)
	}
	if !strings.Contains(text, "asleep") {
		t.Fatalf("text missing the honest 'server is asleep' fact:\n%s", text)
	}
	// The reaper's rule is required, not the old "Your world is safe — nothing
	// is deleted": internal/api/freereaper.go backs up and removes a free
	// server nobody starts for 30 days, after a warning email at least 3 days
	// before, so that line was false. And the auto-topup "nothing is charged
	// automatically" line must NOT appear — irrelevant here, this isn't an
	// opt-in subscription mechanism.
	if !strings.Contains(text, "Your world is kept, but a free server nobody starts for 30 days is backed up and removed, and we email you at least 3 days before that.") {
		t.Fatalf("text missing the reaper's rule:\n%s", text)
	}
	if !strings.Contains(html, "Your world is kept, but a free server nobody starts for 30 days is backed up and removed, and we email you at least 3 days before that.") {
		t.Fatalf("html missing the reaper's rule:\n%s", html)
	}
	if strings.Contains(text+html, "nothing is deleted") {
		t.Fatalf("copy must not say nothing is deleted — the reaper removes idle free servers:\ntext:\n%s\nhtml:\n%s", text, html)
	}
	if strings.Contains(text, "charged automatically") {
		t.Fatalf("text must not carry the auto-topup opt-out line (irrelevant here):\n%s", text)
	}
	// Honesty: never claim autonomous wake; join-qualification is mandatory.
	if strings.Contains(text, "wakes automatically") {
		t.Fatalf("text must not claim 'wakes automatically' (must name join):\n%s", text)
	}
	if strings.Contains(html, "wakes automatically") {
		t.Fatalf("html must not claim 'wakes automatically' (must name join):\n%s", html)
	}
	if !strings.Contains(html, "Open server settings") {
		t.Fatalf("html missing the 'Open server settings' button label:\n%s", html)
	}
	// Regression pin: topping up the wallet does NOT resume a free-plan
	// server (the grant gate ignores balance) — the copy must never claim
	// otherwise.
	if strings.Contains(text, "as metered") || strings.Contains(html, "as metered") {
		t.Fatalf("copy must not promise 'as metered' (topping up cannot convert a free server):\ntext:\n%s\nhtml:\n%s", text, html)
	}
	if strings.Contains(text, "Top up") || strings.Contains(html, "Top up") {
		t.Fatalf("copy must not carry a 'top up' CTA — the real path is switching plans:\ntext:\n%s\nhtml:\n%s", text, html)
	}
}

func TestFreeHoursExhaustedContentEscapesServerName(t *testing.T) {
	_, _, html := FreeHoursExhaustedContent(`<b>evil</b>`, 20, "https://truetick.gg/dashboard/wallet")
	if strings.Contains(html, "<b>evil</b>") {
		t.Fatalf("html must escape the server name, got:\n%s", html)
	}
	if !strings.Contains(html, "&lt;b&gt;evil&lt;/b&gt;") {
		t.Fatalf("html missing escaped server name, got:\n%s", html)
	}
}
