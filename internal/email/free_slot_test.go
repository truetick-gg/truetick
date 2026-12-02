package email

import (
	"strings"
	"testing"
)

func TestFreeSlotOpenContent(t *testing.T) {
	subject, text, html := FreeSlotOpenContent("EU", "https://truetick.gg/dashboard/servers/new")
	if subject != "A free slot just opened" {
		t.Fatalf("subject = %q, want %q", subject, "A free slot just opened")
	}
	for _, want := range []string{"EU", "https://truetick.gg/dashboard/servers/new"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q:\n%s", want, text)
		}
		if !strings.Contains(html, want) {
			t.Fatalf("html missing %q", want)
		}
	}
	// Honesty (rule 5 / free-tier funnel spec, Task B4): the re-offer model is
	// deliberately first-come, not a fake per-user reservation, so the copy
	// must set that expectation explicitly and name the honest fallback (stay
	// on the waitlist) rather than implying a guaranteed claim.
	if !strings.Contains(text, "first-come") || !strings.Contains(html, "first-come") {
		t.Fatalf("copy missing the honest first-come expectation:\ntext:\n%s\nhtml:\n%s", text, html)
	}
	if !strings.Contains(text, "waitlist") {
		t.Fatalf("text missing the honest 'stay on the waitlist' fallback:\n%s", text)
	}
	// Regression guard: an earlier draft of the funnel spec floated a fake
	// 24h-exclusive-reservation model for this notification. The pilot
	// deliberately ships the simpler, more honest first-come version instead
	// — this copy must never claim an exclusive hold.
	lower := strings.ToLower(text) + strings.ToLower(html)
	for _, bad := range []string{"reserved for you", "24h", "24 hour", "exclusive", "hold your", "holding your"} {
		if strings.Contains(lower, bad) {
			t.Fatalf("copy must not promise a fake reservation (%q found):\ntext:\n%s\nhtml:\n%s", bad, text, html)
		}
	}
	// FIX 3 (free-funnel review): a notified account is never proactively
	// re-emailed if it misses the slot (api.OldestUnnotifiedWaitlist filters
	// notified_at IS NULL — a notified row is permanently skipped), so this
	// copy must not promise "we'll try the next opening" — that's a
	// re-notification that never happens.
	if strings.Contains(lower, "we'll try the next opening") || strings.Contains(lower, "we&#8217;ll try the next opening") {
		t.Fatalf("copy promises a re-notification ('we'll try the next opening') that never happens (OldestUnnotifiedWaitlist skips already-notified rows):\ntext:\n%s\nhtml:\n%s", text, html)
	}
}

func TestFreeSlotOpenContentEscapesRegion(t *testing.T) {
	// regionLabel is caller-resolved (api.regionDefaultLabel), but defense in
	// depth: HTML-escape it the same way FreeHoursExhaustedContent escapes
	// serverName, in case a future region label carries unsafe characters.
	_, _, html := FreeSlotOpenContent(`<b>EU</b>`, "https://truetick.gg/dashboard/servers/new")
	if strings.Contains(html, "<b>EU</b>") {
		t.Fatalf("region label was not HTML-escaped:\n%s", html)
	}
	if !strings.Contains(html, "&lt;b&gt;EU&lt;/b&gt;") {
		t.Fatalf("expected escaped region label in html:\n%s", html)
	}
}
