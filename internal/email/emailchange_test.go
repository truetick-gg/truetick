package email

import (
	"strings"
	"testing"
)

func TestConfirmEmailChangeContent(t *testing.T) {
	subject, text, html := ConfirmEmailChangeContent("https://truetick.gg/verify-email-change?token=abc")
	if subject == "" || !strings.Contains(text, "abc") || !strings.Contains(html, "abc") {
		t.Fatalf("subject=%q text=%q", subject, text)
	}
	if !strings.Contains(strings.ToLower(html), "confirm") {
		t.Fatalf("html missing confirm copy")
	}
	// Honesty: the copy is about the NEW address, not signup/verification.
	if strings.Contains(strings.ToLower(text), "sign up") {
		t.Fatalf("copy should not reference signup: %q", text)
	}
}
