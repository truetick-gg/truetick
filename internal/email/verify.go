package email

import "fmt"

// Brand palette — mirrors web/app/globals.css (design-system.md). Email clients
// need inline styles, so the tokens are duplicated here as constants.
const (
	bg       = "#0b110d" // --bg
	bg2      = "#0e1611" // --bg-2
	line     = "#25382c" // --line
	text     = "#eaf3ec" // --text
	textDim  = "#9fb2a6" // --text-dim
	textMute = "#7e948a" // --text-mute
	grass    = "#6cc24a" // --grass
	onGrass  = "#08130b" // --on-grass
)

const mono = "ui-monospace,Menlo,Consolas,'Courier New',monospace"

// VerifyEmailContent builds the subject + plain-text + branded HTML bodies for
// the signup verification email. link is fully server-built (publicBaseUrl +
// hex token) — no user-controlled content lands in the HTML.
func VerifyEmailContent(link string) (subject, textBody, htmlBody string) {
	subject = "Verify your TrueTick email"
	textBody = "One click and your servers can start.\r\n\r\n" +
		"Verify your TrueTick email:\r\n" + link + "\r\n\r\n" +
		"The link lasts 24 hours. Didn't sign up at truetick.gg? Ignore this email and nothing happens.\r\n"
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      One click and your servers can start.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      Confirm this address is yours. It&#8217;s how we know who owns the worlds we host.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Verify email &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
    <tr><td style="padding:12px 32px 26px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      The link lasts 24 hours. Didn&#8217;t sign up at truetick.gg? Ignore this email and nothing happens.
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, link, textMute)
	return subject, textBody, htmlBody
}
