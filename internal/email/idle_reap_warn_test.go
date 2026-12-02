package email

import (
	"strings"
	"testing"
	"time"
)

// The paid idle warning: the server, the real idle days and deadline, what is
// kept and what isn't touched, that starting needs a balance and that support
// keeps a server that can't start for our reasons — in both bodies; the name
// escaped in the HTML.
func TestIdleReapWarnContent(t *testing.T) {
	deadline := time.Date(2026, 11, 23, 4, 30, 0, 0, time.UTC)
	subject, text, html := IdleReapWarnContent("a<b", 54, deadline, "https://truetick.gg/dashboard/servers/s1")
	if subject != "Your server will be removed for inactivity" {
		t.Fatalf("subject %q", subject)
	}
	for _, body := range []string{text, html} {
		for _, want := range []string{"54 days", "Nov 23, 2026 04:30 UTC", "60 days", "final backup", "contact support", "positive wallet balance", "reason on our side", "https://truetick.gg/dashboard/servers/s1"} {
			if !strings.Contains(body, want) {
				t.Errorf("body lacks %q", want)
			}
		}
	}
	if !strings.Contains(text, "'a<b'") || !strings.Contains(html, "a&lt;b") {
		t.Error("server name missing, or unescaped in the HTML")
	}
	if strings.Contains(html, "%!") || strings.Contains(text, "%!") {
		t.Error("a format verb went unfilled")
	}
}
