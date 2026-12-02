package email

import (
	"fmt"
	"html"
)

// domainFailedReason renders a domainverify taxonomy code into words a
// customer can act on, without inventing anything Verify() did not actually
// establish (hard rule 5): the verifier proves DNS resolution ok/not-ok and
// one of a small set of codes, nothing about WHY a customer's zone changed.
// resolve_timeout never reaches this function — ReconcileDomains
// (internal/api/domainscheck.go) never demotes on it, so it never triggers
// this email.
//
// The definite phrasing ("it now points somewhere else") is reserved for
// the ONE code that actually establishes it: not_pointing_at_us, where
// Verify() got a real, positive DNS answer that just isn't ours. nxdomain
// gets its own, equally definite phrasing (the name doesn't resolve at
// all — also something Verify() actually observed). The default case is
// for any OTHER/future/unclassified code reaching here — review finding:
// an earlier draft used the "points somewhere else" phrasing for this case
// too, which asserted a fact for codes that establish no such thing. Stay
// non-committal instead.
func domainFailedReason(code string) string {
	switch code {
	case "nxdomain":
		return "it no longer resolves at all"
	case "not_pointing_at_us":
		return "it now points somewhere else"
	default:
		return "we could not confirm it points at your server"
	}
}

// DomainFailedContent builds the subject + plain-text + branded HTML bodies
// for the custom-domain demotion email (spec
// 2026-09-08-custom-domains-design.md): sent once, at the moment
// ReconcileDomains actually demotes a verified domain to failed after
// domainFailuresBeforeDemote consecutive checks that were NOT
// resolve_timeout — never once per failed check, and never for a resolver
// timeout, which is our failure to see, not the customer's failure to point.
//
// domain is the customer's own name (e.g. "mc.oaksmp.example"), HTML-escaped
// below like any other value that originated as customer input (it passed
// through domainverify.Normalize before being stored, but this file does not
// get to assume that on its own). code is the last domainverify taxonomy
// code observed. fallbackHost is the server's own still-working
// "<id>.truetick.gg" address — both the honest "your server is still up"
// fact and the literal value the customer re-points the domain's DNS at.
// dashboardURL is the server's dashboard page, where the full, currently
// accurate CNAME/A-record instructions live (ListServerDomains' Setup) — this
// email deliberately does not restate them inline, so there is exactly one
// place a re-point instruction can go stale.
//
// The copy does NOT tell the customer to "re-add" the domain (review
// finding): the row is demoted to 'failed', not deleted — domain is the
// table's PRIMARY KEY, so AddServerDomain on the SAME domain answers
// AlreadyExists ("that domain is already claimed"), not success. There is
// also no separate recheck RPC to send them to. What's actually true, and
// what the copy says instead: ReconcileDomains's own recovery path
// (domainscheck.go) promotes a 'failed' domain straight back to 'verified'
// automatically, on a LATER pass, the moment it resolves again — no action
// beyond fixing the DNS record is required. Removing the domain and adding
// it back IS a real, available way to force an immediate look (it seeds a
// fresh 'pending' row, which AddServerDomain kicks a detached check for
// right away), so that's offered as the "want it sooner" option, not as a
// requirement.
//
// Deliberately silent on how long DNS propagation OR our own re-check takes:
// we do not control the customer's zone TTL, and a number here — for
// either — would be a promise we cannot keep (hard rule 5).
func DomainFailedContent(domain, code, fallbackHost, dashboardURL string) (subject, textBody, htmlBody string) {
	reason := domainFailedReason(code)
	subject = fmt.Sprintf("%s stopped pointing at your TrueTick server", domain)
	textBody = fmt.Sprintf(
		"We checked %s and %s, so we've stopped advertising it as an address for your server.\r\n\r\n"+
			"Your server is unaffected and still reachable at %s.\r\n\r\n"+
			"Point %s's DNS back at %s and it starts working again on its own. We keep re-checking it. If you'd rather it were checked right away, remove it and add it back from your dashboard:\r\n%s\r\n",
		domain, reason, fallbackHost, domain, fallbackHost, dashboardURL)
	safeDomain := html.EscapeString(domain)
	safeReason := html.EscapeString(reason)
	safeFallback := html.EscapeString(fallbackHost)
	safeLink := html.EscapeString(dashboardURL)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      %[11]s stopped pointing at your server.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      We checked <b style="color:%[4]s;">%[11]s</b> and %[12]s, so we&#8217;ve stopped advertising it as an address for your server. Your server is unaffected and still reachable at <b style="color:%[4]s;">%[13]s</b>.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      Point %[11]s's DNS back at <b style="color:%[4]s;">%[13]s</b> and it starts working again on its own. We keep re-checking it. If you&#8217;d rather it were checked right away, remove it and add it back from your dashboard.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Open dashboard &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, safeDomain, safeReason, safeFallback)
	return subject, textBody, htmlBody
}
