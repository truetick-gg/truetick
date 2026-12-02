package email

import (
	"strings"
	"testing"
	"time"
)

func TestFreeReapWarnContent(t *testing.T) {
	deadline := time.Date(2026, 8, 4, 0, 0, 0, 0, time.UTC)
	subject, text, html := FreeReapWarnContent("elmsmp", 27, deadline, "https://truetick.gg/dashboard/servers/s1")

	if subject == "" {
		t.Fatal("subject is empty")
	}
	for _, want := range []string{"elmsmp", "27", "Aug 4, 2026", "https://truetick.gg/dashboard/servers/s1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q:\n%s", want, text)
		}
		if !strings.Contains(html, want) {
			t.Fatalf("html missing %q", want)
		}
	}
	// Honesty (rule 5 / FIX 2, free-funnel review): the copy must say the
	// world data is retained in OFFSITE backups and point to support for
	// recovery — NOT claim the user can self-serve "start over from it".
	// Deleting the server row CASCADEs the backups DB row
	// (migrations/0006_backups.sql: server_id REFERENCES servers(id) ON
	// DELETE CASCADE), so ListBackups/RestoreBackup can no longer reach it
	// once the server is gone — only an operator pulling from R2 can recover
	// it. The on-disk/R2 backup itself genuinely survives (unchanged from
	// Task B5); only the self-serve-restore claim was false.
	lowerText := strings.ToLower(text)
	if !strings.Contains(lowerText, "offsite backup") {
		t.Fatalf("text missing the honest offsite-backup assurance:\n%s", text)
	}
	if !strings.Contains(lowerText, "contact support") {
		t.Fatalf("text missing the honest 'contact support to recover' wording:\n%s", text)
	}
	if strings.Contains(lowerText, "start over from it") {
		t.Fatalf("text still claims self-serve restore ('start over from it'), which is untrue — RestoreBackup can't reach it once the server row is CASCADE-deleted:\n%s", text)
	}
	// Regression guard: no panic-y "deleted forever" wording. The copy should
	// be calm and factual (idle N days, wake it before <date>), never
	// alarmist language that overstates what happens.
	lower := lowerText + strings.ToLower(html)
	for _, bad := range []string{"deleted forever", "gone forever", "forever", "act now", "urgent", "warning!"} {
		if strings.Contains(lower, bad) {
			t.Fatalf("copy must not use alarmist wording (%q found):\ntext:\n%s\nhtml:\n%s", bad, text, html)
		}
	}
}

// A bare date misleads west of UTC: "before Aug 4" read as local midnight is
// hours after an Aug 4 00:00 UTC reap. The deadline is the reaper's own
// instant, named in UTC to the minute, whatever zone the caller's time is in.
func TestFreeReapWarnContentNamesTheDeadlineInUTCToTheMinute(t *testing.T) {
	deadline := time.Date(2026, 8, 4, 19, 30, 0, 0, time.FixedZone("UTC+3", 3*3600)) // 16:30 UTC
	_, text, html := FreeReapWarnContent("elmsmp", 28, deadline, "https://truetick.gg/dashboard/servers/s1")
	for name, body := range map[string]string{"text": text, "html": html} {
		if !strings.Contains(body, "Aug 4, 2026 16:30 UTC") {
			t.Fatalf("%s must name the deadline as Aug 4, 2026 16:30 UTC:\n%s", name, body)
		}
	}
}

func TestFreeReapWarnContentEscapesServerName(t *testing.T) {
	deadline := time.Date(2026, 8, 4, 0, 0, 0, 0, time.UTC)
	_, _, html := FreeReapWarnContent(`<b>evil</b>`, 27, deadline, "https://truetick.gg/dashboard/servers/s1")
	if strings.Contains(html, "<b>evil</b>") {
		t.Fatalf("server name was not HTML-escaped:\n%s", html)
	}
	if !strings.Contains(html, "&lt;b&gt;evil&lt;/b&gt;") {
		t.Fatalf("expected escaped server name in html:\n%s", html)
	}
}
