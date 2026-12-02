package email

import (
	"fmt"
	"html"
)

// ContributionDecisionContent builds the subject + text + branded HTML bodies
// for the one email a contribution review sends.
//
// Honesty rules baked in: an approval states the EXACT credited amount (from
// the µ$ that actually moved, via formatMicroUSD — never a rounded guess), and
// a rejection names the reason and mentions no money at all, because none
// moved. The copy never promises a review turnaround: we do not measure one.
func ContributionDecisionContent(approved bool, kind string, rewardMicros int64, reason, earnURL string) (subject, textBody, htmlBody string) {
	if approved {
		amount := formatMicroUSD(rewardMicros)
		subject = "Your " + kind + " was approved"
		textBody = fmt.Sprintf("Thanks! Your %s was approved and %s in hosting credit is on your balance.\r\n\r\n"+
			"Credit is spent on hosting only: it cannot be withdrawn or refunded.\r\n\r\n%s\r\n", kind, amount, earnURL)
		safeKind := html.EscapeString(kind)
		safeLink := html.EscapeString(earnURL)
		htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Your %[10]s was approved.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      Thanks! Your %[10]s was approved and <b style="color:%[4]s;">%[12]s</b> in hosting credit is on your balance.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Open dashboard &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[11]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
    <tr><td style="padding:12px 32px 26px;font-family:%[8]s;font-size:12px;color:%[11]s;line-height:1.7;">
      Credit is spent on hosting only: it cannot be withdrawn or refunded.
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
			bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, safeKind, textMute, amount)
		return subject, textBody, htmlBody
	}
	subject = "Your " + kind + " was not approved"
	textBody = fmt.Sprintf("Your %s was reviewed and not approved.\r\n\r\nReason: %s\r\n\r\n"+
		"You can fix it and submit again.\r\n\r\n%s\r\n", kind, reason, earnURL)
	safeKind := html.EscapeString(kind)
	safeReason := html.EscapeString(reason)
	safeLink := html.EscapeString(earnURL)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Your %[9]s was not approved.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      Your %[9]s was reviewed and not approved.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[10]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Resubmit &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[11]s;line-height:1.7;">
      <b>Reason:</b> %[12]s
    </td></tr>
    <tr><td style="padding:12px 32px 26px;font-family:%[8]s;font-size:12px;color:%[11]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[10]s" style="color:%[6]s;word-break:break-all;">%[10]s</a>
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeKind, safeLink, textMute, safeReason)
	return subject, textBody, htmlBody
}
