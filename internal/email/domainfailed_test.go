package email

import (
	"strings"
	"testing"
)

func TestDomainFailedContent(t *testing.T) {
	subject, text, html := DomainFailedContent("mc.oaksmp.example", "not_pointing_at_us", "oaksmp.truetick.gg", "https://truetick.gg/dashboard/servers/oaksmp")

	if subject == "" {
		t.Fatal("subject is empty")
	}
	for _, want := range []string{"mc.oaksmp.example", "oaksmp.truetick.gg", "https://truetick.gg/dashboard/servers/oaksmp"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q:\n%s", want, text)
		}
		if !strings.Contains(html, want) {
			t.Fatalf("html missing %q", want)
		}
	}
	// Honesty (hard rule 5): the machine code itself must never leak into
	// customer-facing copy — only the human phrase domainFailedReason maps it
	// to.
	if strings.Contains(text, "not_pointing_at_us") || strings.Contains(html, "not_pointing_at_us") {
		t.Fatalf("machine code leaked into customer-facing copy:\ntext:\n%s", text)
	}
	// Still reachable at the fallback host — the honesty claim this email
	// exists to make credible (the server itself is fine, only the customer
	// address stopped working).
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "still reachable") && !strings.Contains(lower, "unaffected") {
		t.Fatalf("text missing the honest 'server is still up' assurance:\n%s", text)
	}
	// Hard rule 5: never state or imply a DNS propagation time — we do not
	// control the customer's zone TTL, so any number here would be a promise
	// we cannot keep.
	for _, bad := range []string{"minute", "hour", "propagat", "within 24", "up to 48"} {
		if strings.Contains(lower, bad) {
			t.Fatalf("copy states/implies a DNS propagation time (%q found), which we do not control:\n%s", bad, text)
		}
	}
}

func TestDomainFailedContentNxdomainReason(t *testing.T) {
	_, text, _ := DomainFailedContent("gone.example", "nxdomain", "oaksmp.truetick.gg", "https://truetick.gg/dashboard/servers/oaksmp")
	if !strings.Contains(strings.ToLower(text), "no longer resolves") {
		t.Fatalf("nxdomain should render as \"no longer resolves\", got:\n%s", text)
	}
}

// Review finding: an unrecognised/future code must not get the same definite
// "it now points somewhere else" phrasing reserved for not_pointing_at_us —
// that would assert a fact this code never established. It must render
// something non-committal instead.
func TestDomainFailedContentDefaultCodeIsNonCommittal(t *testing.T) {
	_, text, html := DomainFailedContent("mystery.example", "some_future_code", "oaksmp.truetick.gg", "https://truetick.gg/dashboard/servers/oaksmp")
	lower := strings.ToLower(text)
	if strings.Contains(lower, "points somewhere else") {
		t.Fatalf("unrecognised code got the definite not_pointing_at_us phrasing, which asserts a fact it never established:\n%s", text)
	}
	if !strings.Contains(lower, "could not confirm") {
		t.Fatalf("unrecognised code should render non-committal wording (\"could not confirm\"), got:\n%s", text)
	}
	if strings.Contains(html, "some_future_code") {
		t.Fatalf("machine code leaked into html:\n%s", html)
	}
}

// Review finding: the row is demoted to 'failed', not deleted, and domain is
// the table's PRIMARY KEY — re-adding the SAME domain answers AlreadyExists,
// not success (domains.go's AddServerDomain). The copy must never instruct
// an action our own API refuses, and recovery is genuinely automatic
// (ReconcileDomains promotes failed -> verified on a later pass by itself),
// so the copy must say that rather than "re-add it".
func TestDomainFailedContentDoesNotClaimReAddIsRequired(t *testing.T) {
	_, text, html := DomainFailedContent("mc.oaksmp.example", "not_pointing_at_us", "oaksmp.truetick.gg", "https://truetick.gg/dashboard/servers/oaksmp")
	for _, bad := range []string{"then re-add it", "re-add it from your dashboard"} {
		if strings.Contains(text, bad) {
			t.Fatalf("copy instructs an action AddServerDomain refuses (%q found):\n%s", bad, text)
		}
		if strings.Contains(html, bad) {
			t.Fatalf("html instructs an action AddServerDomain refuses (%q found)", bad)
		}
	}
	// The genuinely true, automatic behaviour must actually be stated.
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "on its own") {
		t.Fatalf("copy must say recovery happens automatically (\"on its own\"):\n%s", text)
	}
}

func TestDomainFailedContentEscapesDomain(t *testing.T) {
	_, _, html := DomainFailedContent(`<b>evil</b>.example`, "not_pointing_at_us", "oaksmp.truetick.gg", "https://truetick.gg/dashboard/servers/oaksmp")
	if strings.Contains(html, "<b>evil</b>") {
		t.Fatalf("domain was not HTML-escaped:\n%s", html)
	}
	if !strings.Contains(html, "&lt;b&gt;evil&lt;/b&gt;") {
		t.Fatalf("expected escaped domain in html:\n%s", html)
	}
}
