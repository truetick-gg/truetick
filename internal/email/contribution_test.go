package email

import (
	"strings"
	"testing"
)

func TestContributionApprovedContentStatesTheAmount(t *testing.T) {
	subj, text, html := ContributionDecisionContent(true, "video", 30_000_000, "", "https://truetick.gg/dashboard/earn")
	if subj == "" {
		t.Fatal("empty subject")
	}
	for _, body := range []string{text, html} {
		if !strings.Contains(body, "$30.00") {
			t.Fatalf("body does not state the credited amount: %q", body)
		}
	}
}

func TestContributionRejectedContentCarriesTheReasonAndNoAmount(t *testing.T) {
	_, text, html := ContributionDecisionContent(false, "post", 0, "no disclosure in the content", "https://truetick.gg/dashboard/earn")
	for _, body := range []string{text, html} {
		if !strings.Contains(body, "no disclosure in the content") {
			t.Fatalf("reason missing: %q", body)
		}
		if strings.Contains(body, "$") {
			t.Fatalf("rejection must not mention money: %q", body)
		}
	}
}
