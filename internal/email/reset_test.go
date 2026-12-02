package email

import (
	"strings"
	"testing"
)

func TestResetPasswordContent(t *testing.T) {
	subject, text, html := ResetPasswordContent("https://truetick.gg/reset?token=abc")
	if subject == "" || !strings.Contains(text, "abc") || !strings.Contains(html, "abc") {
		t.Fatalf("subject=%q text=%q", subject, text)
	}
	if !strings.Contains(html, "reset") && !strings.Contains(strings.ToLower(html), "reset") {
		t.Fatalf("html missing reset copy")
	}
}
