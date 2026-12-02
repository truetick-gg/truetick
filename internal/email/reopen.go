package email

import (
	"fmt"
	"html"
)

// ReopenContent builds the "TrueTick is staying open" notice (founder,
// 2026-11-05): it reverses the shutdown email (ShutdownContent) two days
// after it went out. Every line is something already done or kept when it is
// sent — the operator sends it only after the shutdown gate is lifted in
// prod, the free servers are removed and all unpaid credit is zeroed:
//   - paid servers stay; sign-ups, new servers and top-ups are open again;
//   - the free plan is gone; every credit that isn't a payment (signup,
//     promo, Earn, referral, grants) was removed and Earn ended (paid credit
//     untouched); a removed free server's most recent backup is kept until
//     December 7, on request;
//   - EMERALD: 30% off for accounts created on or after November 5, through
//     December 7 (api/emerald.go);
//   - if TrueTick still can't pay for its servers in early December it closes
//     then, with the same notice and backups.
func ReopenContent() (subject, textBody, htmlBody string) {
	subject = "Change of plans: TrueTick is staying open"
	paras := []string{
		"On November 3 we told you TrueTick would close on November 7, 2026. Plans have changed: The Daily Emerald, a Minecraft news channel, is backing TrueTick, and we're giving it at least one more month.",
		"Your servers are not being shut down. Your worlds and backups stay exactly as they are; there's nothing to move. Sign-ups, new servers and top-ups are open again. Servers now run only on credit you paid for: with unpaid credit removed (below), a server whose balance reaches zero sleeps until you top up.",
		"Two things did change. The free plan has ended and free servers have been removed; we keep the most recent backup of each until December 7, 2026, so email support@truetick.gg if you want yours. And only credit you paid for stays in your wallet: signup bonuses, promo codes, Earn and referral rewards and grants have been removed, and the Earn program has ended. Credit you paid for is untouched.",
		"New accounts get 30% off everything through December 7, 2026 with the code EMERALD; enter it in your wallet after signing up.",
		"We'll be straight with you about how this goes: if by early December TrueTick still can't pay for its own servers, we'll close then, with the same notice and the same chance to take your worlds with you. If you already asked for a refund, we'll still process it.",
		"Thanks for sticking with us.",
	}
	textBody = ""
	for _, p := range paras {
		textBody += p + "\r\n\r\n"
	}
	rows := ""
	for i, p := range paras {
		color := textDim
		if i == len(paras)-1 {
			color = text
		}
		esc := html.EscapeString(p)
		if i == 3 {
			esc = html.EscapeString("New accounts get 30% off everything through December 7, 2026 with the code ") +
				fmt.Sprintf(`<span style="display:inline-block;padding:2px 10px;border:2px dashed %s;font-weight:bold;color:%s;">EMERALD</span>`, grass, text) +
				html.EscapeString("; enter it in your wallet after signing up.")
		}
		rows += fmt.Sprintf(`    <tr><td style="padding:0 32px 14px;font-family:%s;font-size:13px;color:%s;line-height:1.6;">%s</td></tr>
`, mono, color, esc)
	}
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 10px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Change of plans: TrueTick is staying open.
    </td></tr>
%[9]s    <tr><td style="padding:4px 32px 26px;">
      <a href="https://truetick.gg/dashboard" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Open the panel &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 22px;font-family:%[8]s;font-size:12px;color:%[5]s;line-height:1.7;">
      Questions: <a href="mailto:support@truetick.gg" style="color:%[6]s;">support@truetick.gg</a>
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textMute, grass, onGrass, mono, rows)
	return subject, textBody, htmlBody
}
