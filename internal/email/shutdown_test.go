package email

import (
	"strings"
	"testing"
	"time"
)

// The shutdown notice: both days, what to do before (Backups → download),
// that new servers/sign-ups/top-ups are closed, the world copy and the refund
// of paid credit only, by email — in both bodies, with no unfilled verbs.
func TestShutdownContent(t *testing.T) {
	closes := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	subject, text, html := ShutdownContent(closes, until, ShutdownPartner{})
	if subject != "TrueTick is shutting down on November 7, 2026" {
		t.Fatalf("subject %q", subject)
	}
	for _, body := range []string{text, html} {
		for _, want := range []string{
			"November 7, 2026",
			"December 7, 2026",
			"Backups",
			"download",
			"New servers, sign-ups and top-ups are already closed",
			"support@truetick.gg",
			"while your balance lasts",
			"most recent backup",
			"paid for and haven",
			"didn",
			"isn",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body lacks %q", want)
			}
		}
	}
	if strings.Contains(html, "%!") || strings.Contains(text, "%!") {
		t.Error("a format verb went unfilled")
	}
}

// The partner paragraph: absent without a partner; with one, its offer, link
// and help in both bodies, escaped in the HTML, and the referral disclosed
// exactly when there is one.
func TestShutdownContentPartner(t *testing.T) {
	closes := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	_, plain, _ := ShutdownContent(closes, until, ShutdownPartner{})
	if strings.Contains(plain, "Looking for a new host") {
		t.Fatal("a paragraph without a partner")
	}
	p := ShutdownPartner{Name: "Host & Co", Offer: "20% off", URL: "https://example.com/x?a=1&b=2", Help: "their Discord", Referral: true}
	_, text, html := ShutdownContent(closes, until, p)
	for _, want := range []string{"Looking for a new host?", "20% off", "their Discord", "It's your choice", "Full disclosure: we have a referral arrangement"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q", want)
		}
	}
	if !strings.Contains(text, "Host & Co") || !strings.Contains(html, "Host &amp; Co") || !strings.Contains(html, "a=1&amp;b=2") {
		t.Error("partner name or link missing, or unescaped in the HTML")
	}
	p.Referral = false
	if _, text, _ := ShutdownContent(closes, until, p); strings.Contains(text, "Full disclosure") {
		t.Error("a referral disclosed that isn't there")
	}
}

// A promo code sits on a line of its own in the text and boxed in the HTML,
// escaped, so nobody has to hunt for it in the sentence.
func TestShutdownContentPartnerCode(t *testing.T) {
	closes := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	p := ShutdownPartner{Name: "CarlHost", Offer: "30% off until the end of November", URL: "https://carlhost.com/", Help: "their website", Code: "true<tick>"}
	_, text, html := ShutdownContent(closes, until, p)
	if !strings.Contains(text, "\r\nPromo code: true<tick>\r\n") {
		t.Errorf("text lacks the code on its own line: %q", text)
	}
	if !strings.Contains(html, "dashed") || !strings.Contains(html, "true&lt;tick&gt;</span>") {
		t.Error("the code isn't boxed, or is unescaped, in the HTML")
	}
	if !strings.Contains(html, `<b style=`) || !strings.Contains(html, `href="https://carlhost.com/" style="color:`) {
		t.Error("the lead isn't bold, or the link isn't styled")
	}
}
