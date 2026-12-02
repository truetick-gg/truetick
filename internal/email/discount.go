package email

import (
	"fmt"
	"html"
	"time"
)

const discountDateLayout = "Jan 2, 2006"

// DiscountExpiringContent is the 14-day notice that a partner discount
// (ADR-0076) ends on `until`. percent is the human label ("50", "25.5") the
// sweep computed from bps. No rates are quoted here: the public rate the
// account returns to is whatever the panel shows, so the copy points there.
func DiscountExpiringContent(percent string, until time.Time, walletURL string) (subject, textBody, htmlBody string) {
	date := until.UTC().Format(discountDateLayout)
	subject = fmt.Sprintf("Your TrueTick partner discount ends on %s", date)
	textBody = fmt.Sprintf("Your partner discount (%s%% off every charge) ends on %s.\r\n\r\n"+
		"From then on your servers bill at the public rate shown in the panel. Nothing stops and nothing is deleted.\r\n\r\n"+
		"Renewal happens at the check-in: reply to this email or message us in Discord before %s.\r\n\r\n"+
		"Wallet:\r\n%s\r\n", percent, date, date, walletURL)
	htmlBody = discountHTML(
		fmt.Sprintf("Your partner discount ends on %s.", html.EscapeString(date)),
		fmt.Sprintf("Your partner discount (<b style=\"color:%s;\">%s%%</b> off every charge) ends on <b style=\"color:%s;\">%s</b>. From then on your servers bill at the public rate shown in the panel. Nothing stops and nothing is deleted.",
			text, html.EscapeString(percent), text, html.EscapeString(date)),
		"Renewal happens at the check-in: reply to this email or message us in Discord before then.",
		walletURL, "Open wallet &#8594;")
	return subject, textBody, htmlBody
}

// DiscountEndedContent is sent once the discount has lapsed.
func DiscountEndedContent(percent string, until time.Time, walletURL string) (subject, textBody, htmlBody string) {
	date := until.UTC().Format(discountDateLayout)
	subject = "Your TrueTick partner discount has ended"
	textBody = fmt.Sprintf("Your partner discount (%s%% off every charge) ended on %s.\r\n\r\n"+
		"Your servers now bill at the public rate shown in the panel. Nothing was stopped and nothing was deleted.\r\n\r\n"+
		"Want to renew? Reply to this email or message us in Discord.\r\n\r\n"+
		"Wallet:\r\n%s\r\n", percent, date, walletURL)
	htmlBody = discountHTML(
		"Your partner discount has ended.",
		fmt.Sprintf("Your partner discount (<b style=\"color:%s;\">%s%%</b> off every charge) ended on <b style=\"color:%s;\">%s</b>. Your servers now bill at the public rate shown in the panel. Nothing was stopped and nothing was deleted.",
			text, html.EscapeString(percent), text, html.EscapeString(date)),
		"Want to renew? Reply to this email or message us in Discord.",
		walletURL, "Open wallet &#8594;")
	return subject, textBody, htmlBody
}

// discountHTML is the LowBalanceContent skeleton with title / lead / foot /
// CTA slots. lead and foot are already-escaped HTML fragments.
func discountHTML(title, lead, foot, url, cta string) string {
	safeLink := html.EscapeString(url)
	return fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      %[11]s
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      %[12]s
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">%[14]s</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
    <tr><td style="padding:12px 32px 26px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      %[13]s
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, title, lead, foot, cta)
}
