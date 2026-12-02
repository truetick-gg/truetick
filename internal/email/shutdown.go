package email

import (
	"fmt"
	"html"
	"time"
)

// ShutdownPartner is another host the shutdown email may point people to
// (founder, 2026-11-03), with what it offers TrueTick customers. Name "" means
// no such paragraph. Referral says TrueTick gets a share of what the partner
// earns from customers it sends — the email then says so (honesty invariant:
// no recommendation without its interest disclosed).
type ShutdownPartner struct {
	Name, Offer, URL, Help string
	// Code is the promo code, shown on a line of its own (and boxed in the
	// HTML) so nobody has to hunt for it in the sentence; "" = none.
	Code     string
	Referral bool
}

// tail is what follows the offer in both bodies: help, choice, disclosure.
func (p ShutdownPartner) tail() string {
	t := fmt.Sprintf("For help moving your server to them: %s. It's your choice; nothing about your account or your files goes to them unless you move it yourself.", p.Help)
	if p.Referral {
		t += fmt.Sprintf(" Full disclosure: we have a referral arrangement with %s and get a share of what they earn from customers who move from TrueTick.", p.Name)
	}
	return t
}

// Text is the partner paragraph as plain text ("" without a partner).
func (p ShutdownPartner) Text() string {
	if p.Name == "" {
		return ""
	}
	t := fmt.Sprintf("Looking for a new host? %s offers TrueTick customers %s: %s.", p.Name, p.Offer, p.URL)
	if p.Code != "" {
		t += "\r\nPromo code: " + p.Code + "\r\n"
	} else {
		t += " "
	}
	return t + p.tail()
}

// partnerHTML is the partner paragraph for the HTML body: the lead in bold,
// the link in the email's own colour, the code boxed on a line of its own.
func (p ShutdownPartner) partnerHTML() string {
	if p.Name == "" {
		return ""
	}
	u := html.EscapeString(p.URL)
	body := fmt.Sprintf(`<b style="color:%s;">Looking for a new host?</b> %s offers TrueTick customers %s: <a href="%s" style="color:%s;">%s</a>.`,
		text, html.EscapeString(p.Name), html.EscapeString(p.Offer), u, grass, u)
	if p.Code != "" {
		body += fmt.Sprintf(`<br><span style="display:inline-block;margin:10px 0;padding:6px 14px;border:2px dashed %s;font-family:%s;font-size:16px;font-weight:bold;letter-spacing:1px;color:%s;">%s</span><br>`,
			grass, mono, text, html.EscapeString(p.Code))
	} else {
		body += " "
	}
	return fmt.Sprintf(`<tr><td style="padding:0 32px 14px;font-family:%s;font-size:13px;color:%s;line-height:1.6;">%s%s</td></tr>
    `, mono, textDim, body, html.EscapeString(p.tail()))
}

// ShutdownContent builds the subject + plain-text + branded HTML bodies of the
// notice that TrueTick is closing (founder, 2026-11-03: the project ran out of
// money for its servers). closes is the day every server is stopped and the
// panel goes offline; until is the last day a world copy can be asked for by
// email; partner is an optional other host to point to. It goes to the owners
// of servers only (announce-shutdown). Every promise in it is something that
// exists or the operator does: the panel's Backups → Download until closes;
// the most recent backup of each server, the one the nightly off-site mirror
// (deploy/backup-offsite*.sh) holds in R2, kept until `until`; a refund of
// unspent paid credit per /refunds — never of credit that didn't come from a
// payment.
func ShutdownContent(closes, until time.Time, partner ShutdownPartner) (subject, textBody, htmlBody string) {
	day := closes.UTC().Format("January 2, 2006")
	last := until.UTC().Format("January 2, 2006")
	subject = "TrueTick is shutting down on " + day
	partnerText, partnerHTML := "", partner.partnerHTML()
	if t := partner.Text(); t != "" {
		partnerText = t + "\r\n\r\n"
	}
	textBody = fmt.Sprintf("We're closing TrueTick. On %[1]s (UTC) we stop every server and take the panel offline.\r\n\r\n"+
		"Before then, download your worlds: open your server in the panel, go to Backups, take a fresh backup if the server ran since the last one, and download it.\r\n\r\n"+
		"New servers, sign-ups and top-ups are already closed. Your servers keep running until %[1]s, while your balance lasts.\r\n\r\n"+
		"After %[1]s we keep the most recent backup of each server's files until %[2]s. Email support@truetick.gg from your account address with the server name and we'll send you a download link.\r\n\r\n"+
		"Credit you paid for and haven't spent is refundable: email support@truetick.gg from your account address. Credit that didn't come from a payment (a signup bonus, a promo code or a grant) isn't refundable.\r\n\r\n"+
		"%[3]s"+
		"Thank you for playing on TrueTick.\r\n",
		day, last, partnerText)
	safeDay := html.EscapeString(day)
	safeLast := html.EscapeString(last)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      TrueTick is shutting down on %[9]s.
    </td></tr>
    <tr><td style="padding:0 32px 14px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      We&#8217;re closing TrueTick. On %[9]s (UTC) we stop every server and take the panel offline.
    </td></tr>
    <tr><td style="padding:0 32px 14px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      <b style="color:%[4]s;">Before then, download your worlds:</b> open your server in the panel, go to Backups, take a fresh backup if the server ran since the last one, and download it.
    </td></tr>
    <tr><td style="padding:0 32px 14px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      New servers, sign-ups and top-ups are already closed. Your servers keep running until %[9]s, while your balance lasts.
    </td></tr>
    <tr><td style="padding:0 32px 14px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      After %[9]s we keep the most recent backup of each server&#8217;s files until %[10]s. Email <a href="mailto:support@truetick.gg" style="color:%[6]s;">support@truetick.gg</a> from your account address with the server name and we&#8217;ll send you a download link.
    </td></tr>
    <tr><td style="padding:0 32px 14px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      Credit you paid for and haven&#8217;t spent is refundable: email <a href="mailto:support@truetick.gg" style="color:%[6]s;">support@truetick.gg</a> from your account address. Credit that didn&#8217;t come from a payment (a signup bonus, a promo code or a grant) isn&#8217;t refundable.
    </td></tr>
    %[12]s<tr><td style="padding:0 32px 26px;">
      <a href="https://truetick.gg/dashboard" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Open the panel &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 22px;font-family:%[8]s;font-size:12px;color:%[11]s;line-height:1.7;">
      Thank you for playing on TrueTick.
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeDay, safeLast, textMute, partnerHTML)
	return subject, textBody, htmlBody
}
