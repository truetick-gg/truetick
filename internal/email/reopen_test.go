package email

import (
	"strings"
	"testing"
)

// The reopen notice says what changed, both ways, in both bodies: paid stays,
// doors open, free plan and unpaid credit gone (paid credit untouched),
// EMERALD for new accounts through December 7, and the December exit.
func TestReopenContent(t *testing.T) {
	subject, text, html := ReopenContent()
	if subject != "Change of plans: TrueTick is staying open" {
		t.Fatalf("subject %q", subject)
	}
	for _, body := range []string{text, html} {
		for _, want := range []string{
			"November 7, 2026", "December 7, 2026", "The Daily Emerald",
			"servers are not being shut down", "open again", "run only on credit you paid for", "sleeps until you top up",
			"free plan has ended", "most recent backup",
			"only credit you paid for stays", "Earn and referral rewards", "Earn program has ended", "untouched",
			"EMERALD", "30% off", "New accounts",
			"early December", "support@truetick.gg",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body lacks %q", want)
			}
		}
	}
	if !strings.Contains(html, "dashed") || strings.Contains(html, "%!") || strings.Contains(text, "%!") {
		t.Error("code not boxed, or a format verb unfilled")
	}
}
