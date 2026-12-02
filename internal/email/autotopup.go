package email

import (
	"fmt"
	"html"
)

// AutoTopUpLinkContent builds the subject + plain-text + branded HTML bodies
// for the auto-topup link email (opens a prefilled checkout; payment still
// needs user confirmation — no "one click" promise). balanceMicros and amountMicros are
// the real wallet balance and configured top-up amount (µ$) at send time — no
// fabricated urgency or numbers. topupURL is server-built (panel wallet page
// with a prefilled top-up amount) and is HTML-escaped before being embedded in
// the HTML body.
//
// This email only ever fires because the user opted in (Wallet -> Auto
// top-up); the copy must say so, must say nothing is charged automatically,
// and must name the opt-out path — honesty invariant for user-facing text.
func AutoTopUpLinkContent(balanceMicros, amountMicros int64, topupURL string) (subject, textBody, htmlBody string) {
	balance := formatMicroUSD(balanceMicros)
	amount := formatMicroUSD(amountMicros)
	subject = "Top up your TrueTick balance"
	textBody = fmt.Sprintf("Your TrueTick balance is %s. You asked us to email a top-up\r\n"+
		"link when it drops below your threshold.\r\n\r\n"+
		"Top up %s:\r\n%s\r\n\r\n"+
		"Nothing is charged automatically. This link opens a prefilled checkout.\r\n"+
		"Turn this off anytime: Wallet -> Auto top-up.\r\n",
		balance, amount, topupURL)
	safeBalance := html.EscapeString(balance)
	safeAmount := html.EscapeString(amount)
	safeLink := html.EscapeString(topupURL)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Your top-up link is ready.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      Your TrueTick balance is <b style="color:%[4]s;">%[11]s</b>. You asked us to email a top-up link when it drops below your threshold.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Top up %[12]s &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
    <tr><td style="padding:12px 32px 26px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Nothing is charged automatically. This link opens a prefilled checkout.<br>
      Turn this off anytime: Wallet &#8594; Auto top-up.
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, safeBalance, safeAmount)
	return subject, textBody, htmlBody
}
