package email

import "fmt"

// SupportRequestContent builds the subject + plain-text body for a support
// widget message. Plain text ONLY — message/page are user-controlled and must
// never be interpolated into HTML.
func SupportRequestContent(from, accountID, page, message string) (subject, textBody string) {
	subject = "TrueTick support: " + from
	if accountID == "" {
		accountID = "(anonymous)"
	}
	if page == "" {
		page = "(unknown)"
	}
	textBody = fmt.Sprintf("From: %s\r\nAccount: %s\r\nPage: %s\r\n\r\n%s\r\n", from, accountID, page, message)
	return subject, textBody
}

// SupportReplyContent is the owner's copy of a support reply to an escalated
// assistant conversation. Plain text ONLY, like SupportRequestContent: the
// reply is free text and is never interpolated into HTML. serverURL == ""
// drops the link line.
func SupportReplyContent(serverName, reply, serverURL string) (subject, textBody string) {
	subject = "TrueTick support replied about " + serverName
	textBody = fmt.Sprintf("Hi! TrueTick support replied to the conversation you sent us from the assistant on %s:\r\n\r\n%s\r\n\r\n", serverName, reply)
	if serverURL != "" {
		textBody += "The reply is also in the assistant on your server's page: " + serverURL + "\r\n"
	}
	textBody += "Reply to this email to answer us.\r\n"
	return subject, textBody
}
