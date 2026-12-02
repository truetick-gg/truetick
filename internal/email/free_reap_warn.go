package email

import (
	"fmt"
	"html"
	"time"
)

// FreeReapWarnContent builds the subject + plain-text + branded HTML bodies
// for the free-tier reap warning email (free-tier public funnel spec, Task
// B5): sent once, when a HIBERNATED free server has been idle 27+ days, so
// the owner gets a real chance to wake it before the daily reaper actually
// removes it to free the slot for the waitlist (Task B4's
// notifyNextWaitlisted).
//
// idleDays and deadline are both REAL measured/computed values passed by the
// caller (api.Service.ReapUnusedFreeServers) — idleDays is the actual whole
// days since the server's last real activity (last_active_at, or created_at
// for a server that has never been woken), and deadline is the earliest the
// reaper can remove it (72 hours after this email: the reap waits that long
// after the warning, and never comes before 30 days idle), never invented or
// rounded placeholders (honesty invariant, rule 5). The deadline is named in
// UTC to the minute: a bare date reads as local midnight, which west of UTC
// is hours after the reap can already happen.
//
// Honesty invariant: the world is genuinely backed up before deprovision AND
// that backup genuinely survives the deprovision (api.Service's reap path
// calls CreateAndRecordBackup — the same local-snapshot-plus-DB-row path the
// manual "Create backup" button uses — BEFORE router.DeprovisionKeepBackup,
// which removes the container and data dir but deliberately preserves the
// backup directory so the nightly offsite-mirror cron still picks it up: set
// aside to <backupRoot>/.orphans/<id>-reaped-<stamp>, which the cron uploads
// once to R2 orphans/<name> — deploy/backup-offsite*.sh, docs/ops/deploy.md
// §orphans). Before that fix (Task B5 review), the reap called plain
// Deprovision, which wiped the whole backup directory in the SAME call that
// had just created the snapshot — destroying it before the cron ever ran,
// making an earlier draft of this email's "your world is backed up first"
// claim false. With the fix the backup itself is genuinely safe, so that much
// is said plainly.
//
// FIX 2 (free-funnel review, 2026-07): a later draft of this copy went
// further and said "so you can start over from it" — implying SELF-SERVE
// restore. That's false: deleting the server row CASCADEs the backups DB row
// (migrations/0006_backups.sql: server_id REFERENCES servers(id) ON DELETE
// CASCADE), so ListBackups/RestoreBackup can no longer reach it once the
// server is gone — only an operator pulling the file from R2 can recover it.
// The copy now says the world data is retained in offsite backups and points
// to support, never implying a self-serve restore path. (A real self-serve
// restore for reaped servers is a documented follow-up, not this fix.)
//
// Reaping still actually removes the running server, so this copy avoids
// soft/ambiguous wording like "archived" or "paused" and says plainly what
// is kept (a backup) and what is removed (the server) — and deliberately
// stays calm/factual (idle N days, a real date, one clear action: wake it by
// joining) rather than alarmist ("act now", "forever", "urgent"), matching
// the restrained tone of every other transactional email in this package
// (SpendCapReachedContent, FreeHoursExhaustedContent).
func FreeReapWarnContent(serverName string, idleDays int, deadline time.Time, serverURL string) (subject, textBody, htmlBody string) {
	dateStr := deadline.UTC().Format("Jan 2, 2006 15:04 UTC")
	subject = "Your free server will be removed soon"
	textBody = fmt.Sprintf("'%s' has been idle %d days.\r\n\r\n"+
		"Wake it before %s or it will be removed to free the slot for the waitlist. The server itself will be deleted, but your world data stays in our offsite backups. Contact support if you need it recovered.\r\n\r\n"+
		"Open it and join to wake it up:\r\n%s\r\n",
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
      Your free server will be removed soon.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      <b style="color:%[4]s;">&#8216;%[11]s&#8217;</b> has been idle %[12]d days. Wake it before <b style="color:%[4]s;">%[13]s</b> or it will be removed to free the slot for the waitlist. The server itself will be deleted, but your world data stays in our offsite backups. Contact support if you need it recovered.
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
