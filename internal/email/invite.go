package email

import (
	"fmt"
	"html"
)

// InviteEmailContent renders the membership-invite email; link points at the
// panel's /invite?token= accept page. accountName is shown for context.
//
// accountName and link are HTML-escaped before being embedded in the HTML body:
// today accountName is an opaque account id, but Phase 3 will surface a
// user-controlled account display name, so escaping here is defense-in-depth
// against HTML injection / phishing in the rendered email.
// NOTE: the named return is textBody (not text) on purpose — a return named
// `text` would shadow the package-level `text` color constant, and the HTML
// template below interpolates that constant for the headline color.
func InviteEmailContent(link, accountName string) (subject, textBody, htmlBody string) {
	subject = "You've been invited to a TrueTick server account"
	textBody = fmt.Sprintf("You've been invited to help manage %q on TrueTick.\r\n\r\n"+
		"Accept the invite:\r\n%s\r\n\r\n"+
		"Didn't expect this? Ignore this email and nothing happens.\r\n", accountName, link)
	// accountName is HTML-escaped (Phase 3 surfaces a user-controlled display
	// name); link is server-built but escaped too as defense-in-depth.
	safeName := html.EscapeString(accountName)
	safeLink := html.EscapeString(link)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      You've been invited to help manage a server account.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      Someone added you to <b style="color:%[4]s;">%[11]s</b> on TrueTick. Accept to start managing its servers.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Accept invite &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
    <tr><td style="padding:12px 32px 26px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Didn&#8217;t expect this? Ignore this email and nothing happens.
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, safeName)
	return
}
