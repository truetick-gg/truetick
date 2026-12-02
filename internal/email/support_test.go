package email

import (
	"strings"
	"testing"
)

func TestSupportRequestContent(t *testing.T) {
	subject, text := SupportRequestContent("user@example.com", "acc-1", "/pricing", "How do modpacks work?")
	if !strings.Contains(subject, "user@example.com") {
		t.Fatalf("subject %q lacks sender address", subject)
	}
	for _, want := range []string{"user@example.com", "acc-1", "/pricing", "How do modpacks work?"} {
		if !strings.Contains(text, want) {
			t.Fatalf("body %q lacks %q", text, want)
		}
	}
}

func TestSupportRequestContentAnonymous(t *testing.T) {
	_, text := SupportRequestContent("user@example.com", "", "", "hi")
	if !strings.Contains(text, "(anonymous)") {
		t.Fatalf("body %q lacks anonymous marker", text)
	}
}

func TestSupportReplyContent(t *testing.T) {
	subject, text := SupportReplyContent("ambervale", "Lower view-distance to 10.", "https://truetick.gg/dashboard/servers/ambervale")
	if !strings.Contains(subject, "ambervale") {
		t.Fatalf("subject %q lacks server", subject)
	}
	for _, want := range []string{"Lower view-distance to 10.", "https://truetick.gg/dashboard/servers/ambervale", "Reply to this email"} {
		if !strings.Contains(text, want) {
			t.Fatalf("body %q lacks %q", text, want)
		}
	}
	if _, text := SupportReplyContent("ambervale", "x", ""); strings.Contains(text, "server's page") {
		t.Fatalf("empty URL still promises a link: %q", text)
	}
}
