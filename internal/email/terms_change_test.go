package email

import (
	"strings"
	"testing"
	"time"
)

// The Terms §8 notice: the day, the change with its numbers (the reaper's,
// internal/api/idlereaper.go), the final backup, the wallet, and both links,
// in both bodies; caller strings escaped in the HTML.
func TestTermsChangeContent(t *testing.T) {
	eff := time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC)
	subject, text, html := TermsChangeContent(eff, "https://truetick.gg/terms", "https://truetick.gg/privacy?a=1&b=2")
	if subject != "Changes to TrueTick's Terms and Privacy Policy on October 11, 2026" {
		t.Fatalf("subject %q", subject)
	}
	for _, body := range []string{text, html} {
		for _, want := range []string{
			"October 11, 2026",
			"a paid server that hasn", "run for 60 days may be deleted",
			"at least 7 days before",
			"final backup of its files",
			"wallet balance isn",
			"count from when the server last ran",
			"https://truetick.gg/terms",
			"support@truetick.gg",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body lacks %q", want)
			}
		}
	}
	if !strings.Contains(text, "https://truetick.gg/privacy?a=1&b=2") || !strings.Contains(html, "https://truetick.gg/privacy?a=1&amp;b=2") {
		t.Error("the privacy link is missing, or unescaped in the HTML")
	}
	if strings.Contains(html, "%!") || strings.Contains(text, "%!") {
		t.Error("a format verb went unfilled")
	}
}
