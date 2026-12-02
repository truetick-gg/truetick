package email

import (
	"fmt"
	"html"
	"time"
)

// IdleReapWarnContent builds the subject + plain-text + branded HTML bodies
// of the warning a paid server's owner gets once, when it has been asleep
// 53+ days (api.paidReapPolicy): started before deadline, it stays; not
// started, the daily sweep backs it up and removes it (Terms §5, from
// December 1, 2026).
//
// idleDays and deadline are real values from the caller, as in
// FreeReapWarnContent: whole days since last_active_at (or created_at for a
// server never started), and the earliest the reap can happen — 7 days after
// this email, never before 60 days asleep — named in UTC to the minute.
//
// What it promises is what the reap does: the backup it takes before removal
// is kept (set aside on the node and mirrored once to the offsite bucket,
// provision.Provisioner.DeprovisionKeepBackup), and nothing touches the
// wallet. It says nothing about the removal being undoable from the panel,
// because it isn't: recovery is through support.
func IdleReapWarnContent(serverName string, idleDays int, deadline time.Time, serverURL string) (subject, textBody, htmlBody string) {
	dateStr := deadline.UTC().Format("Jan 2, 2006 15:04 UTC")
	subject = "Your server will be removed for inactivity"
	textBody = fmt.Sprintf("'%s' hasn't run, and nobody has pressed Start on it, for %d days.\r\n\r\n"+
		"Start it before %s or it will be removed: paid servers that haven't run for 60 days are deleted. Starting needs a positive wallet balance; if it can't start for a reason on our side, contact support before then and we'll keep it. We keep a final backup of its files (contact support if you need it back). Your wallet balance isn't touched.\r\n\r\n"+
		"Open it and press Start:\r\n%s\r\n",
		serverName, idleDays, dateStr, serverURL)
	safeName := html.EscapeString(serverName)
	safeLink := html.EscapeString(serverURL)
	safeDate := html.EscapeString(dateStr)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Your server will be removed for inactivity.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      <b style="color:%[4]s;">&#8216;%[11]s&#8217;</b> hasn&#8217;t run, and nobody has pressed Start on it, for %[12]d days. Start it before <b style="color:%[4]s;">%[13]s</b> or it will be removed: paid servers that haven&#8217;t run for 60 days are deleted. Starting needs a positive wallet balance; if it can&#8217;t start for a reason on our side, contact support before then and we&#8217;ll keep it. We keep a final backup of its files (contact support if you need it back). Your wallet balance isn&#8217;t touched.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Open server &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, safeName, idleDays, safeDate)
	return subject, textBody, htmlBody
}
