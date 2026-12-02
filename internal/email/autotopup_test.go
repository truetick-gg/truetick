package email

import (
	"strings"
	"testing"
)

func TestAutoTopUpLinkContent(t *testing.T) {
	subject, text, html := AutoTopUpLinkContent(850_000, 5_000_000, "https://truetick.gg/dashboard/wallet?topup=5")
	if subject != "Top up your TrueTick balance" {
		t.Fatalf("subject = %q, want %q", subject, "Top up your TrueTick balance")
	}
	for _, want := range []string{"$0.85", "$5.00", "https://truetick.gg/dashboard/wallet?topup=5"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q:\n%s", want, text)
		}
		if !strings.Contains(html, want) {
			t.Fatalf("html missing %q", want)
		}
	}
	// Честность: письмо обязано объяснить, почему пришло, и что списаний нет.
	if !strings.Contains(text, "You asked") || !strings.Contains(text, "Nothing is charged automatically") {
		t.Fatalf("text missing honesty lines:\n%s", text)
	}
	// Настройка отключаемая — путь к ней назван.
	if !strings.Contains(text, "Auto top-up") {
		t.Fatalf("text missing opt-out pointer:\n%s", text)
	}
}
