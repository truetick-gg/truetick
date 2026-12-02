package email

import (
	"strings"
	"testing"
	"time"
)

func TestDiscountExpiringContent(t *testing.T) {
	until := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	subject, text, html := DiscountExpiringContent("50", until, "https://truetick.gg/dashboard/wallet")
	if !strings.Contains(subject, "Dec 2, 2026") {
		t.Errorf("subject = %q, want the end date", subject)
	}
	for _, body := range []string{text, html} {
		if !strings.Contains(body, "50%") || !strings.Contains(body, "Dec 2, 2026") || !strings.Contains(body, "https://truetick.gg/dashboard/wallet") {
			t.Errorf("body missing percent/date/link: %q", body)
		}
		if strings.Contains(strings.ToLower(body), "save") {
			t.Errorf("no marketing verbs in a billing notice: %q", body)
		}
	}
	if !strings.Contains(html, "<!doctype html>") {
		t.Errorf("html body must be the branded template")
	}
}

func TestDiscountEndedContent(t *testing.T) {
	until := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	subject, text, html := DiscountEndedContent("50", until, "https://truetick.gg/dashboard/wallet")
	if !strings.Contains(subject, "ended") {
		t.Errorf("subject = %q", subject)
	}
	for _, body := range []string{text, html} {
		if !strings.Contains(body, "50%") || !strings.Contains(body, "Dec 2, 2026") || !strings.Contains(body, "public rate") {
			t.Errorf("body = %q", body)
		}
	}
	if !strings.Contains(html, "&lt;script&gt;") {
		// percent is admin-controlled, but escape anyway: pass a hostile value.
		_, _, h := DiscountEndedContent("<script>", until, "https://truetick.gg/dashboard/wallet")
		if !strings.Contains(h, "&lt;script&gt;") {
			t.Errorf("html must escape the percent label")
		}
	}
}
