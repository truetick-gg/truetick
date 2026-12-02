package email

import (
	"fmt"
	"html"
	"time"
)

// TermsChangeContent builds the subject + plain-text + branded HTML bodies of
// the notice Terms §8 requires before a material change: announced on the
// Terms page and by email at least 14 days before it takes effect. This one
// is the removal of paid servers that haven't run for 60 days (founder,
// 2026-10-30; internal/api/idlereaper.go): a warning email at least 7 days
// before, a final backup kept, the wallet untouched — the same words as
// web/components/marketing/TermsChangeNotice.tsx. effective is the day the
// change takes effect; termsURL and privacyURL are the public pages where the
// new wording is announced. It goes to the owners of servers only
// (announce-terms): nobody else has a server it could remove.
func TermsChangeContent(effective time.Time, termsURL, privacyURL string) (subject, textBody, htmlBody string) {
	day := effective.UTC().Format("January 2, 2006")
	subject = "Changes to TrueTick's Terms and Privacy Policy on " + day
	textBody = fmt.Sprintf("On %s we're changing what happens to servers nobody uses. This is the only change to our Terms of Service and Privacy Policy.\r\n\r\n"+
		"From then on, a paid server that hasn't run for 60 days may be deleted. We email its owner at least 7 days before, and keep a final backup of its files, which we can restore on request. The account's wallet balance isn't affected. The 60 days count from when the server last ran. Until then, a stopped paid server is kept however long it stays stopped.\r\n\r\n"+
		"The new wording:\r\nTerms of Service (section 5): %s\r\nPrivacy Policy: %s\r\n\r\n"+
		"If you keep using TrueTick from %s on, the new terms apply. Questions: support@truetick.gg\r\n",
		day, termsURL, privacyURL, day)
	safeDay := html.EscapeString(day)
	safeTerms := html.EscapeString(termsURL)
	safePrivacy := html.EscapeString(privacyURL)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Changes to our Terms and Privacy Policy on %[11]s.
    </td></tr>
    <tr><td style="padding:0 32px 14px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      On %[11]s we&#8217;re changing what happens to servers nobody uses. This is the only change to our Terms of Service and Privacy Policy.
    </td></tr>
    <tr><td style="padding:0 32px 14px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      From then on, a paid server that hasn&#8217;t run for 60 days may be deleted. We email its owner at least 7 days before, and keep a final backup of its files, which we can restore on request. The account&#8217;s wallet balance isn&#8217;t affected. The 60 days count from when the server last ran. Until then, a stopped paid server is kept however long it stays stopped.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      If you keep using TrueTick from %[11]s on, the new terms apply. Questions: <a href="mailto:support@truetick.gg" style="color:%[6]s;">support@truetick.gg</a>
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Read the new Terms &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Terms of Service (section 5): <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a><br>
      Privacy Policy: <a href="%[12]s" style="color:%[6]s;word-break:break-all;">%[12]s</a>
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeTerms, textMute, safeDay, safePrivacy)
	return subject, textBody, htmlBody
}
