package discordbot

import (
	"strings"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
)

// The Terms §8 notice (announce-terms) as a DM: the day, the change and both
// pages — not the generic
// "There's an update on your account." an unknown kind gets.
func TestRenderNotificationV2TermsChange(t *testing.T) {
	flat := flattenText(renderNotificationV2(&pb.Notification{Kind: "terms_change", Payload: map[string]string{"effective": "2026-10-11"}}))
	for _, want := range []string{"on October 11, 2026", "hasn't run for 60 days", "at least 7 days before", "final backup", "https://truetick.gg/terms", "https://truetick.gg/privacy"} {
		if !strings.Contains(flat, want) {
			t.Errorf("DM lacks %q: %q", want, flat)
		}
	}
	if strings.Contains(flat, "There's an update") {
		t.Error("terms_change fell through to the generic update")
	}
	// A day that can't be read is named "soon", not guessed.
	if soon := flattenText(renderNotificationV2(&pb.Notification{Kind: "terms_change", Payload: map[string]string{"effective": "?"}})); !strings.Contains(soon, "Policy soon") {
		t.Errorf("unreadable day: %q", soon)
	}
}
