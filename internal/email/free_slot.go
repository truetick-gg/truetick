package email

import (
	"fmt"
	"html"
)

// FreeSlotOpenContent builds the subject + plain-text + branded HTML bodies
// for the free-tier waitlist "a slot just opened" notification (free-tier
// public funnel spec, Task B4).
//
// This is the deliberately simple, honest re-offer model for the pilot: there
// is NO per-user reservation window or exclusive hold on the slot — it is
// first-come, so the copy states that explicitly and never promises "reserved
// for you" or a fixed hold time. (An earlier note in the funnel spec floated
// a 24h-exclusive-reservation window; the pilot ships this simpler,
// self-terminating first-come version instead — see
// api.Service.notifyNextWaitlisted's doc for the mechanics: the control-node
// sweep just keeps offering the same open slot to the next un-notified
// account down the list until someone claims it.)
//
// regionLabel is caller-resolved (api.regionDefaultLabel, e.g. "EU"/"NA") —
// this package doesn't know about regions itself, mirroring how
// FreeHoursExhaustedContent takes a caller-resolved serverName rather than
// looking anything up on its own. It is HTML-escaped before being embedded,
// defense-in-depth like every other caller-supplied string in this package.
//
// createURL is the panel's create-server page (s.publicBaseURL +
// "/dashboard/servers/new") — the ONLY honest CTA here: claiming the slot
// just means creating a free server before someone else does, there is no
// separate "claim" action to point at.
//
// FIX 3 (free-funnel review, 2026-07): an earlier draft said "we'll try the
// next opening" if this slot is missed — false, since a notified account is
// never proactively re-emailed (api.OldestUnnotifiedWaitlist filters
// notified_at IS NULL, so a row this function's caller already notified is
// permanently skipped by future sweeps). The copy now just says the account
// stays on the list and the list moves fast, without promising a
// re-notification that doesn't happen.
func FreeSlotOpenContent(regionLabel, createURL string) (subject, textBody, htmlBody string) {
	subject = "A free slot just opened"
	textBody = fmt.Sprintf("A free-tier slot just opened in %s.\r\n\r\n"+
		"Slots are limited and first-come, so it may be taken by the time you get there. If it is, you'll stay on the waitlist. The list keeps moving, so claim quickly.\r\n\r\n"+
		"Create your server:\r\n%s\r\n",
		regionLabel, createURL)
	safeRegion := html.EscapeString(regionLabel)
	safeLink := html.EscapeString(createURL)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      A free slot just opened.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      A free-tier slot just opened in <b style="color:%[4]s;">%[11]s</b>. Slots are limited and first-come, so it may be taken by the time you get there. If it is, you&#8217;ll stay on the waitlist. The list keeps moving, so claim quickly.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Create your server &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, safeRegion)
	return subject, textBody, htmlBody
}
