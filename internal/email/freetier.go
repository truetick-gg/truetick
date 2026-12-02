package email

import (
	"fmt"
	"html"
)

// FreeReapRule is the free-tier reaper's rule as owner-facing copy states it:
// one clause, lower-case start, no final period, so it reads inside a
// sentence. Its numbers are internal/api/freereaper.go's: a hibernated free
// server is backed up and removed once nobody has started it for
// freeReapAfter (30 days) AND its warning email went out at least
// freeReapWarnLead (72 hours) before -- a server whose warning never went
// out is never removed. internal/api's
// TestFreeReapRuleQuotesTheReapersOwnNumbers fails when the two drift apart.
// The free-hours email below and the Discord bot's free_hours_exhausted DM
// (internal/discordbot) both state it.
const FreeReapRule = "a free server nobody starts for 30 days is backed up and removed, and we email you at least 3 days before that"

// FreeHoursExhaustedContent builds the subject + plain-text + branded HTML
// bodies for the "free-tier monthly grant exhausted" email. This fires only
// when the meter actually hibernated a free-plan server for reaching its
// monthly awake-hour grant (billing.Meter.onGrantExhausted) — never on a
// guess. grantHours is the real configured monthly grant (cfg.FreeGrantHours,
// e.g. 20), not an invented number. serverName is caller-supplied (a
// user-chosen server name) and is HTML-escaped before being embedded in the
// HTML body — defense-in-depth against HTML injection. serverURL is
// server-built (the panel's server page) and is the ONLY honest CTA here:
// topping up the wallet does not convert a free server (the grant gate
// ignores balance — see billing.Meter's free branch, which never touches the
// wallet), so the copy must not imply otherwise. The real path is switching
// the server's plan (free -> metered/flat) from its settings, which is what
// this link points at.
//
// Honesty invariant: the free grant resets on the calendar month (see
// billing.monthKeyUTC), so "wakes on the 1st" is a fact about how the counter
// works, not an invented ETA. Sleeping is not deletion, but a free server is
// not kept forever either, so the copy states the reaper's rule
// (FreeReapRule) instead of the "Your world is safe — nothing is deleted"
// it used to carry, which was false while the reaper exists. Nor does it
// reuse the auto-topup email's "nothing is charged automatically" line,
// which doesn't apply here — this isn't an opt-in subscription mechanism,
// it's the free plan's built-in monthly cap. Do NOT
// reintroduce a "top up to keep playing" claim — a top-up alone cannot
// resume this server (regression: 2026-07-07 review found the prior copy
// mechanically false).
func FreeHoursExhaustedContent(serverName string, grantHours int, serverURL string) (subject, textBody, htmlBody string) {
	subject = "Your free hours are used up for this month"
	textBody = fmt.Sprintf("This month's %d free hours are used, so '%s' is asleep.\r\n\r\n"+
		"Its free hours reset on the 1st, and the next join after that wakes it up again. To keep playing sooner, switch the server to a paid plan in your dashboard:\r\n%s\r\n\r\n"+
		"Your world is kept, but %s.\r\n",
		grantHours, serverName, serverURL, FreeReapRule)
	safeName := html.EscapeString(serverName)
	safeLink := html.EscapeString(serverURL)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Your free hours are used up.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      This month&#8217;s %[12]d free hours are used, so <b style="color:%[4]s;">&#8216;%[11]s&#8217;</b> is asleep. Its free hours reset on the 1st, and the next join after that wakes it up again. To keep playing sooner, switch the server to a paid plan in your dashboard.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Open server settings &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
    <tr><td style="padding:12px 32px 26px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Your world is kept, but %[13]s.
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, safeName, grantHours, html.EscapeString(FreeReapRule))
	return subject, textBody, htmlBody
}
