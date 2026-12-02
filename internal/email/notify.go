package email

import (
	"fmt"
	"html"
)

// formatMicroUSD renders a µ$ integer amount as "$X.XX" (2 decimals). Uses
// integer arithmetic (no float) so the displayed cents always match the
// underlying ledger value exactly — honesty invariant: no rounding surprises
// between what's charged and what's shown.
func formatMicroUSD(micros int64) string {
	neg := ""
	if micros < 0 {
		neg = "-"
		micros = -micros
	}
	cents := (micros + 5000) / 10000 // round to nearest cent
	return fmt.Sprintf("%s$%d.%02d", neg, cents/100, cents%100)
}

// FormatMicroUSD is formatMicroUSD for the other channel that shows the same
// money: the Discord DM (internal/discordbot) renders amounts with it, so a
// DM and an email about one balance round a half cent the same way.
func FormatMicroUSD(micros int64) string { return formatMicroUSD(micros) }

// RunwayPhrase renders a low-balance runway (whole minutes, the billers'
// estimate — internal/billing runOut). Never rounded up, since the owner acts
// on it: 5-minute steps under two hours, whole hours above. The Discord DM
// (internal/discordbot) uses it too, so both channels say the same.
func RunwayPhrase(minutes int) string {
	switch {
	case minutes < 5:
		return "in a few minutes"
	case minutes < 60:
		return fmt.Sprintf("in about %d minutes", minutes/5*5)
	case minutes < 120:
		if m := (minutes - 60) / 5 * 5; m > 0 {
			return fmt.Sprintf("in about 1 hour %d minutes", m)
		}
		return "in about 1 hour"
	default:
		return fmt.Sprintf("in about %d hours", minutes/60)
	}
}

// LowBalanceContent builds the subject + plain-text + branded HTML bodies for
// the low-balance warning email. balanceMicros and runwayMinutes are the
// figures the billers computed together (the notification's payload): how
// long the balance lasts if the servers running then keep running. A
// negative runwayMinutes means no estimate (a row queued before the runway
// existed): the email then states the balance and the $0 rule, never an
// invented time. walletURL is server-built (panel wallet page).
func LowBalanceContent(balanceMicros int64, runwayMinutes int, walletURL string) (subject, textBody, htmlBody string) {
	amount := formatMicroUSD(balanceMicros)
	subject = "Your TrueTick balance is low"
	safeAmount := html.EscapeString(amount)
	safeLink := html.EscapeString(walletURL)
	// The runway sentence and the footer that says how it is estimated: both
	// facts trace to the billers (the meter draws while a server runs; the
	// flat biller charges a whole day on its first sweep of the UTC day).
	var textLead, htmlLead, foot string
	if runwayMinutes >= 0 {
		runway := RunwayPhrase(runwayMinutes)
		textLead = fmt.Sprintf("Your TrueTick balance is %s. If the servers running now keep running, it runs out %s and they stop.\r\n\r\n"+
			"Top up to keep them running:\r\n", amount, runway)
		htmlLead = fmt.Sprintf("Your TrueTick balance is <b style=\"color:%s;\">%s</b>. If the servers running now keep running, it runs out %s and they stop.",
			text, safeAmount, runway)
		foot = "How this is estimated: metered servers draw on the balance while they run; flat servers are charged for the whole day on the first hourly billing pass of each UTC day."
	} else {
		textLead = fmt.Sprintf("Your TrueTick balance is %s. Top up to keep your servers running.\r\n\r\nTop up:\r\n", amount)
		htmlLead = fmt.Sprintf("Your TrueTick balance is <b style=\"color:%s;\">%s</b>. Top up to keep your servers running.", text, safeAmount)
		foot = "If your balance reaches $0, running servers stop."
	}
	textBody = textLead + walletURL + "\r\n\r\n" + foot + "\r\n"
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Your balance is running low.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      %[11]s
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Top up &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
    <tr><td style="padding:12px 32px 26px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      %[12]s
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, htmlLead, html.EscapeString(foot))
	return subject, textBody, htmlBody
}

// ServerStoppedContent builds the subject + plain-text + branded HTML bodies
// for the "server stopped on zero balance" email. serverName is
// caller-supplied (a user-chosen server name) and is HTML-escaped before
// being embedded in the HTML body — defense-in-depth against HTML injection.
// walletURL is server-built (panel wallet page).
//
// The copy says what brings the server back, because a top-up alone does
// not: nothing restarts it by itself, the wake gate needs a balance above $0
// (store WalletPositive), and then a start from the panel works — or a
// player joining, which the email offers only when joinWakes (the server's
// wake-on-join flag, known at stop time).
func ServerStoppedContent(serverName, walletURL string, joinWakes bool) (subject, textBody, htmlBody string) {
	subject = "Your TrueTick server stopped: balance reached $0"
	how := "start it from the panel"
	if joinWakes {
		how = "start it from the panel or have a player join"
	}
	textBody = fmt.Sprintf("Your server '%s' stopped because your balance reached $0.\r\n\r\n"+
		"It won't start again by itself. After you top up so your balance is above $0, %s.\r\n\r\n"+
		"Top up:\r\n%s\r\n", serverName, how, walletURL)
	safeName := html.EscapeString(serverName)
	safeLink := html.EscapeString(walletURL)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Your server stopped.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      Your server <b style="color:%[4]s;">&#8216;%[11]s&#8217;</b> stopped because your balance reached $0. It won't start again by itself: after you top up so your balance is above $0, %[12]s.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Top up &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, safeName, how)
	return subject, textBody, htmlBody
}
