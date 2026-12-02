package assistant

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEscalationMessageNamesTheThreadAndStaysUnderTheLimit(t *testing.T) {
	msg := EscalationMessage(Scope{AccountID: "acc", UserID: "u", ServerID: "srv"}, "thread-1",
		[]string{"run_diagnostic", "get_logs"}, strings.Repeat("x", 10_000), "https://truetick.gg/dashboard/admin/assistant/thread-1")
	if !strings.Contains(msg, "thread-1") || !strings.Contains(msg, "srv") || !strings.Contains(msg, "run_diagnostic") {
		t.Fatalf("message = %q", msg[:200])
	}
	if !strings.Contains(msg, "https://truetick.gg/dashboard/admin/assistant/thread-1") {
		t.Fatalf("message lacks the panel link: %q", msg[:300])
	}
	if strings.Contains(EscalationMessage(Scope{}, "t", nil, "n", ""), "panel") {
		t.Fatal("no panel URL configured, but the message still mentions the panel")
	}
	if utf8.RuneCountInString(msg) > 5000 {
		t.Fatalf("message is %d runes; SubmitSupportRequest caps at 5000", utf8.RuneCountInString(msg))
	}
}
