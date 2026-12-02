package email

import (
	"fmt"
	"html"
)

// SpendCapReachedContent builds the subject + plain-text + branded HTML
// bodies for the "monthly spend cap reached" email. This fires only when the
// meter actually hibernated metered-plan server(s) for reaching the
// account's configured monthly spend cap (billing.Meter.onSpendCapReached)
// — never on a guess. capMicros is the real configured cap (store.SpendCap,
// read fresh at hook time), rendered with formatMicroUSD so the shown dollar
// figure always matches the underlying µ$ ceiling exactly (no float-rounding
// surprises).
//
// The cap is account-scoped (store.SpendCap/MonthSpend key on accountID, not
// serverID), and the notification itself is deduped once per account, UTC
// month and cap (spendcap:<acc>:<monthKey>:<capMicros>, so a raised cap
// reached again notifies again) — NOT once per server. If an account's
// combined spend crosses the cap in one meter tick, every one of its
// metered servers hibernates in that sweep, but only one notification is
// sent for that cap. Naming a single server here would leave any sibling
// servers' hibernation unmentioned and understate an account-wide event, so
// this copy deliberately stays account-level plural ("your metered
// servers") and never names a specific server.
//
// walletURL (not a server-settings deep link — deliberately different from
// FreeHoursExhaustedContent's serverURL) is the panel's wallet page, where
// the spend cap is actually configured. That is the ONLY honest CTA here.
//
// Honesty invariant: topping up the wallet balance does NOT lift the cap —
// the wake-gate checks the cap independently of the wallet balance
// (lifecycle.ErrSpendCapReached / meter.go's onSpendCapReached branch never
// touches DebitAndLog/GetWallet), so this copy must never say "top up" or
// imply a balance top-up resumes the server. The two real paths are: raise
// the cap in the dashboard, or wait for the automatic reset on the 1st
// (billing.monthKeyUTC) — but the 1st only resets the MonthSpend counter,
// it does NOT autonomously wake anything, so the copy must state that
// EITHER path still requires the next join to actually wake the server(s)
// (same scale-to-zero model as everywhere else — never claim an autonomous
// wake). Sleeping is not deletion, so the copy says so explicitly.
func SpendCapReachedContent(capMicros int64, walletURL string) (subject, textBody, htmlBody string) {
	amount := formatMicroUSD(capMicros)
	subject = "Your monthly spend cap was reached"
	textBody = fmt.Sprintf("Your metered servers hit your %s monthly cap and are asleep.\r\n\r\n"+
		"Raise the cap in your dashboard or wait for the automatic reset on the 1st. Either way, the next join wakes them up:\r\n%s\r\n\r\n"+
		"Your worlds are safe: nothing is deleted.\r\n",
		amount, walletURL)
	safeLink := html.EscapeString(walletURL)
	safeAmount := html.EscapeString(amount)
	htmlBody = fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:0;background:%[1]s;">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:%[1]s;"><tr><td align="center" style="padding:40px 16px;">
  <table role="presentation" width="480" cellpadding="0" cellspacing="0" style="max-width:480px;background:%[2]s;border:2px solid %[3]s;">
    <tr><td style="padding:26px 32px 0;font-family:%[8]s;">
      <img src="https://truetick.gg/brand/icon-192.png" width="26" height="26" alt="" style="border:0;vertical-align:-6px;">
      <span style="font-size:17px;font-weight:bold;color:%[4]s;">&#8201;TrueTick</span>
    </td></tr>
    <tr><td style="padding:22px 32px 6px;font-family:%[8]s;font-size:16px;font-weight:bold;color:%[4]s;line-height:1.5;">
      Your monthly spend cap was reached.
    </td></tr>
    <tr><td style="padding:0 32px 22px;font-family:%[8]s;font-size:13px;color:%[5]s;line-height:1.6;">
      Your metered servers hit your <b style="color:%[4]s;">%[11]s</b> monthly cap and are asleep. Raise the cap in your dashboard or wait for the automatic reset on the 1st. Either way, the next join wakes them up.
    </td></tr>
    <tr><td style="padding:0 32px 26px;">
      <a href="%[9]s" style="display:inline-block;background:%[6]s;color:%[7]s;font-family:%[8]s;font-weight:bold;font-size:14px;text-decoration:none;padding:13px 24px;">Open wallet &#8594;</a>
    </td></tr>
    <tr><td style="padding:0 32px;"><div style="border-top:1px solid %[3]s;"></div></td></tr>
    <tr><td style="padding:18px 32px 6px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Button not working? Paste this into your browser:<br>
      <a href="%[9]s" style="color:%[6]s;word-break:break-all;">%[9]s</a>
    </td></tr>
    <tr><td style="padding:12px 32px 26px;font-family:%[8]s;font-size:12px;color:%[10]s;line-height:1.7;">
      Your worlds are safe: nothing is deleted.
    </td></tr>
  </table>
</td></tr></table>
</body></html>`,
		bg, bg2, line, text, textDim, grass, onGrass, mono, safeLink, textMute, safeAmount)
	return subject, textBody, htmlBody
}

// SpendCapWarningContent builds the subject + plain-text + branded HTML
// bodies for the warning sent when an account's metered spend this UTC month
// reaches 80% of its spend cap (billing.Meter.onSpendCapWarning) — nothing
// has stopped yet. spentMicros and capMicros are the figures the meter read
// (store.MonthSpend / store.SpendCap), rendered with formatMicroUSD so the
// cents match the ledger. The 80% trigger itself is not quoted: the real
// spend is the honest figure.
//
// Same honesty rules as SpendCapReachedContent: account-level plural (the cap
// is account-scoped), the two real ways past the cap (raise it, or the reset
// on the 1st — both gated in lifecycle's SpendCapOK), never a top-up, which
// cannot lift a cap. walletURL is where the cap is set.
func SpendCapWarningContent(spentMicros, capMicros int64, walletURL string) (subject, textBody, htmlBody string) {
	spent, capAmount := formatMicroUSD(spentMicros), formatMicroUSD(capMicros)
	subject = "Your metered servers are close to your monthly spend cap"
	textBody = fmt.Sprintf("Your metered servers have used %s of your %s monthly spend cap this month.\r\n\r\n"+
		"When their spending reaches the cap, they go to sleep, and they can't be started again until you raise the cap or it resets on the 1st.\r\n\r\n"+
		"Raise the cap in your wallet:\r\n%s\r\n\r\n"+
		"The cap covers metered servers only.\r\n",
		spent, capAmount, walletURL)
	htmlBody = discountHTML(
		"Your metered servers are close to your spend cap.",
		fmt.Sprintf("Your metered servers have used <b style=\"color:%s;\">%s</b> of your <b style=\"color:%s;\">%s</b> monthly spend cap this month. "+
			"When their spending reaches the cap, they go to sleep, and they can&#8217;t be started again until you raise the cap or it resets on the 1st.",
			text, html.EscapeString(spent), text, html.EscapeString(capAmount)),
		"The cap covers metered servers only.",
		walletURL, "Open wallet &#8594;")
	return subject, textBody, htmlBody
}
